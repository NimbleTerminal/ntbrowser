// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

// Package app is the Bubble Tea host. It owns the terminal, the nthtml viewer,
// navigation policy and history. It knows nothing about JavaScript beyond the
// loop's messages.
package app

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"nimbleterminal.dev/nthtml"
	"nimbleterminal.dev/nthtml/document"
	"nimbleterminal.dev/ntpicture"
	"nimbleterminal.dev/ntpicture/animation"

	"nimbleterminal.dev/ntbrowser/cookies"
	"nimbleterminal.dev/ntbrowser/devtools"
	"nimbleterminal.dev/ntbrowser/diagnostics"
	"nimbleterminal.dev/ntbrowser/dom"
	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/loop"
	"nimbleterminal.dev/ntbrowser/netpolicy"
	"nimbleterminal.dev/ntbrowser/origin"
	"nimbleterminal.dev/ntbrowser/profile"
	"nimbleterminal.dev/ntbrowser/sound"
)

// NavMode is how link navigation is admitted: the profile's navigate gate.
type NavMode = profile.Navigate

const (
	NavOff       = profile.NavOff
	NavFree      = profile.NavFree      // a reader-activated link may open any http(s) origin, like a browser
	NavAllowlist = profile.NavAllowlist // confined to the current origin plus the profile's hosts
	NavConfirm   = profile.NavConfirm   // leaving the current origin asks in the status line first
)

type pageLoadedMsg struct {
	html string
	base *url.URL
	seq  uint64 // navigation sequence; only the latest navigation may land
	hist int    // history index to make current, or pushNew
	by   cause  // who caused it: only the reader may start video
	err  error

	// What navigation found, when it is not a page: a line for the status
	// (the current page stays), or a picture to show in the page's place.
	finalURL string
	line     string
	img      image.Image
	player   *animation.Player
	video    string  // a downloaded video's name in the media directory
	stream   *stream // a playlist, ready to play
}

// pushNew means "truncate forward history and append" (a link, the start
// page, a confirmed prompt); any other value is Back/Forward/Reload.
const pushNew = -1

type shutdownReadyMsg struct{}

const shutdownGrace = 150 * time.Millisecond

type Model struct {
	debug             debugPanel
	glynx             bool
	programStatus     bool
	loadState         tea.ProgramState
	openLocal         func(path string) (io.ReadCloser, error) // Options.OpenLocal
	autoScheme        bool                                     // --color-scheme auto: follow the terminal's reported background
	pageScale         float64                                  // --scale: device pixels per CSS pixel; 0 picks one from the cell height
	pageBytes         int                                      // top-level document body cap (default 1 MiB)
	scriptPermissions []loop.ScriptPermissionMsg

	loop              *loop.Loop
	viewer            *nthtml.Model
	session           *ntpicture.TerminalSession // one terminal discovery for every picture, probed at Init
	heldFrame         *loop.FrameMsg             // the first frame, waiting for the terminal's probe reply
	cssPainted        bool
	viewerInitialized bool
	layoutWidth       int
	profile           profile.Profile  // frozen at launch
	policy            netpolicy.Policy // template derived from it; Origin is set per navigation
	nav               NavMode
	cols              int
	rows              int
	gen               uint64
	lastFrame         uint64
	frameRegions      []loop.FrameRegion
	embeddedFocus     bool
	chunk             loop.ChunkInfo
	chunkFailed       bool
	title             string
	addressError      string
	addressOpen       bool
	address           textinput.Model
	status            status
	closing           bool
	start             string

	current        *url.URL
	history        []string
	hIndex         int // index of current in history; -1 before the first load
	pendingNav     string
	navPrompt      string // the question about pendingNav, clean; the status line may move on
	pendingScript  *scriptPlan
	scriptNavCount int
	documentNav    uint64
	documentSeq    uint64

	// resetView marks the next frame as the first of a new page: scroll is
	// not carried over. pressCell/pressed turn a press+release on the same
	// cell into an element click (browser semantics, and the same rule nthtml
	// uses before it emits LinkMsg).
	resetView              bool
	pressCell              image.Point
	pressGen               uint64
	pressNode              dom.NodeID
	pressHref              string
	pressNav               uint64
	pressSequence          uint64
	pointerReleaseDeadline time.Time
	clickGen               uint64    // the picture that this click was last tried on
	clickUntil             time.Time // and how long it may be tried on others
	linkNodes              map[string]dom.NodeID
	buttonNodes            map[string]dom.NodeID
	videoNodes             map[string]dom.NodeID // of the page itself
	pointerHint            time.Time
	hoverCell              image.Point
	hoverActive            bool
	hoverRefresh           bool
	pressed                bool
	// navSeq counts navigations started; a pageLoadedMsg carrying an older
	// sequence is a slower, superseded load and is dropped. History is only
	// touched when a load succeeds (decision 20).
	navSeq uint64

	// Forms (forms.go): the input mode, the last focus report, and the
	// editor and chooser state.
	mode  inputMode
	focus loop.FocusMsg
	ring  string     // the element the viewer's focus ring is on ("" = none)
	media *mediaView // a picture shown in the page's place (content.go)

	// Video (player.go): the helper, the media directory, the player, and
	// the navigation that may be downloading.
	bridge      *MediaBridge
	speaker     sound.State // of the helper that plays sound
	soundError  string      // why there is none
	volume      volume
	unmutes     uint64 // times that the reader undid a page's mute
	mediaDir    string
	player      *player
	navCancel   context.CancelFunc
	navURL      string
	navStopped  bool // the reader stopped it; whatever it still brings is dropped
	downloading atomic.Bool
	notEnforced bool

	// The start of a page's or an iframe's <video> (element_video.go), waiting
	// for the reader's answer or for the server's.
	videos       []loop.VideoBox // of the page's newest frame
	frameWidth   int             // that it was laid out for
	pendingVideo *loop.VideoMsg
	tookBack     time.Time // when a question last went without a yes
	loadingVideo *loop.VideoMsg
	videoSeq     uint64 // counts requests, as navSeq does navigations
	videoCancel  context.CancelFunc

	input  textinput.Model
	area   textarea.Model
	choice int
}

