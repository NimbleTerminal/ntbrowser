// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"context"
	"image"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"nimbleterminal.dev/ntmediabox"

	"nimbleterminal.dev/ntbrowser/hls"
	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/loop"
	"nimbleterminal.dev/ntbrowser/netpolicy"
	"nimbleterminal.dev/ntbrowser/origin"
)

// The <video> of a page, or of an iframe in it, uses the player that a link to
// a video uses. Its address passes the gates that such a link would pass, from
// the page the reader is on: an iframe has no say in that. The answer can only
// become a video, never a page, and what happens to the video is told to the
// document that started it.

// tellEvery is the shortest time between two reports of nothing but progress.
const tellEvery = 250 * time.Millisecond

// askAgainAfter is how long scripts have to wait with another question once one
// has gone without a yes: an Enter on its way answers what the reader has read.
const askAgainAfter = time.Second

type elementLoadedMsg struct {
	seq uint64
	pageLoadedMsg
}

// sameStart reports whether v is about the start a.
func sameStart(a *loop.VideoMsg, v loop.VideoMsg) bool {
	return a != nil && a.Target == v.Target && a.Start == v.Start
}

// sameDocument reports whether v is about the document that made the start a.
func sameDocument(a *loop.VideoMsg, v loop.VideoMsg) bool {
	if a == nil {
		return false
	}
	document := a.Target
	document.Node = v.Target.Node
	return document == v.Target
}

// onVideoCommand does what a document wants of the player.
func (m *Model) onVideoCommand(v loop.VideoMsg) tea.Cmd {
	switch {
	case v.Kind == jsvm.VideoPlay:
		return m.playElement(v)
	case v.Leaves():
		return m.documentLeaves(v)
	case v.Kind == jsvm.VideoSound:
		m.onElementSound(v)
		return nil
	case sameStart(m.pendingVideo, v):
		m.dropVideoPrompt(jsvm.VideoStopped)
		m.tookBack = time.Now()
		return nil
	case sameStart(m.loadingVideo, v):
		m.dropVideoRequest(jsvm.VideoStopped)
		m.clearStatus()
		return nil
	case m.player == nil || !sameStart(m.player.element, v):
		return nil // it has ended, and the document will hear so
	}
	p := m.player
	p.element.Seq = v.Seq
	switch v.Kind {
	case jsvm.VideoStop:
		return m.closePlayer()
	case jsvm.VideoPause:
		m.setPlaying(false)
	case jsvm.VideoSeek:
		if p.stream == nil {
			p.seekTo = &v.At
			m.seekFile()
		} else if p.stream.session.Seek(v.At) {
			p.seeks++
		}
	}
	return m.reportElement()
}

// documentLeaves ends all that a document in an iframe has started.
func (m *Model) documentLeaves(v loop.VideoMsg) tea.Cmd {
	if sameDocument(m.pendingVideo, v) {
		m.dropVideoPrompt(jsvm.VideoStopped)
		m.tookBack = time.Now()
	}
	if sameDocument(m.loadingVideo, v) {
		m.dropVideoRequest(jsvm.VideoStopped)
		m.clearStatus()
	}
	if m.player != nil && sameDocument(m.player.element, v) {
		return m.closePlayer()
	}
	return nil
}

// seekFile passes a script's newest seek on once the helper has done the one
// before. Each is a message to it, and a page can make any number.
func (m *Model) seekFile() {
	if p := m.player; p.seekTo != nil && p.status.Gen == m.bridge.client.Gen() {
		at := *p.seekTo
		p.seekTo = nil
		m.command(m.bridge.client.Seek(at))
	}
}

// justTookBack reports that a question has gone without a yes: the page closed
// its own, or the reader closed it. Another one now would get a key that the
// reader means for the first, or for the page.
func (m *Model) justTookBack() bool { return time.Since(m.tookBack) < askAgainAfter }

// playElement judges a start as if the reader had clicked a link to the video
// in the page.
func (m *Model) playElement(v loop.VideoMsg) tea.Cmd {
	if v.Target.Navigation != m.documentNav {
		return nil // nobody is left to hear
	}
	if p := m.player; p != nil && p.element != nil && p.element.Target == v.Target && p.element.Href == v.Href {
		m.dropVideoRequest(jsvm.VideoReplaced) // the last press wins
		p.element, p.keys = &v, true           // it was paused
		m.pageSound(v)
		m.setPlaying(true)
		return m.reportElement()
	}
	if m.prompting() || m.media != nil {
		m.tell(v, jsvm.VideoState{Phase: jsvm.VideoDenied})
		return nil
	}
	u, err := url.Parse(v.Href)
	switch {
	case err != nil:
		m.failElement(v, "bad address: "+err.Error())
		return nil
	case u.Scheme != "http" && u.Scheme != "https":
		m.failElement(v, "refusing to open "+u.Scheme)
		return nil
	case hostOf(u) == "":
		m.failElement(v, "bad address: "+u.Redacted())
		return nil
	case m.bridge == nil:
		m.failElement(v, "there is no media helper")
		return nil
	case m.bridge.dead.Load():
		m.failElement(v, helperStopped)
		return nil
	}
	switch m.nav {
	case NavFree:
		return m.requestVideo(v, reachAny)
	case NavAllowlist:
		p := m.policy
		p.Origin = m.current
		if err := p.Allowed(u); err != nil {
			m.failElement(v, "blocked: "+err.Error())
			return nil
		}
		return m.requestVideo(v, reachAllowed)
	case NavConfirm:
		if origin.Same(m.current, u) {
			return m.requestVideo(v, reachAllowed)
		}
		m.dropVideoRequest(jsvm.VideoReplaced)
		m.pendingVideo = &v
		return nil
	}
	m.failElement(v, "blocked: navigation is off in this profile")
	return nil
}

// requestVideo asks the server. It has nothing to do with a navigation that
// may be under way, and the video that plays goes on until this one is there.
func (m *Model) requestVideo(v loop.VideoMsg, to reach) tea.Cmd {
	m.dropVideoRequest(jsvm.VideoReplaced)
	m.videoSeq++
	seq, gates, limit := m.videoSeq, m.profile, int64(m.pageBodyLimit())
	policy := m.fetchPolicy(to)
	if v.Framed() {
		policy.Cookies = nil // as for everything of an iframe
	}
	target := m.videoTarget(to, !v.Framed(), new(atomic.Bool))
	target.only = true
	ctx, cancel := context.WithCancel(context.Background())
	m.loadingVideo, m.videoCancel = &v, cancel
	m.policy.Trace.Record("video_start", map[string]any{"url": v.Href, "framed": v.Framed(), "sequence": seq})
	m.setStatus(statusPlain, "loading video")
	return func() tea.Msg {
		defer cancel()
		return elementLoadedMsg{seq, load(ctx, cancel, netpolicy.New(policy), v.Href, gates, limit, target, pageLoadedMsg{by: byReader})}
	}
}

func (m *Model) onElementLoaded(v elementLoadedMsg) tea.Cmd {
	if v.seq != m.videoSeq || m.loadingVideo == nil { // superseded or stopped
		m.removeDownload(v.video)
		return nil
	}
	element := m.loadingVideo
	m.loadingVideo, m.videoCancel = nil, nil
	switch {
	case v.err != nil:
		m.failElement(*element, "load failed: "+v.err.Error())
	case m.bridge.dead.Load(): // meanwhile, and nothing would say so again
		m.removeDownload(v.video)
		m.failElement(*element, helperStopped)
	case v.video != "":
		return m.startPlayer(v.video, element)
	case v.stream != nil:
		return m.startStream(v.stream, element)
	default:
		m.failElement(*element, v.line)
	}
	return nil
}

// dropVideoRequest gives up the request under way, if there is one.
func (m *Model) dropVideoRequest(phase jsvm.VideoPhase) {
	if m.loadingVideo == nil {
		return
	}
	v := *m.loadingVideo
	m.videoCancel()
	m.loadingVideo, m.videoCancel = nil, nil
	m.tell(v, jsvm.VideoState{Phase: phase})
}