// viewerOptions tunes the nthtml viewer for a page that re-flows often and
// scrolls by keypress (perf analysis 2026-10-27, HN front page). StableID
// keeps the Kitty image id across frames while geometry is unchanged, so a
// re-flow or scroll step changes pixels but not the placeholder grid and
// Bubble Tea has nothing to repaint; without it every keypress redrew all
// cells. Zlib frames encode about three times faster than PNG and are
// cheaper for the terminal to decode. ReflowTypeset stays off (decision 19).
var viewerOptions = nthtml.ModelOptions{
	HostPainted: true,
	Picture: ntpicture.Options{
		StableID: true,
		Render:   ntpicture.Config{KittyFormat: ntpicture.KittyFormatZlib},
	},
}

// Options is everything the host hands a Model besides its loop and profile.
// The zero value is a memory-only ntbrowser session with no start page.
type Options struct {
	Start           string // the page to open first; file: is honoured only for this URL
	ProgramStatus   bool
	Glynx           bool    // the browsing interface (keys, address/search), independent of the security profile
	ColorSchemeAuto bool    // follow the terminal's background: a query at startup, then its change reports
	PageScale       float64 // device pixels per CSS pixel, 1 to 4; anything else derives it from the cell height
	PageBytes       int     // top-level document body cap; zero is 1 MiB. The loop's DOM budget is configured to match
	Unenforced      bool    // the OS sandbox is not confining files: the help line says so
	SoundError      string  // why there is no speaker although the profile allows sound

	// Collaborators. The frozen profile decides whether each is used: cookies
	// need cookies=session, diagnostics and devtools their own gates.
	Cookies     *cookies.Store
	Diagnostics *diagnostics.Recorder
	DevTools    *devtools.Session
	Pool        *netpolicy.Pool // the session's connections, shared with the subresource transport

	// OpenLocal opens the file: start page. Nil refuses local files. It is
	// the host's own file access and never reaches jsvm.
	OpenLocal func(path string) (io.ReadCloser, error)
}

// New builds the model. The media bridge alone is attached afterwards
// (SetMedia): it needs the running program to send to.
func New(l *loop.Loop, p profile.Profile, o Options) *Model {
	m := &Model{loop: l, profile: p, policy: PolicyFor(p), nav: p.Navigate, cols: 80, rows: 24, start: o.Start, hIndex: -1, session: ntpicture.NewTerminalSession(ntpicture.TerminalOptions{})}
	m.programStatus = o.ProgramStatus
	m.glynx, m.autoScheme, m.pageBytes, m.notEnforced, m.openLocal = o.Glynx, o.ColorSchemeAuto, o.PageBytes, o.Unenforced, o.OpenLocal
	m.soundError, m.volume = o.SoundError, volume{percent: fullVolume}
	if o.PageScale >= 1 && o.PageScale <= 4 {
		m.pageScale = o.PageScale
	}
	m.policy.Pool = o.Pool
	if p.Cookies == profile.CookiesSession {
		m.policy.Cookies = o.Cookies
	}
	if p.Diagnostics {
		m.policy.Trace = o.Diagnostics
	}
	if p.DevTools {
		m.debug.session = o.DevTools
	}
	return m
}

// PolicyFor is the network policy template a profile implies.
func PolicyFor(p profile.Profile) netpolicy.Policy {
	return netpolicy.Policy{AllowHosts: append([]string(nil), p.Hosts...), AllowPrivate: p.PrivateNetwork}
}

// Init starts terminal discovery (the Kitty graphics probe) at once, so it
// completes while the first page loads instead of after its first frame.
func (m *Model) Init() tea.Cmd {
	var scheme tea.Cmd
	if m.autoScheme {
		scheme = tea.RequestBackgroundColor
	}
	if m.start == "" {
		return tea.Batch(m.session.Init(), scheme, m.openAddress())
	}
	return tea.Batch(m.session.Init(), scheme, m.navigate(m.start, pushNew, reachAny, byReader))
}

func (m *Model) pageBodyLimit() int {
	if m.pageBytes > 0 {
		return m.pageBytes
	}
	return 1 << 20
}

// holdFrames reports whether the first frame should wait for the terminal's
// probe reply. A terminal that identifies itself as Kitty-capable (rex, kitty,
// ghostty, …) normally answers within milliseconds; painting glyphs first and
// switching moments later is a visible flicker. ntpicture bounds the wait at
// its 250 ms probe timeout, after which the session reports Unsupported and
// the frame paints in glyphs. Unidentified terminals paint at once.
func (m *Model) holdFrames() bool {
	if m.viewer != nil || m.closing {
		return false
	}
	state := m.session.Snapshot()
	return state.EnvSignalled && state.Kitty == ntpicture.KittyCapabilityUnknown
}