// dropVideoPrompt closes the question, if it is open.
func (m *Model) dropVideoPrompt(phase jsvm.VideoPhase) {
	if m.pendingVideo == nil {
		return
	}
	v := *m.pendingVideo
	m.pendingVideo = nil
	m.tell(v, jsvm.VideoState{Phase: phase})
}

// leaveVideo ends whatever plays, or is about to.
func (m *Model) leaveVideo() tea.Cmd {
	m.dropVideoPrompt(jsvm.VideoStopped)
	m.dropVideoRequest(jsvm.VideoStopped)
	return m.closePlayer()
}

// leaveElement is leaveVideo for a page that has been replaced. A video that
// was a link does not belong to it.
func (m *Model) leaveElement() tea.Cmd {
	if m.player != nil && m.player.element == nil {
		m.dropVideoPrompt(jsvm.VideoStopped)
		m.dropVideoRequest(jsvm.VideoStopped)
		return nil
	}
	return m.leaveVideo()
}

// failElement says why a start came to nothing.
func (m *Model) failElement(v loop.VideoMsg, reason string) {
	m.setStatus(statusFailure, "video: "+reason)
	m.tell(v, jsvm.VideoState{Phase: jsvm.VideoFailed, Reason: clean(reason)})
}

// tell reports on a start to the document it came from. One without running
// scripts still has a layout.
func (m *Model) tell(v loop.VideoMsg, st jsvm.VideoState) {
	st.Start, st.Seq = v.Start, v.Seq
	m.loop.SetVideo(v.Target, st)
}

// tellElement tells the player's element, if it has one, of a phase and of the
// player's figures.
func (m *Model) tellElement(phase jsvm.VideoPhase) {
	p := m.player
	if p == nil || p.element == nil {
		return
	}
	st := p.elementState()
	st.Phase = phase
	p.told, p.toldAt = st, time.Now()
	m.tell(*p.element, st)
}

// reportElement tells the player's element what has changed: a new phase at
// once, progress now and then. A video that has ended or failed makes room for
// the page.
func (m *Model) reportElement() tea.Cmd {
	p := m.player
	if p == nil || p.element == nil {
		return nil
	}
	phase, failure := p.elementPhase()
	switch phase {
	case jsvm.VideoFailed:
		element := *p.element
		p.element = nil // it hears of the failure instead of the end
		cmd := m.closePlayer()
		m.failElement(element, failure)
		return cmd
	case jsvm.VideoEnded:
		return m.endPlayer(phase)
	}
	old, paused := p.state.Seeks != p.seeks, p.state.Phase == hls.Paused
	if p.stream == nil {
		old, paused = p.seekTo != nil || p.status.Gen != m.bridge.client.Gen(), p.status.State == ntmediabox.Paused
	}
	if old || paused && p.playing {
		return nil // the figures are from before a seek, or before it went on
	}
	st := p.elementState()
	st.Phase = phase
	progress := p.told
	progress.Position, progress.Buffered = st.Position, st.Buffered
	if st != progress || st != p.told && time.Since(p.toldAt) >= tellEvery {
		m.tellElement(phase)
	}
	return nil
}

func (p *player) elementPhase() (phase jsvm.VideoPhase, failure string) {
	ready := false
	switch {
	case p.dead:
		return jsvm.VideoFailed, helperStopped
	case p.stream != nil:
		switch p.state.Phase {
		case hls.Failed:
			return jsvm.VideoFailed, "can't play: " + p.state.Err.Error()
		case hls.Ended:
			return jsvm.VideoEnded, ""
		case hls.Playing:
			ready = true
		}
	default:
		switch p.status.State {
		case ntmediabox.Failed:
			return jsvm.VideoFailed, "can't play: " + p.status.Err
		case ntmediabox.Ended:
			return jsvm.VideoEnded, ""
		case ntmediabox.Playing:
			ready = true
		}
	}
	switch {
	case p.shape == image.Point{}:
		return jsvm.VideoWaiting, ""
	case !p.playing:
		return jsvm.VideoPaused, "" // whatever the helper is busy with
	case ready:
		return jsvm.VideoPlaying, ""
	}
	return jsvm.VideoWaiting, ""
}

func (p *player) elementState() jsvm.VideoState {
	st := jsvm.VideoState{Start: p.element.Start, Seq: p.element.Seq, Width: p.shape.X, Height: p.shape.Y, Unmute: p.unmute, Natural: p.naturalSize(), Shown: p.shape != image.Point{}}
	if p.stream == nil {
		st.Position, st.Duration = p.status.Position, p.status.Duration
		st.Buffered = max(st.Duration-st.Position, 0) // the file is all there
		return st
	}
	st.Live, st.Position, st.Duration, st.Buffered = p.state.Live, p.state.Position, p.state.Duration, p.state.Buffered
	if st.Live {
		st.Position, st.Duration = p.state.Played, 0
	}
	if p.state.Width > 0 && p.state.Height > 0 {
		st.Width, st.Height = p.state.Width, p.state.Height
	}
	return st
}

// naturalSize is what the page lays the element out for; zero while unknown. A
// stream's is that of its best quality: the one that plays is chosen by the size
// of the picture, and may not decide it in turn. Of a file, only the shape is
// known, since the helper scales every frame to the size it is asked for.
func (p *player) naturalSize() image.Point {
	const width = 300 // of a video without any size, as before its shape was known
	if p.state.Best != (image.Point{}) || p.shape.X == 0 {
		return p.state.Best
	}
	return image.Pt(width, max(1, (width*p.shape.Y+p.shape.X/2)/p.shape.X))
}

// prompting reports a question to the reader: about an address, a script or a
// video. No other may take its place.
func (m *Model) prompting() bool {
	return m.pendingNav != "" || m.pendingVideo != nil || len(m.scriptPermissions) > 0
}

// prompt is the open question. It is drawn from what is asked, not from the
// status line, which the page can fill.
func (m *Model) prompt() string {
	switch {
	case len(m.scriptPermissions) > 0:
		return m.scriptPermissionStatus()
	case m.pendingVideo != nil:
		question, _ := m.videoPrompt()
		return question
	case m.pendingNav != "":
		return m.navPrompt
	}
	return ""
}

// hostOf is the host, with its port, that a request for u asks: a name in other
// letters is shown as the one that it stands for. It is empty for an address
// that has none, or one that cannot be asked.
func hostOf(u *url.URL) string {
	o, _ := origin.OfURL(u)
	_, host, _ := strings.Cut(o, "://")
	return host
}

// videoPrompt names the host. In a narrow window it leaves the keys to the
// line below; whole is false when even the host does not fit.
func (m *Model) videoPrompt() (question string, whole bool) {
	host := ""
	if u, err := url.Parse(m.pendingVideo.Href); err == nil {
		host = hostOf(u)
	}
	question = clean("Play video from " + host + "?")
	if host == "" {
		return question, false
	}
	if long := question + " Enter to play · Esc to stay"; ansi.StringWidth(long) <= m.cols {
		return long, true
	}
	return question, ansi.StringWidth(question) <= m.cols
}

func (m *Model) videoPromptHelp() string {
	if _, whole := m.videoPrompt(); !whole {
		return "Widen terminal to view the whole host before playing · Esc stay"
	}
	return "Enter play · Esc stay · ^C quit"
}

func (m *Model) videoPromptKey(key string) (handled bool, cmd tea.Cmd) {
	if m.pendingVideo == nil {
		return false, nil
	}
	switch key {
	case "enter":
		if _, whole := m.videoPrompt(); !whole {
			return true, nil
		}
		v := *m.pendingVideo
		m.pendingVideo = nil
		return true, m.requestVideo(v, reachAny) // the reader saw the host
	case "esc":
		m.dropVideoPrompt(jsvm.VideoDenied)
		m.tookBack = time.Now()
		return true, nil
	}
	return false, nil
}