// navigate loads an absolute URL and hands the HTML to the loop.
//
// Top-level navigation and a page's fetch() are two policies (decision 11):
// navigation under -nav free, or after a confirm, may go to any http(s) host
// and follow redirects across scheme and host (anyOrigin); under -nav
// allowlist, and for a same-origin link in confirm mode, redirects must stay
// inside the current origin plus -allow. Both still refuse credentials,
// local names, forbidden literal and resolved addresses, cookies and bodies
// over 1 MiB, because they share netpolicy's dialer.
//
// file: is accepted only for the start page the host asked for; links can
// never produce it because document.ResolveURL rejects local schemes. The
// page Location requests use the additional script-navigation gate in
// location.go; reader navigation continues through NavMode in Update.
//
// by follows the navigation to its response, through redirects: a video that
// script asked for is refused there (load), a page is not.
func (m *Model) navigate(href string, hist int, to reach, by cause) tea.Cmd {
	m.pendingNav = ""
	m.pendingScript = nil
	m.scriptPermissions = nil
	m.navSeq++
	m.loadState = tea.ProgramStateWorking
	seq := m.navSeq
	m.policy.Trace.Record("navigation_start", map[string]any{"url": href, "sequence": seq})
	// file: is allowed for the page the user asked for on the command line,
	// whenever it is (re)visited: first load, Reload, Back. Captured on the
	// Update goroutine; the Cmd runs elsewhere.
	startKey := m.start
	if su, err := url.Parse(m.start); err == nil {
		startKey = su.String()
	}
	firstPage, openLocal := m.hIndex < 0, m.openLocal
	policy := m.fetchPolicy(to)
	gates := m.profile
	if m.navCancel != nil {
		m.navCancel() // a newer navigation wins; an unfinished download stops
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.navCancel, m.navURL, m.navStopped = cancel, href, false
	video := m.videoTarget(to, true, &m.downloading)
	fetch := func() tea.Msg {
		u, err := url.Parse(href)
		if err != nil {
			return pageLoadedMsg{seq: seq, err: err}
		}
		switch u.Scheme {
		case "file":
			if !firstPage && u.String() != startKey {
				return pageLoadedMsg{seq: seq, err: fmt.Errorf("file: navigation is only allowed for the start page")}
			}
			data, err := readLocal(openLocal, u.Path)
			return pageLoadedMsg{html: data, base: u, seq: seq, hist: hist, err: err}
		case "http", "https":
		default:
			return pageLoadedMsg{seq: seq, err: fmt.Errorf("refusing to open %s", u.Scheme)}
		}
		if policy.Origin == nil {
			policy.Origin = u // first page: nothing to be same-origin with but itself
		}
		f := netpolicy.New(policy)
		defer cancel()
		msg := load(ctx, cancel, f, u.String(), gates, int64(m.pageBodyLimit()), video, pageLoadedMsg{seq: seq, hist: hist, by: by})
		msg.base, _ = url.Parse(msg.finalURL)
		return msg
	}
	if by == byReader { // going somewhere else
		if leave := m.leaveVideo(); leave != nil {
			return tea.Batch(leave, fetch)
		}
	}
	return fetch
}

// fetchPolicy is for one request for the reader and its redirects.
func (m *Model) fetchPolicy(to reach) netpolicy.Policy {
	policy := m.policy
	if to == reachOrigin {
		policy.AllowHosts = nil
	}
	policy.Origin, policy.AnyOrigin, policy.MaxBody = m.current, to == reachAny, int64(m.pageBodyLimit())
	policy.Timeout = navTimeout
	return policy
}

// askNavigation leaves an address to the reader.
func (m *Model) askNavigation(href, question string) {
	m.pendingNav, m.navPrompt = href, clean(question)
	m.setStatus(statusPlain, question)
}

// reach is how far a navigation and its redirects may go. The zero value is
// the narrowest.
type reach uint8

const (
	reachOrigin  reach = iota // the current origin only
	reachAllowed              // the current origin plus the profile's hosts
	reachAny                  // any public origin, like a browser
)

// cause is who started a navigation. The zero value is the one that may do
// less.
type cause uint8

const (
	byScript cause = iota // form.submit(), location: may not start video
	byReader              // a link, a key, the address, or a prompt the reader accepted
)

// admittedReach is the navigation policy for a URL the user already admitted
// (Back, Forward, Reload): only -nav allowlist keeps redirects confined.
func (m *Model) admittedReach() reach {
	if m.nav == NavAllowlist {
		return reachAllowed
	}
	return reachAny
}

// admit applies the NavMode to a link the page did not prevent, or to a form
// submission (same gate, its own confirmation wording).
func (m *Model) admit(v loop.NavigateMsg) tea.Cmd {
	href, form, by := v.Href, v.Form, byReader
	if v.Script {
		by = byScript
		if m.prompting() {
			return nil
		}
	} else {
		if m.prompting() {
			m.tookBack = time.Now()
		}
		m.scriptNavCount = 0
		m.pendingNav = ""
		m.pendingScript = nil
		m.dropVideoPrompt(jsvm.VideoStopped)
	}
	if m.downloading.Load() && href == m.navURL {
		return nil // already on its way; anything else replaces the download
	}
	u, err := url.Parse(href)
	if err != nil {
		m.setStatus(statusError, "bad link: "+err.Error())
		return nil
	}
	sameOrigin := origin.Same(m.current, u)
	switch m.nav {
	case NavFree:
	case NavAllowlist:
		p := m.policy
		p.Origin = m.current
		if err := p.Allowed(u); err != nil {
			m.setStatus(statusFailure, "blocked: "+err.Error())
			return nil
		}
	case NavConfirm:
		if !sameOrigin {
			if by == byScript && m.justTookBack() {
				return m.blockScriptNavigation(tookBackReason)
			}
			if form {
				m.askNavigation(href, "Submit form to "+u.Host+"? Enter to send · Esc to stay") // the host, not the values in the URL
			} else {
				m.askNavigation(href, "Open "+href+"? Enter to open · Esc to stay")
			}
			return nil
		}
		return m.navigate(href, pushNew, reachAllowed, by) // same-origin: a redirect off-origin is refused, not silently followed
	default:
		m.setStatus(statusFailure, "blocked: navigation is off in this profile")
		return nil
	}
	if m.nav == NavFree {
		return m.navigate(href, pushNew, reachAny, by)
	}
	return m.navigate(href, pushNew, reachAllowed, by)
}

func (m *Model) Update(msg tea.Msg) (model tea.Model, cmd tea.Cmd) {
	// The loop's paint viewport follows every message; a raster-budget change
	// on the viewer's picture rides along with the message's own commands.
	defer func() {
		m.finishPointerRelease()
		if m.hoverRefresh && m.hoverActive && !m.overlay() && m.frameInputReady() {
			m.hoverRefresh = false
			cmd = tea.Batch(cmd, m.viewer.Update(tea.MouseMotionMsg{X: m.hoverCell.X, Y: m.hoverCell.Y, Button: tea.MouseNone}))
		}
		if sync := m.syncViewport(); sync != nil {
			cmd = tea.Batch(cmd, sync)
		}
		if place := m.placeVideo(); place != nil {
			cmd = tea.Batch(cmd, place)
		}
	}()
	switch msg.(type) {
	case tea.KeyPressMsg, tea.PasteMsg, tea.MouseMsg, tea.WindowSizeMsg:
		m.pointerReleaseDeadline = time.Time{}
	}
	switch msg.(type) {
	case tea.KeyPressMsg, tea.MouseWheelMsg, tea.MouseClickMsg, tea.WindowSizeMsg:
		m.hoverActive, m.hoverRefresh = false, false
	}
	// Ctrl+C belongs to the host, before search, editors, overlays or page
	// dispatch. A second press bypasses pending graphics shutdown commands.
	if key, ok := msg.(tea.KeyPressMsg); ok && key.String() == "ctrl+c" {
		if m.closing {
			return m, tea.Quit
		}
		return m, m.quit()
	}
	if m.closing {
		if _, ok := msg.(shutdownReadyMsg); ok {
			m.session.Close() // after the pictures: releases pending probes
			return m, tea.Quit
		}
		if m.viewer != nil {
			return m, m.viewer.Update(msg) // graphics cleanup still flows
		}
		return m, nil
	}
	if bg, ok := msg.(tea.BackgroundColorMsg); ok && m.autoScheme && m.loop != nil && bg.Color != nil {
		scheme := "light"
		if bg.IsDark() {
			scheme = "dark"
		}
		m.loop.SetColorScheme(scheme)
	}
	if key, ok := msg.(tea.KeyPressMsg); ok && key.String() == "alt+c" {
		return m, m.copyStatus()
	}
	if handled, cmd := m.debugUpdate(msg); handled {
		return m, cmd
	}
	if key, ok := msg.(tea.KeyPressMsg); ok && key.String() == "ctrl+l" {
		return m, m.openAddress()
	}
	if m.addressOpen {
		if handled, cmd := m.addressUpdate(msg); handled {
			return m, cmd
		}
	}
	switch v := msg.(type) {
	case loop.ScriptPermissionMsg:
		m.scriptPermission(v)
		return m, nil
	case pageLoadedMsg:
		return m, m.onPageLoaded(v)

	case nthtml.PaintRequest:
		if v.Owner == m.viewer && m.cssPainted && v.Revision == m.gen {
			m.loop.Paint(v)
		}
		return m, nil
	case nthtml.PaintReady:
		if v.Request.Owner != m.viewer || !m.cssPainted {
			return m, nil
		}
		cmd := m.viewer.Update(v)
		if err := m.viewer.Err(); err != nil {
			m.setStatus(statusPaint, "paint: "+err.Error())
		} else if m.status.kind == statusPaint {
			m.clearStatus()
		}
		return m, cmd
	case loop.WindowScrollMsg:
		if m.cssPainted && !m.resetView && m.viewer != nil && v.Navigation == m.documentNav && m.documentSeq == m.navSeq && m.loop.NavigationCurrent(v.Navigation) {
			return m, m.panTo(v.Position)
		}
		return m, nil
	case loop.FrameFocusMsg:
		if m.loop.NavigationCurrent(v.Navigation) {
			m.embeddedFocus = v.Active
		}
		return m, nil
	case loop.FrameMsg:
		return m, m.onFrame(v)
	case loop.ClickMissedMsg:
		if v.Gen != 0 && v.Gen == m.clickGen {
			m.pointerReleaseDeadline = m.clickUntil // once more, on the next picture
		}
		return m, nil

	case loop.ScriptNavigateMsg:
		return m, m.scriptNavigate(v)
	case loop.NavigateMsg:
		if !v.Form && m.chunkFragment(v.Href) {
			return m, nil
		}
		if !v.Form {
			if cmd, ok := m.cssFragment(v.Href); ok {
				return m, cmd
			}
		}
		return m, m.admit(v)
	case loop.VideoMsg:
		return m, m.onVideoCommand(v)
	case elementLoadedMsg:
		return m, m.onElementLoaded(v)
	case videoBoxTimeoutMsg:
		if m.player != v.of || !v.of.awaiting() {
			return m, nil
		}
		v.of.where = wholeWindow
		return m, m.fillWindow()
	case videoFrameMsg, videoStatusMsg, videoDeadMsg, videoProgressMsg, streamStateMsg, streamSoundMsg:
		return m, m.onVideo(msg)
	case speakerMsg:
		m.onSpeaker(v.state)
		return m, nil
	case loop.FocusMsg:
		return m, m.onFocus(v)
	case tea.PasteMsg:
		if handled, cmd := m.onPaste(v); handled {
			return m, cmd
		}
	case loop.ValueMsg:
		m.onValue(v)
		return m, nil
	case loop.TitleMsg:
		m.title = clean(v.Title) // page text: never trusted at the terminal boundary
	case loop.LogMsg:
		m.setStatus(consoleStatus(v.Level), fmt.Sprintf("[%s] %s", v.Level, v.Line)) // jsvm strips console text; error strings may still echo page input

	case nthtml.LinkMsg:
		if v.Owner != m.viewer || !m.frameInputReady() {
			return m, nil
		}
		// Keyboard (Tab/Enter) and mouse activation of links both arrive
		// here; the page's click listeners decide the default action first.
		m.loop.LinkActivatedAt(m.gen, v.Link)
		return m, nil
	case nthtml.CopyMsg:
		if m.profile.Clipboard != profile.ClipboardCopy {
			return m, nil
		}
		return m, tea.SetClipboard(v.Text)

	case tea.MouseMotionMsg:
		m.hoverCell = image.Pt(v.X, v.Y)
		m.hoverActive = v.Button == tea.MouseNone && !m.overlay()
		if m.pressed && m.pressCell != m.hoverCell {
			m.pressed = false
		}
		if !m.overlay() && m.cssPainted && time.Since(m.pointerHint) > 450*time.Millisecond {
			m.pointerHint = time.Now()
			m.loop.PreparePointer(m.documentNav)
		}
		if !m.overlay() && m.viewer != nil && m.frameInputReady() {
			area, _ := m.viewer.CellToDocument(image.Pt(v.X, v.Y))
			m.loop.HoverAtFrame(m.gen, area)
		}
	case tea.MouseClickMsg:
		if m.videoMouse(v) {
			return m, nil
		}
		if m.overlay() {
			return m, nil // nothing reaches the page beneath a picture or video
		}
		m.pressed = v.Button == tea.MouseLeft && m.frameInputReady()
		if m.chunk.Count > 0 {
			m.pressed = m.pressed && m.chunkMouseReady()
		}
		m.pressGen, m.pressNav, m.pressSequence = m.gen, m.documentNav, m.navSeq
		if cell := image.Pt(v.X, v.Y); m.pressCell != cell {
			m.pressCell = cell
			m.pointerReleaseDeadline, m.clickGen = time.Time{}, 0 // the click before is over
		}
		m.pressNode, m.pressHref = 0, ""
		if m.cssPainted && v.Button == tea.MouseLeft && !m.resetView {
			m.loop.PreparePointer(m.documentNav)
			if m.viewer.InputReady() {
				if link, ok := m.viewer.LinkAtCell(m.pressCell); ok {
					m.pressNode, m.pressHref = m.linkNodes[link.Anchor], link.Href
				} else {
					m.pressNode, _, _ = m.targetAtCell(m.pressCell)
				}
				m.pressed = m.pressed || m.pressNode != 0
			}
		}
	case tea.MouseReleaseMsg:
		if m.videoMouse(v) {
			return m, m.reportElement()
		}
		if cmd, handled := m.onMouseRelease(v); handled {
			return m, cmd
		}
	case tea.MouseWheelMsg:
		if cmd, handled := m.onMouseWheel(v); handled {
			return m, cmd
		}
	case tea.KeyPressMsg:
		next, cmd, handled := m.onKey(v)
		if handled {
			return m, cmd
		}
		msg = next
	case tea.WindowSizeMsg:
		m.cols, m.rows = v.Width, v.Height
		var media tea.Cmd
		if m.media != nil {
			media = m.media.setSize(v.Width, m.viewRows())
		}
		if m.player != nil && !m.player.inline() {
			media = m.fillWindow()
		}
		if m.viewer != nil {
			cmd := tea.Batch(media, m.viewer.SetBounds(0, 0, m.pictureCols(), m.viewRows()), m.viewer.Update(msg))
			m.loop.Resize(m.documentWidth()) // re-flow at the terminal's real pixel width
			return m, cmd
		}
		return m, media
	}
	var overlay tea.Cmd
	switch {
	case m.player != nil:
		overlay = tea.Batch(m.player.pic.Update(msg), m.showFrame())
	case m.media != nil:
		overlay = m.media.update(msg)
	case m.viewer == nil:
		// No picture forwards terminal events yet: probe replies, cell-size
		// reports and probe timeouts reach the shared session directly.
		overlay = m.session.Update(msg)
	}
	if m.heldFrame != nil && !m.holdFrames() {
		held := *m.heldFrame
		m.heldFrame = nil
		_, cmd := m.Update(held)
		overlay = tea.Batch(overlay, cmd)
	}
	// The viewer's own picture messages must reach it even under an overlay:
	// its render job would otherwise never finish and the page stay frozen.
	// Only input stops at the overlay.
	if _, input := msg.(tea.MouseMsg); input && m.overlay() {
		return m, overlay
	}
	if m.viewer != nil {
		return m, tea.Batch(overlay, m.viewer.Update(msg))
	}
	return m, overlay
}

// onPageLoaded presents a finished navigation: an error or a note in the
// status line, a video or picture overlay, or a new document for the loop.
func (m *Model) onPageLoaded(v pageLoadedMsg) tea.Cmd {
	if v.seq != m.navSeq || m.navStopped { // superseded by a later navigation, or stopped
		m.removeDownload(v.video)
		return nil
	}
	if v.err != nil || v.line != "" || v.video != "" || v.stream != nil {
		m.documentSeq = m.navSeq // the page on screen stays, and its links work
	}
	if errors.Is(v.err, context.Canceled) {
		m.loadState = tea.ProgramStateIdle
		return nil // cancelled by the reader
	}
	if v.err != nil {
		m.loadState = tea.ProgramStateError
		m.policy.Trace.Record("navigation_error", map[string]any{"url": m.navURL, "final_url": v.finalURL, "error": v.err.Error(), "sequence": v.seq})
		m.setStatus(statusFailure, "load failed: "+v.err.Error()) // errors echo page-controlled input
		return nil
	}
	if v.line != "" {
		m.loadState = tea.ProgramStateDone
		m.setStatus(statusPlain, v.line) // not presented; the current page stays
		return nil
	}
	if v.video != "" {
		m.loadState = tea.ProgramStateDone
		return m.startPlayer(v.video, nil) // an overlay: history and the page stay
	}
	if v.stream != nil {
		m.loadState = tea.ProgramStateDone
		return m.startStream(v.stream, nil) // likewise
	}
	m.current = v.base
	m.policy.Trace.Record("navigation_commit", map[string]any{"url": v.base.String(), "sequence": v.seq})
	m.resetView = true
	m.hoverActive, m.hoverRefresh = false, false
	// History moves only now, on success, so Back/Forward always name
	// the page on screen.
	if v.hist == pushNew {
		m.history = append(m.history[:m.hIndex+1], v.base.String())
		m.hIndex = len(m.history) - 1
	} else if v.hist >= 0 && v.hist < len(m.history) {
		m.hIndex = v.hist
		m.history[v.hist] = v.base.String() // a redirect may have moved it
	}
	cmds := []tea.Cmd{m.closeMedia(), m.leaveForms(), m.leaveElement()}
	if v.img != nil {
		m.loadState = tea.ProgramStateDone
		view, cmd := newMediaView(v.img, v.player, m.pictureOptions(), m.cols, m.viewRows())
		m.media = view
		m.clearStatus()
		return tea.Batch(append(cmds, cmd)...)
	}
	p := m.policy
	p.Origin = v.base
	if m.profile.Fetch != profile.FetchAllowlist {
		p.AllowHosts = nil // the page's own fetch(): the hosts are for allowlist only
	}
	m.documentNav = m.loop.LoadPage(v.html, v.base.String(), netpolicy.New(p))
	m.documentSeq = m.navSeq
	m.setStatus(statusPlain, "loading "+v.base.String())
	return tea.Batch(cmds...)
}

// onFrame installs a rendered frame from the loop, newest first, and settles
// what the status line says about it.
func (m *Model) onFrame(v loop.FrameMsg) tea.Cmd {
	if v.Navigation != 0 && !m.loop.NavigationCurrent(v.Navigation) {
		return nil
	}
	if m.holdFrames() {
		held := v // the newest frame wins; it is replayed when the terminal answers
		m.heldFrame = &held
		return nil
	}
	// Frames arrive from the render worker; drop anything older than
	// what is on screen so a slow render cannot regress the view.
	if v.Gen <= m.lastFrame {
		return nil
	}
	if m.resetView {
		m.embeddedFocus = false
	}
	if m.documentSeq == m.navSeq && m.resetView && m.media == nil {
		defer func() {
			if v.Err != nil || m.resetView {
				m.loadState = tea.ProgramStateError
			} else {
				m.loadState = tea.ProgramStateDone
			}
		}()
	}
	m.lastFrame = v.Gen
	if v.Err == nil || v.Chunk.Count > 0 {
		m.gen = v.Gen
	}
	if v.Err == nil {
		m.frameRegions = v.FrameRegions
		m.linkNodes, m.buttonNodes, m.videoNodes = v.LinkNodes, v.ButtonNodes, v.VideoNodes
		m.videos, m.frameWidth = v.Videos, v.Width
	}
	oldChunk := m.chunk
	m.chunk, m.chunkFailed = v.Chunk, v.Err != nil && v.Chunk.Count > 0
	if v.Err != nil {
		m.setStatus(statusRender, "render: "+v.Err.Error())
		if m.chunkFailed {
			return m.leaveForms()
		}
		return nil
	}
	warnings := append(statusWarnings(v.Result.Warnings), v.Warnings...) // nthtml's, then the loader's
	switch {
	case m.status.sticky() || m.prompting():
		// Reflow and resource warnings do not resolve a page/script failure
		// or answer a pending navigation confirmation.
	case len(warnings) > 0:
		m.setStatus(statusWarning, "[page warning] "+strings.Join(warnings, "; "))
		if len(warnings) == 1 && strings.HasPrefix(warnings[0], "image ") {
			m.setStatus(statusWarning, "[image warning] "+warnings[0])
		}
	case m.status.kind == statusRender || m.status.kind == statusPaint:
		m.clearStatus()
	case m.resetView && m.status.kind != statusFocus:
		m.clearStatus() // the page's first frame: "loading …" is over (a focus line set by the page stays)
	}
	if v.Painted != nil {
		m.hoverRefresh = m.hoverActive
		return m.installCSSFrame(v)
	}
	if v.Chunk.Count == 0 {
		m.setStatus(statusRender, "render: missing initial CSS band")
		return nil
	}
	if m.viewer == nil {
		// viewerOptions leaves ReflowTypeset off, which is what the host
		// wants: the loop re-flows on Resize, at its own width, off the
		// UI goroutine; the viewer must never re-render on its own.
		opts := viewerOptions
		opts.HostPainted = false
		opts.Session = m.session
		m.viewer = nthtml.NewWithOptions(v.Result, opts)
		m.resetView = false
		cmd := tea.Batch(m.viewer.Init(), m.viewer.SetBounds(0, 0, m.pictureCols(), m.viewRows()))
		m.loop.Resize(m.documentWidth())
		return tea.Batch(cmd, m.finishChunk(), m.applyRing(false))
	}
	// Re-flow in place (nthtml v0.1.0 Model.SetResult). SetResult resets
	// scroll, zoom, search and the focused link; the host puts the scroll
	// offset back from the previous crop so a page that re-flows
	// continuously stays where the reader left it. Pan clamps to the new
	// page, so a shorter page simply ends at its bottom. Zoom is not
	// recoverable through the public API (design §11).
	crop := m.viewer.Picture().Crop()
	if oldChunk.Count > 0 {
		if viewport, ok := m.viewer.DocumentViewport(); ok {
			crop = viewport
		}
	}
	cmd := m.viewer.SetResult(v.Result)
	m.loop.Resize(m.documentWidth()) // no-op unless the terminal's pixel geometry changed
	if m.resetView || crop.Empty() || v.Chunk.Count > 0 && (oldChunk.Index != v.Chunk.Index || v.Chunk.Anchor != "" || v.Chunk.Bottom) {
		scroll := m.resetView // a new page's script focus scrolls into view, as in browsers
		m.resetView = false
		return tea.Batch(cmd, m.finishChunk(), m.applyRing(scroll))
	}
	// Pan first: it is relative to the origin SetResult just reset to.
	pan := m.viewer.Pan(crop.Min.X, crop.Min.Y)
	return tea.Batch(cmd, pan, m.applyRing(false))
}

// onMouseRelease turns a press and release on one cell into a click the page
// sees first. handled is false when the viewer should see the release too.
func (m *Model) onMouseRelease(v tea.MouseReleaseMsg) (cmd tea.Cmd, handled bool) {
	if m.overlay() {
		return nil, true
	}
	p := image.Pt(v.X, v.Y)
	click := m.pressed && p == m.pressCell && (v.Button == tea.MouseLeft || v.Button == tea.MouseNone)
	// Presentation may be in flight at release. Give the same visible target
	// one short opportunity to settle and revalidate on the current raster.
	if click && m.cssPainted && m.pressNode != 0 {
		m.pressed = false
		m.pointerReleaseDeadline = time.Now().Add(350 * time.Millisecond)
		m.clickGen = 0
		m.finishPointerRelease()
		v.Button = tea.MouseRight
		return m.viewer.Update(v), true
	}
	if m.cssPainted && (!m.frameInputReady() || m.pressGen != m.gen) {
		m.pressed = false
		v.Button = tea.MouseRight
		return m.viewer.Update(v), true
	}
	m.pressed = false
	if click && m.viewer != nil {
		if m.pressGen == m.gen && m.frameInputReady() {
			if link, ok := m.viewer.LinkAtCell(p); ok {
				m.loop.LinkActivatedAt(m.gen, link)
			} else if area, ok := m.viewer.CellToDocument(p); ok {
				m.loop.ClickAtFrame(m.gen, area)
			}
		}
		// Finish selection without a second activation. The host owns link
		// dispatch so scripts can preventDefault before fragment navigation.
		release := v
		release.Button = tea.MouseRight
		return m.viewer.Update(release), true
	}
	return nil, false
}

// targetAtCell is the iframe, button or video at a cell. A press on one counts
// also when the page is painted again before the release.
func (m *Model) targetAtCell(cell image.Point) (node dom.NodeID, area image.Rectangle, button bool) {
	area, ok := m.viewer.CellToDocument(cell)
	if !ok {
		return 0, area, false
	}
	for _, region := range m.frameRegions {
		if area.Overlaps(region.Bounds) {
			return region.Node, area, false
		}
	}
	if len(m.buttonNodes)+len(m.videoNodes) == 0 {
		return 0, area, false
	}
	source, _ := m.viewer.Result().SourceAt(area.Min.Add(area.Size().Div(2)))
	if node, button = m.buttonNodes[source]; !button {
		node = m.videoNodes[source]
	}
	return node, area, button
}

func (m *Model) finishPointerRelease() {
	if m.pointerReleaseDeadline.IsZero() {
		return
	}
	if time.Now().After(m.pointerReleaseDeadline) || m.closing || m.overlay() || m.resetView ||
		m.documentNav != m.pressNav || m.navSeq != m.pressSequence || m.navSeq != m.documentSeq {
		m.pointerReleaseDeadline = time.Time{}
		return
	}
	if !m.frameInputReady() || m.gen == m.clickGen {
		return
	}
	m.clickGen, m.clickUntil = m.gen, m.pointerReleaseDeadline
	m.pointerReleaseDeadline = time.Time{}
	link, ok := m.viewer.LinkAtCell(m.pressCell)
	if ok {
		if m.linkNodes[link.Anchor] == m.pressNode && link.Href == m.pressHref {
			m.loop.LinkActivatedAt(m.gen, link)
		}
		return
	}
	if node, area, button := m.targetAtCell(m.pressCell); node != m.pressNode || m.pressHref != "" {
		return // another one has taken its place
	} else if button {
		m.loop.ClickButtonAtFrame(m.gen, area, node)
	} else {
		m.loop.ClickAtFrame(m.gen, area)
	}
}

// onMouseWheel scrolls an embedded frame or pages a chunked document.
// handled is false when the viewer should scroll.
func (m *Model) onMouseWheel(v tea.MouseWheelMsg) (cmd tea.Cmd, handled bool) {
	if !m.overlay() && m.viewer != nil {
		if area, ok := m.viewer.CellToDocument(image.Pt(v.X, v.Y)); ok {
			delta := image.Point{}
			switch v.Button {
			case tea.MouseWheelDown:
				delta.Y = 40
			case tea.MouseWheelUp:
				delta.Y = -40
			case tea.MouseWheelRight:
				delta.X = 40
			case tea.MouseWheelLeft:
				delta.X = -40
			}
			for _, region := range m.frameRegions {
				if region.Bounds.Overlaps(area) && delta != (image.Point{}) && !m.overVideo(image.Pt(v.X, v.Y)) {
					if m.frameInputReady() {
						m.loop.ScrollFrameAt(m.gen, area, delta)
					}
					return nil, true
				}
			}
		}
	}
	if !m.overlay() && m.chunk.Count > 0 {
		key := ""
		if v.Button == tea.MouseWheelDown {
			key = "down"
		}
		if v.Button == tea.MouseWheelUp {
			key = "up"
		}
		if key != "" && m.chunkKey(key) {
			return nil, true
		}
	}
	return nil, false
}

// onKey routes a key press: overlays, prompts and form editing first, then
// the browser's own keys. handled is false when the viewer should see next,
// which is the key itself or the one a glynx browsing key stands for.
func (m *Model) onKey(v tea.KeyPressMsg) (next tea.KeyPressMsg, cmd tea.Cmd, handled bool) {
	// A question comes before the video: the two bottom lines show it.
	if m.scriptPermissionKey(v.String()) {
		return v, nil, true
	}
	searching := m.viewer != nil && m.viewer.SearchInputActive()
	if !searching {
		if handled, cmd := m.videoPromptKey(v.String()); handled {
			return v, cmd, true
		}
	}
	if m.pendingNav != "" && !searching {
		switch v.String() {
		case "enter":
			href := m.pendingNav
			plan := m.pendingScript
			m.pendingScript = nil
			m.pendingNav = ""
			if plan != nil {
				m.scriptNavCount = 0
				return v, m.executeScriptNavigation(*plan, byReader), true // the reader saw the address and agreed
			}
			return v, m.navigate(href, pushNew, reachAny, byReader), true // the reader confirmed: any origin
		case "esc":
			m.pendingScript = nil
			m.pendingNav = ""
			m.tookBack = time.Now()
			m.setStatus(statusPlain, "stayed on "+m.current.String())
			return v, nil, true
		}
	}
	if v.String() == "esc" {
		if m.loadingVideo != nil && !searching && m.mode == modeBrowse {
			m.dropVideoRequest(jsvm.VideoStopped)
			m.setStatus(statusPlain, "stopped loading")
			return v, nil, true
		}
		if m.downloading.Load() {
			m.stopLoading("download cancelled")
			return v, nil, true
		}
	}
	fromVideo := false // the key takes the keys from the video to the page
	switch {
	case m.player == nil:
	case !m.player.inline():
		if handled, cmd := m.playerKey(v); handled {
			return v, tea.Batch(cmd, m.reportElement()), true
		}
	case m.mode == modeBrowse && !searching:
		had := m.player.keys
		cmd, handled, scrolls := m.inlineKey(v)
		if handled {
			return v, tea.Batch(cmd, m.reportElement()), true
		}
		if scrolls {
			return v, nil, false
		}
		fromVideo = had && !m.player.keys
	}
	if !searching {
		if m.glynx && m.mode == modeBrowse && !m.overlay() && (!m.embeddedFocus || fromVideo) && !m.prompting() {
			switch v.String() {
			case "g":
				return v, m.openAddress(), true
			case "left":
				return v, m.step(-1), true
			case "f":
				return v, m.step(1), true
			case "right":
				v = tea.KeyPressMsg{Code: tea.KeyEnter}
			case "down":
				v = tea.KeyPressMsg{Code: tea.KeyTab}
			case "up":
				v = tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
			}
		}
		if m.media != nil {
			switch v.String() {
			case "esc":
				return v, m.step(-1), true
			case "q", "ctrl+c", "backspace", "alt+left", "alt+right":
			default:
				return v, nil, true
			}
		} else if handled, cmd := m.formKey(v); handled {
			return v, cmd, true
		}
		if v.String() == "esc" && m.navSeq != m.documentSeq { // nothing has come yet
			m.stopLoading("stopped loading")
			return v, nil, true
		}
		switch v.String() {
		case "q", "ctrl+c":
			return v, m.quit(), true
		case "backspace", "alt+left":
			return v, m.step(-1), true
		case "alt+right":
			return v, m.step(+1), true
		case "ctrl+r":
			m.scriptNavCount = 0
			if m.current != nil {
				return v, m.navigate(m.current.String(), m.hIndex, m.admittedReach(), byReader), true
			}
			return v, nil, true
		}
		if m.overlay() {
			return v, nil, true
		}
		// The terminal keeps its own navigation keys; the page gets a copy
		// as keydown and cannot swallow them. Text typed into the viewer's
		// / search box never reaches the page.
		if m.embeddedFocus {
			switch v.String() {
			case "esc":
				m.embeddedFocus = false
				m.loop.LeaveFrameFocus()
				return v, nil, true
			case "up", "down", "left", "right", "pgup", "pgdown", "home", "end":
				if m.frameInputReady() {
					m.loop.ScrollFocusedFrameAt(m.gen, v.String())
				}
				return v, nil, true
			}
		}
		if m.frameInputReady() {
			m.loop.InputAt(m.gen, v)
		}
		if m.chunkKey(v.String()) {
			return v, nil, true
		}
	}
	return v, nil, false
}

// stopLoading gives up the navigation under way; the page on screen stays.
func (m *Model) stopLoading(said string) {
	m.navCancel()
	m.navStopped, m.documentSeq, m.loadState = true, m.navSeq, tea.ProgramStateIdle
	m.setStatus(statusPlain, said)
}

// overlay reports a picture or video in the page's place.
func (m *Model) overlay() bool {
	return m.player != nil && !m.player.inline() || m.media != nil || len(m.scriptPermissions) > 0
}

// quit starts shutdown: graphics are cleaned up, then the program ends.
func (m *Model) quit() tea.Cmd {
	m.closing = true
	if m.navCancel != nil {
		m.navCancel()
	}
	closeCmd := tea.Batch(m.leaveVideo(), m.closeMedia())
	if m.viewer != nil {
		closeCmd = tea.Batch(closeCmd, m.viewer.Close())
	}
	return tea.Sequence(closeCmd, tea.Tick(shutdownGrace, func(time.Time) tea.Msg { return shutdownReadyMsg{} }))
}

// viewRows is the viewer's height: the terminal minus the two status lines
// and, while a textarea is edited, its editor panel.
func (m *Model) viewRows() int { return max(1, m.rows-2-m.panelRows()) }

// step moves through history. Pages are always re-fetched (no cache) so a
// Back never shows state a script produced earlier.
func (m *Model) step(delta int) tea.Cmd {
	m.scriptNavCount = 0
	i := m.hIndex + delta
	if i < 0 || i >= len(m.history) {
		return nil
	}
	return m.navigate(m.history[i], i, m.admittedReach(), byReader) // hIndex moves when the load succeeds
}

func (m *Model) View() tea.View {
	body := ""
	if m.player != nil && !m.player.inline() {
		body = m.player.pic.View()
	} else if m.media != nil {
		body = m.media.view()
	} else if m.viewer != nil {
		body = m.withVideo(m.viewer.View())
	}
	// The body always spans the rows above the status lines, so they sit at
	// the bottom of the terminal while a page loads, under a short page, or
	// beside a picture narrower than the terminal.
	if rows, have := m.viewRows(), strings.Count(body, "\n")+1; have < rows {
		body += strings.Repeat("\n", rows-have)
	}
	// Everything on these two lines passed clean() when stored; truncation
	// only measures width. No page text reaches here unfiltered.
	status := statusLine(m.status, m.cols)
	if line, ok := m.formStatus(); ok && !m.prompting() {
		status = line // the editor or chooser; a question always wins
	}
	searching := m.viewer != nil && m.viewer.SearchInputActive()
	if prompt := m.prompt(); prompt != "" {
		status = ansi.Truncate(prompt, max(1, m.cols), "…")
	}
	if m.addressOpen {
		status = m.address.View()
	}
	pos := ""
	if m.chunk.Count > 0 {
		pos = fmt.Sprintf(" · chunk %d/%d · [ ] chunks", m.chunk.Index+1, m.chunk.Count)
	}
	if len(m.history) > 1 {
		pos += fmt.Sprintf(" · %d/%d", m.hIndex+1, len(m.history))
	}
	enforced := ""
	if m.notEnforced {
		enforced = " (not OS-enforced)"
	}
	name, keys := "ntbrowser", "Tab focus · Enter open · ⌫ back · ⌥→ fwd · ^L address"
	if m.glynx {
		name, keys = "glynx", "↑↓ focus · → open · ← back · f fwd · g address/search"
	}
	copyHint := ""
	if m.status.text != "" && m.profile.Clipboard == profile.ClipboardCopy {
		copyHint = " · Alt+C copy status"
	}
	help := "\n " + name + copyHint + " · " + ansi.Truncate(clean(m.title), 40, "…") + pos + " · profile " + clean(m.profile.Name) + enforced + " · " + keys + " · ^R reload · / search · q quit"
	if h := m.helpLine(); h != "" {
		help = "\n" + h
	}
	if searching {
		status = ansi.Truncate(clean("/"+m.viewer.SearchInput()), max(1, m.cols), "…")
		help = "\n Enter find · Esc cancel · ^C quit"
	}
	if m.player != nil && !m.prompting() && !m.addressOpen && !searching && (m.mode == modeBrowse || !m.player.inline()) {
		var line string
		status, line = m.videoLines(status, strings.TrimPrefix(help, "\n "))
		status, help = ansi.Truncate(status, max(1, m.cols), "…"), "\n "+line
	}
	if m.pendingVideo != nil {
		help = "\n " + m.videoPromptHelp()
	}
	if len(m.scriptPermissions) > 0 {
		help = "\n Alt+O allow once · Alt+S session · Esc deny · q quit"
		if ansi.StringWidth(m.scriptPermissionStatus()) > m.cols {
			help = "\n Widen terminal to view both origins before allowing · Esc deny"
		}
	}
	if m.addressOpen {
		help = "\n Enter open · Esc cancel · Ctrl+U clear · Ctrl+C quit"
		if m.addressError != "" {
			help = "\n" + chromeLine(m.addressError, m.cols, errorLineStyle)
		}
	}
	if m.debug.open {
		body += "\n" + m.debugView()
	}
	v := tea.NewView(body + "\n" + status + help)
	if m.programStatus && !m.closing {
		state := m.loadState
		if m.navSeq == 0 {
			state = tea.ProgramStateIdle
		}
		if m.loadingVideo != nil {
			state = tea.ProgramStateWorking
		}
		ps := &tea.ProgramStatus{App: name, State: state, ID: fmt.Sprintf("page/%d", m.navSeq)}
		if m.prompting() {
			ps.State, ps.Kind = tea.ProgramStateBlocked, tea.ProgramStatusKindPermission
		}
		v.ProgramStatus = ps
	}
	v.AltScreen = true
	if !m.closing {
		v.MouseMode = tea.MouseModeAllMotion
	}
	return v
}

// readLocal is the host's own file access, bounded like nthtml's parser.
// It lives in the app, never in jsvm; open is Options.OpenLocal.
func readLocal(open func(path string) (io.ReadCloser, error), path string) (string, error) {
	if open == nil {
		return "", fmt.Errorf("local files disabled in this build: %s", path)
	}
	r, err := open(path)
	if err != nil {
		return "", err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, int64(document.DefaultLimits.Bytes)+1))
	if err != nil {
		return "", err
	}
	if len(b) > document.DefaultLimits.Bytes {
		return "", document.ErrLimit
	}
	return string(b), nil
}

// statusWarnings drops nthtml's notes about SVG elements it skipped: browsers
// ignore those elements silently and the rest of the SVG still draws, so they
// would only push real warnings off the status line.
func statusWarnings(warnings []string) []string {
	var out []string
	for _, w := range warnings {
		if !strings.HasPrefix(w, "svg: skipped unsupported element ") {
			out = append(out, w)
		}
	}
	return out
}
