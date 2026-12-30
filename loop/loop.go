// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

// Package loop is the orchestrator. One goroutine (the VM goroutine) owns the
// Goja runtime, the dom.Tree, the timer heap and the frame scheduler. Bubble
// Tea's Update goroutine never touches the VM: it posts input through Input
// and LinkActivated and receives FrameMsg / NavigateMsg / LogMsg through the
// Sink. nthtml renders on a worker goroutine from an immutable HTML snapshot.
//
// Neither side ever blocks on the other: the UI posts with tryPost (drop on
// full), and the VM sends through a buffered outbox drained by a forwarder
// goroutine, so a busy Bubble Tea program cannot stall a watchdog slice and a
// slow page cannot stall the terminal.
//
//	[Terminal Key/Mouse] -> tea.Update -> loop.Input ----(inbox)----> VM goroutine
//	                                                                   | dispatch to JS
//	                                                                   | tree dirty?
//	                                                                   v
//	tea.Update <- (outbox) <- FrameMsg(*document.Result) <- render worker <- tree.Serialize()
package loop

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"math"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/grafana/sobek"
	"nimbleterminal.dev/nthtml"
	"nimbleterminal.dev/nthtml/document"

	"nimbleterminal.dev/ntbrowser/devtools"
	"nimbleterminal.dev/ntbrowser/diagnostics"
	"nimbleterminal.dev/ntbrowser/dom"
	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/netpolicy"
	"nimbleterminal.dev/ntbrowser/profile"
	"nimbleterminal.dev/ntbrowser/sessionstorage"
	"nimbleterminal.dev/ntbrowser/subres"
)

// Sink is satisfied by *tea.Program. It may block; the loop never calls it
// from the VM goroutine directly.
type Sink interface{ Send(tea.Msg) }

// Messages the loop sends to the Bubble Tea model.
type (
	FrameMsg struct {
		ButtonNodes  map[string]dom.NodeID
		VideoNodes   map[string]dom.NodeID // the same for the page's videos and iframes
		LinkNodes    map[string]dom.NodeID // serialized anchor to node in this document snapshot
		FrameImage   image.Image
		Videos       []VideoBox // those that can play, of the page and its iframes
		Width        int        // that the page was laid out for
		FrameOrigin  image.Point
		FrameRegions []FrameRegion
		Painted      *nthtml.PaintedResult // CSS layout and initial band, installed atomically
		Navigation   uint64
		Gen          uint64 // monotonically increasing; stale frames are dropped by the host
		Result       *document.Result
		Err          error
		// Warnings are the loader's (a refused stylesheet, an oversize
		// image); Result.Warnings stay nthtml's. Page-controlled text:
		// the host passes them through app.clean.
		Warnings []string
		Chunk    ChunkInfo
	}
	// NavigateMsg carries an absolute URL already resolved against the page
	// base. Admission (scheme, host) is the host's decision.
	// Form marks a form submission (the host words its confirmation
	// differently; the admission gate is the same as for links).
	NavigateMsg struct {
		Href   string
		Form   bool
		Script bool // script-origin form submissions are not reader activation
	}
	WindowScrollMsg struct {
		Navigation uint64
		Position   image.Point
	}
	LogMsg   struct{ Level, Line string }
	TitleMsg struct{ Title string }
)

// Page is one navigation: tree + sandbox + policy. Replacing it discards the
// whole JS heap, which is how cross-page isolation is achieved.
// scheduled is what a page's script asked to run later. It belongs to the
// page: a new page starts with none, and dropPage discards it in one place.
type scheduled struct {
	timers    timerHeap
	animation []frameCB // requestAnimationFrame callbacks waiting for the next frame
	animating []frameCB // the batch being run; a cancelled entry has a nil fn
}

// sched is the current page's scheduled work, or nil without a page.
func (l *Loop) sched() *scheduled {
	if l.page == nil {
		return nil
	}
	return &l.page.scheduled
}

type Page struct {
	// sentTitle is the title last sent to the host (TitleMsg), so a frame
	// after a script retitles the page sends the new one.
	sentTitle    string
	pointerUntil time.Time
	clientRects  map[dom.NodeID]image.Rectangle
	scheduled
	diagramsDisabled               bool
	debugNavigation, debugRevision uint64
	domPins                        map[jsvm.DOMRef]bool
	frameScroll                    image.Point
	scrollEvent                    bool
	windowScroll                   *image.Point
	frameID                        uint64
	frameRevision                  uint64 // of this document, in the hub
	frames                         map[dom.NodeID]*childFrame
	displayedFrames                map[dom.NodeID]framePresentation
	frameFocus                     dom.NodeID // the iframe that the scrolling keys go to
	frameEntered                   bool       // and all others, while it is the focused element

	scriptPermissions map[uint64]*scriptPermission

	moduleLoads        map[string]*moduleLoad
	deferredModules    []*deferredModule
	classicDone        bool
	dynamicOrdered     []*dynamicScript
	dynamicOrderedBusy bool

	pendingLocation  *ScriptNavigateMsg
	locationRequests int
	Tree             *dom.Tree
	Sandbox          *jsvm.Sandbox
	Fetcher          *netpolicy.Fetcher
	Base             string
	loaded           bool
	loadComplete     bool
	dynamicPending   int
	// ctx bounds every request this page starts; cancel fires when the page
	// is replaced or killed, so no completion outlives its runtime.
	ctx         context.Context
	cancel      context.CancelFunc
	paintCtx    context.Context
	paintCancel context.CancelFunc
	killed      bool // runtime dropped (heap or strike budget); the last frame stays
	// boxes are the painted boxes of the last frame shown for this page,
	// used to map a document-pixel hit back to an element (Box.Anchor = id).
	boxes []document.Box
	// result is the last frame's Result (SourceAt refines clicks, forms.go).
	hoverSource string
	result      *document.Result
	frameGen    uint64
	chunkState  *chunkRender // transferred between serial workers; never inspected by VM
	chunkReq    chunkRequest
	chunkInfo   ChunkInfo
	chunkIndex  chunkLookup
	// lastFocus is the focus the host was last told about; focusValue the
	// focused control's value at focus or last commit (change detection).
	lastFocus     dom.NodeID
	focusValue    string
	autofocusDone bool
	// formTasks are submit/reset requests made by script (form hooks); they
	// run after the task that made them, never inside the VM.
	formTasks []func()
	// firing and resetting mark forms whose submit or reset event is being
	// dispatched, so a listener cannot re-request it (forms review #1).
	firing, resetting map[dom.NodeID]bool
	// subres loads the page's stylesheets and images (nil when off).
	subres *subres.Session
	// firstFrame is true until the first frame of this page has rendered;
	// stylesheets discovered while it is true block that frame (decision 3)
	// until styleDeadline (StyleTimeout elapsed) releases it.
	firstFrame    bool
	styleDeadline bool
	// backgrounds are the CSS background sources the last frame reported.
	backgrounds []string
	// budgetWarned remembers which hrefs were already reported over the
	// rule budget, so the status line is not flooded every frame.
	budgetWarned map[string]bool
	// refused holds hrefs nthtml would not render with: dropped for the
	// rest of the page's life (decision 6's belt, independent of CountRules).
	refused map[string]bool
}

type Config struct {
	ReducedMotion                  string // reduce or no-preference (default)
	Hover                          string // none or hover (default)
	DOMLimits                      dom.Limits
	FrameHeight                    int // nonzero only for embedded child raster viewports
	frameHub                       *frameHub
	frameOwner                     *sync.Mutex
	videos                         *videoQueue // shared by all documents of a page
	frameID, frameParent, frameTop uint64
	frameDepth                     int
	frameOpaque                    bool

	Trace       *diagnostics.Recorder
	Chunked     bool          // opt-in semantic chunk renderer; CSS renderer remains the default
	Width       int           // document pixel width handed to nthtml (default 800)
	ColorScheme string        // "light" (default) or "dark": prefers-color-scheme and light-dark() for the page
	MinFrame    time.Duration // minimum spacing between re-flows (default 33ms)
	// PaintDeadline bounds one layout or band paint (default 2s).
	PaintDeadline time.Duration
	RenderLimit   document.Limits
	Fonts         document.FaceSource
	Inbox         int // buffered tasks (default 256)
	Outbox        int // buffered messages to the UI (default 1024)
	Script        jsvm.Config
	// Profile is the frozen security profile. Its zero value has every gate
	// closed: no script runs and fetch() is refused.
	Profile profile.Profile
	// Subresources bounds stylesheet and image loading; zero fields take
	// subres defaults. SubresourceTransport builds the transport for a page
	// base (nil, or Subresources.Mode == subres.ModeOff, loads nothing).
	Subresources         subres.Config
	SubresourceTransport func(base string) subres.Transport
	// LocalStorage is the host's localStorage store, already loaded, bound
	// per document origin like session storage (nil: the gate is closed).
	// LocalStorageSink receives a snapshot after changes, coalesced to one
	// write per second, and once more when the loop stops; nil keeps the
	// store in memory for the run.
	LocalStorage     *sessionstorage.Session
	LocalStorageSink func([]byte) error
}

// localFlushDelay coalesces localStorage writes before the sink runs.
var localFlushDelay = time.Second

type Loop struct {
	scriptSessions     map[profile.ScriptGrant]bool
	scriptPermissionID uint64

	storage         *sessionstorage.Session
	done            chan struct{} // closed when Run has returned, after the final localStorage flush
	localDirty      bool          // localStorage changed since the last sink write
	localPending    bool          // a coalescing flush is scheduled
	localFailed     bool          // the sink failed once; later failures stay quiet
	frameNavigation atomic.Uint64
	locationCommit  atomic.Uint64
	resizeWidth     atomic.Int64
	resizeScheme    atomic.Int32                // 0 unchanged, 1 light, 2 dark; applied with resizeWake
	pageScale       atomic.Uint64               // float64 bits of the device pixel ratio the host lays out for; 0 means 1
	frameSize       atomic.Pointer[image.Point] // of an iframe's window; applied with resizeWake
	resizeWake      chan struct{}
	leaveAsked      atomic.Bool // LeaveFrameFocus found the inbox full
	videoState      videoStates
	videoWake       chan struct{} // videoState has something
	cfg             Config
	sink            Sink
	inbox           chan func()
	outbox          chan tea.Msg
	ctx             context.Context

	page   *Page
	nextID int // timer and animation-callback handles; never reused across pages

	currentFrame   atomic.Uint64
	renderJobs     chan func(*paintWorker)
	paintWake      chan struct{}
	paintQueue     paintQueue
	gen            atomic.Uint64
	navGen         atomic.Uint64 // LoadPage calls, so a stale load can never win
	renderInFlight bool
	pendingFrame   bool
	lastFrame      time.Time
	unseen         time.Time // when an iframe's document sent its page a picture that is not taken up yet
	unseenGen      uint64
	frameTimer     *time.Timer
	timerT         *time.Timer  // armed to the earliest JS timer deadline
	dropped        atomic.Int64 // input events / log lines dropped under back-pressure
}

func New(ctx context.Context, cfg Config, sink Sink) *Loop {
	if cfg.frameOwner == nil {
		cfg.frameOwner = &sync.Mutex{}
	}
	if cfg.videos == nil {
		cfg.videos = newVideoQueue()
	}
	if !cfg.Profile.Diagnostics {
		cfg.Trace = nil
	}
	if cfg.Width <= 0 {
		cfg.Width = 800
	}
	if cfg.Profile.FrameMillis > 0 {
		cfg.MinFrame = time.Duration(cfg.Profile.FrameInterval()) * time.Millisecond
	}
	if cfg.PaintDeadline <= 0 {
		cfg.PaintDeadline = paintDeadline
	}
	if cfg.MinFrame <= 0 {
		cfg.MinFrame = 33 * time.Millisecond
	}
	if cfg.Inbox <= 0 {
		cfg.Inbox = 256
	}
	if cfg.Outbox <= 0 {
		cfg.Outbox = 1024
	}
	if cfg.RenderLimit.Rules <= 0 || cfg.RenderLimit.Rules > document.MaxLimits.Rules {
		cfg.RenderLimit.Rules = 4096 // conservative host default; explicit higher values remain bounded by nthtml
	}
	// Host-only styles have their own allowance; script-mutable DOM ceilings
	// stay unchanged. The serialized CSS twin must also fit nthtml's input cap.
	cfg.DOMLimits.ExternalStyleBytes = max(0, min(cfg.DOMLimits.ExternalStyleBytes, dom.MaxExternalStyleBytes))
	// The page's DOM budget (default 1 MiB, raised by the host's page-bytes
	// flag) plus the host stylesheet allowance must fit nthtml's input cap;
	// the DOM keeps precedence and the stylesheet allowance gives way.
	content := dom.DefaultLimits.TotalBytes
	if cfg.DOMLimits.TotalBytes > 0 {
		content = min(cfg.DOMLimits.TotalBytes, document.MaxLimits.Bytes)
	}
	cfg.DOMLimits.TotalBytes = content
	if cfg.RenderLimit.Bytes == 0 {
		cfg.RenderLimit.Bytes = min(document.MaxLimits.Bytes, content+cfg.DOMLimits.ExternalStyleBytes)
	}
	if cfg.DOMLimits.ExternalStyleBytes > 0 {
		cfg.DOMLimits.ExternalStyleBytes = min(cfg.DOMLimits.ExternalStyleBytes, max(0, min(cfg.RenderLimit.Bytes, document.MaxLimits.Bytes)-content))
	}
	cfg.Subresources = cfg.Subresources.WithDefaults()
	l := &Loop{ctx: ctx, cfg: cfg, sink: sink, inbox: make(chan func(), cfg.Inbox), outbox: make(chan tea.Msg, cfg.Outbox), timerT: stoppedTimer(), frameTimer: stoppedTimer(), done: make(chan struct{})}
	if cfg.Profile.SessionStorage == profile.SessionStorageOn {
		l.storage = sessionstorage.New(cfg.Profile.StorageBytes(), cfg.Profile.StorageTotalBytes())
	}
	if cfg.LocalStorage != nil && cfg.LocalStorageSink != nil {
		cfg.LocalStorage.OnChange(l.localChanged) // runs on this goroutine: writes come from the VM
	}
	l.resizeWake = make(chan struct{}, 1)
	l.videoWake = make(chan struct{}, 1)
	l.renderJobs = make(chan func(*paintWorker), 1)
	l.paintWake = make(chan struct{}, 1)
	l.paintQueue.viewport = nthtml.PaintViewport{Cols: 80, Rows: 24}
	go l.runRenderer()
	go l.forward()
	return l
}

// Run is the VM goroutine. It is the only goroutine that may touch l.page.
// All realms in a frame tree serialize their turns. Each VM is still entered
// only by its own loop; synchronous foreign DOM operations touch plain DOM
// data under this same lock, never another runtime's JS objects.
func (l *Loop) Run() {
	defer close(l.done)
	defer func() {
		l.cfg.frameOwner.Lock()
		defer l.cfg.frameOwner.Unlock()
		l.scriptSessions = nil
		if l.page != nil {
			l.dropPage(l.page)
		}
		l.storage.Clear()
		l.flushLocal() // the last changes reach the file before the process ends
	}()
	for {
		var task func()
		select {
		case <-l.ctx.Done():
			return
		case task = <-l.inbox:
		case <-l.resizeWake:
			task = func() {
				changed := false
				if size := l.frameSize.Load(); size != nil {
					changed = *size != image.Pt(l.cfg.Width, l.cfg.FrameHeight)
					l.cfg.Width, l.cfg.FrameHeight = size.X, size.Y
				} else if width := int(l.resizeWidth.Load()); width > 0 && width != l.cfg.Width {
					// The host reads a page's FrameHeight in SetViewport.
					l.cfg.Width, changed = width, true
				}
				if scheme := schemeName(l.resizeScheme.Load()); scheme != "" && scheme != l.cfg.ColorScheme {
					l.cfg.ColorScheme = scheme
					changed = true
				}
				if p := l.page; p != nil && p.Tree.SetImageViewport(l.cfg.Width, l.Scale()) {
					changed = true
					if !p.killed {
						p.Sandbox.RefreshImageSources()
					}
				}
				if changed {
					l.pendingFrame = true
					l.scheduleFrame()
				}
				if l.page != nil && !l.page.killed && l.page.Sandbox != nil {
					// The window and matchMedia lists follow the new size or
					// scheme; their events run as one watchdog entry.
					l.report(l.page.Sandbox.MediaChanged())
					l.afterTask()
				}
			}
		case <-l.videoWake:
			task = l.takeVideoStates
		case <-l.timerT.C:
			task = l.fireTimers
		case <-l.frameTimer.C:
			task = l.startRender
		}
		func() {
			l.cfg.frameOwner.Lock()
			defer l.cfg.frameOwner.Unlock()
			if l.ctx.Err() != nil {
				return
			}
			if l.leaveAsked.Swap(false) {
				l.leaveFrames()
			}
			// What the host said of a video comes first. A press on one that
			// has just ended would otherwise find it playing, and do nothing.
			select {
			case <-l.videoWake:
				l.takeVideoStates()
				l.afterTask()
			default:
			}
			task()
			l.afterTask()
		}()
	}
}

// forward drains the outbox into the (possibly blocking) sink.
func (l *Loop) forward() {
	var videos chan struct{} // the top page's loop sends for every iframe
	if l.cfg.frameID == 0 {
		videos = l.cfg.videos.wake
	}
	for {
		select {
		case <-l.ctx.Done():
			return
		case m := <-l.outbox:
			l.sink.Send(m)
		case <-videos:
			for _, m := range l.cfg.videos.take() {
				l.sink.Send(m)
			}
		}
	}
}

// send never blocks the VM goroutine. Frames, navigation and titles are
// never dropped (the outbox is sized for them; if it is ever full they
// block, which only happens when the UI goroutine is dead). Log lines are
// droppable.
func (l *Loop) send(m tea.Msg) {
	switch v := m.(type) {
	case LogMsg:
		var frame, revision uint64
		var pageURL string
		if l.page != nil {
			pageURL = l.page.Base
			revision = l.page.debugRevision
			if l.cfg.frameParent != 0 {
				frame = l.page.frameID
			}
		}
		l.cfg.Trace.Record("console", map[string]any{"Level": v.Level, "Line": v.Line, "url": pageURL, "frame": frame, "revision": revision})
	case FrameMsg:
		if v.Err != nil {
			l.cfg.Trace.Record("render_error", v.Err.Error())
		}
		if len(v.Warnings) > 0 {
			l.cfg.Trace.Record("warnings", v.Warnings)
		}
	}
	if _, isLog := m.(LogMsg); isLog {
		select {
		case l.outbox <- m:
		default:
			l.dropped.Add(1)
		}
		return
	}
	select {
	case l.outbox <- m:
	case <-l.ctx.Done():
	}
}

func stoppedTimer() *time.Timer {
	t := time.NewTimer(time.Hour)
	t.Stop()
	return t
}

// armTimer points the single OS timer at the earliest JS deadline.
func (l *Loop) armTimer() {
	l.timerT.Stop()
	sc := l.sched()
	if sc == nil || len(sc.timers) == 0 {
		return
	}
	deadline := sc.timers[0].when
	if l.page.pointerUntil.After(deadline) {
		deadline = l.page.pointerUntil
	}
	l.timerT.Reset(max(0, time.Until(deadline)))
}

// post queues work for the VM goroutine and blocks if the inbox is full. Use
// it only from worker goroutines (fetch results, render completions), never
// from the Bubble Tea goroutine.
func (l *Loop) post(fn func()) {
	select {
	case l.inbox <- fn:
	case <-l.ctx.Done():
	}
}

// tryPost drops work when the page cannot keep up. Terminal input uses it so
// a slow script degrades the page, never the terminal.
func (l *Loop) tryPost(fn func()) bool {
	select {
	case l.inbox <- fn:
		return true
	default:
		l.dropped.Add(1)
		return false
	}
}

// ---- page lifecycle ----

// LoadPage parses HTML on the VM goroutine, builds a fresh sandbox, runs the
// page's scripts in document order, fires DOMContentLoaded once every script
// has run, and schedules the first frame. Safe to call from the UI goroutine:
// it hands off without blocking.
func (l *Loop) LoadPage(html string, base string, fetcher *netpolicy.Fetcher) uint64 {
	l.currentFrame.Store(0)
	gen := l.navGen.Add(1) // taken synchronously on the caller: call order == generation order
	if fetcher == nil {
		fetcher = netpolicy.New(netpolicy.Policy{}) // the zero policy denies everything; never a nil dereference on a worker
	}
	task := func() {
		if gen != l.navGen.Load() {
			return // a newer LoadPage exists; whichever order the handoffs ran in, it wins
		}
		if l.page != nil {
			l.page.paintCancel()
			l.dropPage(l.page)
		}
		l.cfg.Trace.Record("document", map[string]any{"url": base, "navigation": gen, "html": html})
		tree, err := dom.Parse(strings.NewReader(html), l.cfg.DOMLimits)
		if err != nil {
			l.page = nil
			l.send(LogMsg{"error", "parse: " + err.Error()})
			return
		}
		tree.SetImageViewport(l.cfg.Width, l.Scale())
		cfg := l.cfg.Script
		cfg.Location = base
		cfg.SessionStorage = l.storage.Open(base)
		cfg.LocalStorage = l.cfg.LocalStorage.Open(base)
		cfg.CookieRead, cfg.CookieWrite = nil, nil
		if l.cfg.Profile.Cookies == profile.CookiesSession {
			cfg.CookieRead = func() string { return fetcher.DocumentCookie(base) }
			cfg.CookieWrite = func(v string) { fetcher.SetDocumentCookie(base, v) }
		}
		cfg.AllowDynamicCode = l.cfg.Profile.AllowsDynamicCode()
		if ms := l.cfg.Profile.ClockMillis; ms > 0 {
			cfg.ClockResolution = time.Duration(ms) * time.Millisecond
		}
		page := &Page{debugNavigation: gen, debugRevision: devtools.NextRevision(), Tree: tree, Fetcher: fetcher, Base: base, firstFrame: true, budgetWarned: map[string]bool{}, refused: map[string]bool{}, firing: map[dom.NodeID]bool{}, resetting: map[dom.NodeID]bool{}}
		page.ctx, page.cancel = context.WithCancel(l.ctx)
		page.paintCtx, page.paintCancel = context.WithCancel(l.ctx)
		cfg.DynamicScripts = l.cfg.Profile.ScriptsOn()
		cfg.LoadScript = func(req jsvm.ScriptRequest) { l.loadDynamicScript(page, gen, req) }
		cfg.ImportModule = func(req jsvm.DynamicImportRequest) { l.loadDynamicImport(page, gen, req) }
		cfg.Navigate = nil
		if l.cfg.Profile.ScriptsOn() && l.cfg.Profile.NavigationOpen() && l.cfg.Profile.ScriptNavigation != "" && l.cfg.Profile.ScriptNavigation != profile.ScriptNavOff {
			cfg.Navigate = func(href, mode string) error {
				if page.locationRequests >= l.cfg.Profile.ScriptNavBudget() {
					return errors.New("script navigation request budget exceeded")
				}
				page.pendingLocation = &ScriptNavigateMsg{Href: href, Mode: mode, Source: page.Base, Navigation: gen}
				return nil
			}
		}
		l.setupFrameRealm(page, &cfg)
		l.setupVideo(page, &cfg)
		l.installFrameScroll(page, &cfg)
		cfg.ClientRect = func(id dom.NodeID) (image.Rectangle, bool) {
			n := tree.Node(id)
			if n == nil || !tree.Attached(n) || l.cfg.Chunked {
				return image.Rectangle{}, true
			}
			// Geometry reads use the last completed layout, including during a repaint.
			rect, ok := page.clientRects[id]
			if !ok && page.result != nil {
				if name, named := n.Attr("id"); named && name != "" && tree.ByID(name) == n {
					rect, ok = page.result.AnchorBounds(name)
				}
			}
			if ok {
				origin := l.viewport().Origin
				if page.windowScroll != nil {
					origin = *page.windowScroll
				}
				if l.cfg.FrameHeight > 0 {
					origin = page.frameScroll
				}
				return rect.Sub(origin), true
			}
			return image.Rectangle{}, false
		}
		cfg.RootStyleProperty = func(tag, property string) string {
			if page.result != nil && !l.cfg.Chunked && !tree.Dirty() && !l.renderInFlight {
				return page.result.RootStyleProperty(tag, property)
			}
			return ""
		}
		cfg.Media = l.mediaState
		page.Sandbox = jsvm.New(cfg, tree, (*host)(l))
		page.Sandbox.SetFormHooks(l.formHooks(page))
		l.page = page
		l.startSubresources(page)
		l.reconcileFrames()
		page.sentTitle = tree.Title()
		l.send(TitleMsg{page.sentTitle})
		l.runScripts(page, 0)
		l.scheduleFrame()
	}
	// Never block the UI goroutine: the inbox normally has room; if it is
	// full, hand off in a goroutine. Ordering is irrelevant because of gen.
	if !l.tryPost(task) {
		go l.post(task)
	}
	return gen
}

// dropPage discards a page's runtime: scripting is closed so the Goja heap
// is unreachable, in-flight requests are cancelled, timers and frames are
// gone. For a page that tripped the heap or strike budget the tree and the
// last frame stay (links keep working, nothing else does); a replaced page
// is simply forgotten. The GC runs once so the budget is actually reclaimed
// before the next page starts, which is the mitigation §9 promises.
func (l *Loop) dropPage(page *Page) {
	if page.killed {
		return
	}
	page.killed = true
	l.closeFrames(page)
	for _, request := range page.scriptPermissions {
		request.timer.Stop()
	}
	page.scriptPermissions = nil
	page.moduleLoads = nil
	page.deferredModules = nil
	page.dynamicOrdered = nil
	if page.subres != nil {
		page.subres.Close()
	}
	page.Sandbox.Close()
	if page.cancel != nil {
		page.cancel()
	}
	page.scheduled = scheduled{}
	runtime.GC()
}

// runScripts executes tree.Scripts[i:] in order. An external script suspends
// the sequence until its body arrives, preserving document order; the
// sequence resumes on the VM goroutine.
func (l *Loop) runScripts(page *Page, i int) {
	if !l.cfg.Profile.ScriptsOn() {
		l.cfg.Trace.Record("scripts_skipped", "scripts gate off")
		page.loaded = true
		return // the scripts gate: not even DOMContentLoaded
	}
	generation := l.navGen.Load()
	for ; i < len(page.Tree.Scripts); i++ {
		if page.killed || page.Sandbox.Disabled() {
			return
		}
		sc := page.Tree.Scripts[i]
		l.cfg.Trace.Record("script", map[string]any{"page": page.Base, "index": i, "kind": sc.Kind, "src": sc.Src, "inline_bytes": len(sc.Inline), "external_allowed": l.cfg.Profile.Scripts == profile.ScriptsExternal})
		switch sc.Kind {
		case dom.ScriptImportMap:
			if sc.HasSrc {
				l.send(LogMsg{"warn", "external importmap scripts are not supported"})
				l.fireScriptEvent(page, sc.ID, "error")
				continue
			}
			if err := page.Sandbox.AddImportMap(sc.Inline, page.Base); err != nil {
				l.report(err)
			}
		case dom.ScriptModule:
			l.startParserModule(page, generation, i, sc)
		default:
			switch {
			case !sc.HasSrc && sc.Inline != "":
				l.evalScript(page, fmt.Sprintf("%s#inline-%d", page.Base, i), sc.Inline, sc.ID)
			case sc.HasSrc && sc.Src != "" && l.cfg.Profile.Scripts == profile.ScriptsExternal:
				next := i + 1
				l.fetchScript(page, generation, sc.Src, sc.Integrity, sc.CrossOrigin, func(resp netpolicy.Response, err error) {
					event := "load"
					if err != nil {
						event = "error"
						l.report(err)
					} else {
						name := sc.Src
						if resp.URL != "" {
							name = resp.URL
						}
						l.evalScript(page, name, resp.Body, sc.ID)
					}
					l.fireScriptEvent(page, sc.ID, event) // load even when the script threw
					l.runScripts(page, next)
					l.afterTask()
				})
				return
			case sc.HasSrc: // no address, or the profile runs inline scripts only
				l.fireScriptEvent(page, sc.ID, "error")
			}
		}
	}
	if !page.classicDone && !page.killed && !page.Sandbox.Disabled() {
		page.classicDone = true
		l.report(page.Sandbox.SetDocumentReady("interactive"))
		l.drainDeferredModules(page, generation)
	}
}

// fireScriptEvent fires load or error at an external script of the page's HTML.
func (l *Loop) fireScriptEvent(page *Page, id dom.NodeID, event string) {
	if !page.killed {
		l.report(page.Sandbox.FinishParserScript(id, event))
	}
}

// Done is closed once Run has returned; the host waits on it at exit so the
// last localStorage snapshot reaches the sink before the process ends.
func (l *Loop) Done() <-chan struct{} { return l.done }

// localChanged schedules one coalesced snapshot write after a burst of
// localStorage changes. It runs on the loop goroutine.
func (l *Loop) localChanged() {
	l.localDirty = true
	if l.localPending {
		return
	}
	l.localPending = true
	time.AfterFunc(localFlushDelay, func() {
		if !l.tryPost(l.flushLocal) {
			return // the loop is stopping; Run's deferred flush writes the snapshot
		}
	})
}

// flushLocal hands the store snapshot to the host sink when it changed. A
// failing sink is reported once; the store keeps working in memory.
func (l *Loop) flushLocal() {
	l.localPending = false
	if !l.localDirty || l.cfg.LocalStorage == nil || l.cfg.LocalStorageSink == nil {
		return
	}
	l.localDirty = false
	if err := l.cfg.LocalStorageSink(l.cfg.LocalStorage.Snapshot()); err != nil && !l.localFailed {
		l.localFailed = true
		l.send(LogMsg{"warn", "local storage not saved: " + err.Error()})
	}
}

func (l *Loop) report(err error) {
	if err == nil {
		return
	}
	level := "error"
	if errors.Is(err, jsvm.ErrUnsupportedAPI) || errors.Is(err, jsvm.ErrUnsupportedSyntax) {
		level = "warn" // the page is fine; this browser lacks the API
	}
	l.send(LogMsg{level, err.Error()})
}

// ---- input routing from the Bubble Tea goroutine ----

// Input forwards a key press as a keydown to the focused element (falling
// back to document) and lets it bubble. It is dropped before reaching the VM
// when the page registered no keydown listener, so an idle page costs
// nothing.
func (l *Loop) Input(key tea.KeyPressMsg) { l.InputAt(0, key) }

// InputAt rejects keys queued against a superseded DOM/frame.
func (l *Loop) InputAt(gen uint64, key tea.KeyPressMsg) {
	l.tryPost(func() {
		if l.page == nil || gen != 0 && (!l.FrameCurrent(gen) || l.page.Tree.Dirty()) {
			return
		}
		if l.page.frameFocus != 0 {
			if child, shown := l.keysTo(l.page); child != nil {
				child.InputAt(shown, key)
			}
			return
		}
		if !l.page.Sandbox.HasListeners("keydown") {
			return
		}
		_, err := l.page.Sandbox.Dispatch(jsvm.Event{Type: "keydown", Key: domKeyName(key)})
		l.report(err)
	})
}

// domKeyName maps Bubble Tea keystroke names to DOM KeyboardEvent.key values
// for the common keys; printable text passes through unchanged.
func domKeyName(k tea.KeyPressMsg) string {
	if k.Text != "" && k.Mod == 0 {
		return k.Text
	}
	name := k.Keystroke()
	if dom, ok := domKeys[name]; ok {
		return dom
	}
	return name // e.g. "ctrl+s": not a DOM name, but stable and documented
}

var domKeys = map[string]string{
	"enter": "Enter", "esc": "Escape", "escape": "Escape", "tab": "Tab", "space": " ", "backspace": "Backspace", "delete": "Delete",
	"up": "ArrowUp", "down": "ArrowDown", "left": "ArrowLeft", "right": "ArrowRight",
	"home": "Home", "end": "End", "pgup": "PageUp", "pgdown": "PageDown", "insert": "Insert",
}

// LinkActivated runs click listeners on the anchor behind an nthtml LinkMsg.
// If no listener calls preventDefault, a NavigateMsg with the href resolved
// against the page base goes back to the host, which owns navigation.
func (l *Loop) LinkActivated(link document.Link) { l.LinkActivatedAt(0, link) }

// LinkActivatedAt rejects activation against a superseded DOM/frame.
func (l *Loop) LinkActivatedAt(gen uint64, link document.Link) {
	l.tryPost(func() {
		if l.page == nil || gen != 0 && (!l.FrameCurrent(gen) || l.page.frameGen != gen || l.page.Tree.Dirty()) {
			return
		}
		target := l.anchorFor(link)
		href := document.ResolveURL(l.page.Base, link.Href)
		if target != nil {
			href = anchorHref(l.page, target)
		}
		if href == "" {
			l.send(LogMsg{"warn", "link not openable: " + link.Href})
			return
		}
		var prevented bool
		if target != nil {
			var err error
			prevented, err = l.page.Sandbox.Dispatch(jsvm.Event{Type: "click", Target: target.ID(), Href: href, Press: l.page.Sandbox.NewPress()})
			if !errors.Is(err, jsvm.ErrDisabled) {
				l.report(err) // a dropped runtime cannot prevent; the link just opens
			}
		}
		if target != nil {
			href = anchorHref(l.page, target)
		} // listeners may edit href
		if !prevented && href != "" {
			l.send(NavigateMsg{Href: href})
		}
	})
}

// ClickAt dispatches a click to the element under a document-pixel area (the
// host converts the terminal cell with app.cellToDocument; see app/cell.go). The
// target is the smallest painted box carrying an anchor name; anchors are
// element ids, including the synthetic ones the serializer mints for
// listener-bearing elements. Inline elements paint only a 1px marker, so a
// listener on a <span> is reached through its block ancestor; a link,
// control or label under the point wins (clickTarget). Focus follows the
// click; controls and labels get their activation behavior (forms.go); the
// nearest <a> supplies the default navigation.
func (l *Loop) ClickAt(area image.Rectangle) { l.ClickAtFrame(0, area) }

// ClickAtFrame keeps displayed CSS or chunk-local coordinates paired with their DOM/frame.
// PreparePointer gives a physical gesture a bounded chance to hit a current
// raster on pages whose timers mutate the DOM faster than layout can paint.
func (l *Loop) PreparePointer(navigation uint64) {
	l.tryPost(func() {
		if p := l.page; p != nil && navigation == p.debugNavigation && l.NavigationCurrent(navigation) {
			now := time.Now()
			if (p.Tree.Dirty() || l.renderInFlight || now.Sub(l.lastFrame) < 150*time.Millisecond) && now.After(p.pointerUntil.Add(100*time.Millisecond)) {
				p.pointerUntil = now.Add(350 * time.Millisecond)
			}
		}
	})
}

// HoverAtFrame updates CSS pointer state using the currently presented frame.
func (l *Loop) HoverAtFrame(gen uint64, area image.Rectangle) {
	l.tryPost(func() {
		p := l.page
		if p == nil || !l.FrameCurrent(gen) || p.frameGen != gen || p.Tree.Dirty() || l.cfg.Chunked || !p.result.HasHoverStyles() {
			return
		}
		id := ""
		if !area.Empty() && p.result != nil {
			id, _ = p.result.SourceAt(area.Min.Add(area.Size().Div(2)))
		}
		if id == p.hoverSource {
			return
		}
		p.hoverSource = id
		l.scheduleFrame()
	})
}

// ClickMissedMsg says that nothing came of a click on the picture Gen, because
// the page or an iframe had changed meanwhile. A newer picture is on its way.
type ClickMissedMsg struct{ Gen uint64 }

func (l *Loop) ClickAtFrame(gen uint64, area image.Rectangle) {
	l.clickAtFrame(gen, gen, area, 0)
}

// ClickButtonAtFrame rechecks the node that received the mouse press after
// the terminal presents a replacement raster.
func (l *Loop) ClickButtonAtFrame(gen uint64, area image.Rectangle, button dom.NodeID) {
	if button != 0 {
		l.clickAtFrame(gen, gen, area, button)
	}
}

// clickAtFrame clicks on the picture gen of this document, which is part of the
// host's picture top.
func (l *Loop) clickAtFrame(gen, top uint64, area image.Rectangle, button dom.NodeID) {
	l.tryPost(func() {
		if l.page == nil || gen != 0 && (!l.FrameCurrent(gen) || l.page.frameGen != gen || l.page.Tree.Dirty()) {
			l.send(ClickMissedMsg{top})
			return
		}
		if button != 0 {
			target := l.clickTarget(l.page, area)
			if target == nil || target.ID() != button || controlKind(target) != "button" || dom.Disabled(target) {
				return
			}
		}
		if button == 0 && l.clickFrame(top, area) {
			return
		}
		entered := l.inFrame(l.page)
		l.leaveFrame(l.page)
		var best *document.Box
		for i := range l.page.boxes {
			b := &l.page.boxes[i]
			if b.Anchor == "" || !b.Bounds.Overlaps(area) {
				continue
			}
			if best == nil || b.Bounds.Dx()*b.Bounds.Dy() < best.Bounds.Dx()*best.Bounds.Dy() {
				best = b
			}
		}
		target := l.clickTarget(l.page, area)
		if target == nil && best != nil {
			target = l.page.Tree.ByID(best.Anchor)
		}
		if target == nil {
			if entered {
				l.sendFocus(l.page, true, false)
			}
			return
		}
		press := l.page.Sandbox.NewPress()
		if l.clickControl(l.page, target, press) {
			return
		}
		if dom.Focusable(target) {
			l.userFocus(l.page, target)
		} else {
			l.userFocus(l.page, nil)
		}
		href := ""
		var anchor *dom.Node
		for n := target; n != nil; n = n.Parent() {
			if n.Tag() == "a" {
				anchor = n
				href = anchorHref(l.page, n)
				break
			}
		}
		prevented, err := l.page.Sandbox.Dispatch(jsvm.Event{Type: "click", Target: target.ID(), Href: href, Press: press})
		if !errors.Is(err, jsvm.ErrDisabled) {
			l.report(err)
		}
		if anchor != nil {
			href = anchorHref(l.page, anchor)
		}
		if !prevented && href != "" {
			l.send(NavigateMsg{Href: href})
		}
	})
}

// anchorFor maps an nthtml Link back to the DOM anchor. nthtml identifies
// links by a stable ID in document order over *visible, safe* anchors; the
// tree cannot compute visibility, so match on href+text and take the first
// candidate. (A Link.Anchor field in nthtml would make this exact; §11.)
func (l *Loop) anchorFor(link document.Link) *dom.Node {
	// nthtml reports Href as document.SafeURL(attr) and Text as the cleaned,
	// whitespace-collapsed label (alt text included), or the href itself when
	// the label is empty (<a href><img></a>). Compare in its terms, href
	// first; text only disambiguates duplicates. A Link.Anchor field in
	// nthtml would make this exact (design §11).
	if link.Anchor != "" {
		if a := l.page.Tree.ByID(link.Anchor); a != nil && l.page.Tree.Attached(a) && a.Tag() == "a" {
			if raw, ok := a.Attr("href"); ok && document.SafeURL(raw) == link.Href {
				return a
			}
		}
	}
	anchors, _ := l.page.Tree.Query(l.page.Tree.Root(), "a", true)
	var byHref []*dom.Node
	for _, a := range anchors {
		if l.page.chunkInfo.Count > 0 {
			// Equal href/labels elsewhere in the DOM must never steal a click
			// from the displayed chunk. Unmapped anchors cannot receive it.
			if !l.page.chunkContains(dom.AnchorID(l.page.Tree, a)) {
				continue
			}
		}
		if raw, ok := a.Attr("href"); ok && document.SafeURL(raw) == link.Href {
			byHref = append(byHref, a)
		}
	}
	switch len(byHref) {
	case 0:
		return nil
	case 1:
		return byHref[0]
	}
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	want := norm(link.Text)
	for _, a := range byHref {
		if txt := norm(dom.TextContent(a)); txt == want || (txt == "" && link.Text == link.Href) {
			return a
		}
	}
	return byHref[0]
}

// Resize coalesces the latest width outside the input inbox and forces reflow.
func (l *Loop) Resize(widthPx int) {
	if widthPx <= 0 {
		return
	}
	l.resizeWidth.Store(int64(widthPx))
	select {
	case l.resizeWake <- struct{}{}:
	default:
	}
}

// mediaState is what window.matchMedia sees: the layout width, the viewport
// height in CSS pixels when the host has reported cell geometry, and the
// preferred color scheme. All of it is already visible to the page through
// its own layout; nothing here is host authority.
func (l *Loop) mediaState() jsvm.MediaState {
	scale := l.Scale()
	st := jsvm.MediaState{Width: l.cfg.Width, Height: 600, ColorScheme: l.cfg.ColorScheme, Scale: scale, ReducedMotion: l.cfg.ReducedMotion, Hover: l.cfg.Hover, Scripting: "none"}
	if l.cfg.Profile.ScriptsOn() {
		st.Scripting = "enabled"
	}
	if l.cfg.FrameHeight > 0 {
		st.Height = l.cfg.FrameHeight
	} else if v := l.viewport(); v.Rows > 0 && v.CellHeight > 0 {
		st.Height = max(1, int(math.Round(float64(v.Rows*v.CellHeight)/scale)))
	}
	return st
}

// SetScale records the device pixel ratio the host lays pages out for: the
// terminal's pixels per CSS pixel. It changes what window.devicePixelRatio and
// resolution media queries report and how the viewport height is expressed in
// CSS pixels; the width itself arrives through Resize, which the host calls
// alongside. Values outside [1, 8] are ignored.
func (l *Loop) SetScale(scale float64) {
	if scale < 1 || scale > 8 || math.IsNaN(scale) {
		return
	}
	if l.pageScale.Swap(math.Float64bits(scale)) != math.Float64bits(scale) {
		select {
		case l.resizeWake <- struct{}{}:
		default:
		}
	}
}

// Scale reports the device pixel ratio the host last set, 1 by default.
func (l *Loop) Scale() float64 {
	if bits := l.pageScale.Load(); bits != 0 {
		return math.Float64frombits(bits)
	}
	return 1
}

// SetColorScheme switches the page's preferred color scheme ("light" or
// "dark") and re-flows, like Resize; any other value is ignored. The host
// calls it when the terminal reports its background.
func (l *Loop) SetColorScheme(scheme string) {
	var v int32
	switch scheme {
	case "light":
		v = 1
	case "dark":
		v = 2
	default:
		return
	}
	l.resizeScheme.Store(v)
	select {
	case l.resizeWake <- struct{}{}:
	default:
	}
}

func schemeName(v int32) string {
	switch v {
	case 1:
		return "light"
	case 2:
		return "dark"
	}
	return ""
}

// ColorScheme reports the scheme the next layout uses.
func (l *Loop) ColorScheme() string {
	if s := schemeName(l.resizeScheme.Load()); s != "" {
		return s
	}
	if l.cfg.ColorScheme == "" {
		return "light"
	}
	return l.cfg.ColorScheme
}

// Dropped reports how many inputs/log lines were shed under back-pressure.
func (l *Loop) Dropped() int64 { return l.dropped.Load() }

// ---- frame scheduler ----

func (l *Loop) afterTask() {
	l.armTimer()
	if l.page == nil {
		return
	}
	if l.page.Sandbox.Disabled() && !l.page.killed {
		l.dropPage(l.page) // heap or strike budget: free the runtime, keep the last frame
	}
	// Script-requested submissions and resets, bounded: a listener chain
	// that keeps queueing more is cut off instead of holding the loop.
	for passes := 0; len(l.page.formTasks) > 0 && !l.page.killed; passes++ {
		if passes == maxFormPasses {
			l.page.formTasks = nil
			l.send(LogMsg{"warn", "form submissions from script dropped: too many in one turn"})
			break
		}
		tasks := l.page.formTasks
		l.page.formTasks = nil
		for _, fn := range tasks {
			fn()
		}
	}
	if !l.page.killed && l.cfg.Profile.ScriptsOn() {
		l.report(l.page.Sandbox.FlushMutations())
	}
	l.reconcileFrames()
	if p := l.page; p.windowScroll != nil {
		l.send(WindowScrollMsg{Navigation: p.debugNavigation, Position: *p.windowScroll})
		p.windowScroll = nil
	}
	if l.page.scrollEvent && !l.page.killed {
		l.page.scrollEvent = false
		if l.cfg.Profile.ScriptsOn() {
			_, err := l.page.Sandbox.Dispatch(jsvm.Event{Type: "scroll", NonCancelable: true})
			l.report(err)
		}
	}
	l.updateImages()
	l.completeDocument()
	if l.page.Sandbox.Disabled() && !l.page.killed {
		l.dropPage(l.page)
	}
	l.armTimer() // image handlers may have scheduled timers
	if p := l.page; p.pendingLocation != nil {
		v := *p.pendingLocation
		p.pendingLocation = nil
		if !p.killed {
			p.locationRequests++
			l.send(v)
		}
	}
	l.reconcileFocus(l.page)
	if l.page.Tree.Dirty() {
		l.currentFrame.Store(0)
	}
	if l.page.Tree.Dirty() || l.pendingFrame {
		l.scheduleFrame()
	}
}

func (l *Loop) scheduleFrame() {
	if l.page == nil {
		return
	}
	if l.renderInFlight {
		l.pendingFrame = true // coalesce: one render at a time, latest tree wins
		return
	}
	if wait := l.frameWait(); wait > 0 {
		l.frameTimer.Reset(wait)
		return
	}
	l.startRender()
}

func (l *Loop) startRender() {
	if l.page == nil || l.renderInFlight {
		return
	}
	if wait := l.frameWait(); wait > 0 {
		l.frameTimer.Reset(wait)
		return
	}
	l.lastFrame = time.Now()
	if !l.page.killed && l.cfg.Profile.ScriptsOn() {
		l.report(l.page.Sandbox.FlushMutations())
	}
	l.runFrameCallbacks()
	if l.page.Sandbox.Disabled() && !l.page.killed {
		l.dropPage(l.page)
	}
	page := l.page
	opts := document.Options{State: l.renderState(), HoverSource: page.hoverSource, DisableDiagrams: page.diagramsDisabled, ViewportHeight: l.cfg.FrameHeight, NoImage: !l.cfg.Chunked, Width: l.cfg.Width, ColorScheme: l.cfg.ColorScheme, Limits: l.cfg.RenderLimit, Fonts: l.cfg.Fonts, FallbackFaces: fallbackFaces}
	var loaderWarnings []string
	if page.diagramsDisabled {
		loaderWarnings = append(loaderWarnings, diagramFallbackWarning)
	}
	var injected []string // hrefs whose sheet is in this snapshot
	if page.subres != nil {
		// Discover before the gate so a <link> a script added is in the
		// blocking set while the first frame is still unrendered.
		page.subres.Discover(page.Tree.LinkedStyles(), page.Tree.ImageSources(), page.backgrounds)
		if page.firstFrame && page.subres.StylesPending() && !page.styleDeadline {
			l.pendingFrame = true // the last settlement or the deadline re-schedules
			return
		}
		loaderWarnings, injected = l.injectStyles(page)
		opts.Images = page.subres.Images()                     // fresh copies: nothing the
		opts.BackgroundImages = page.subres.BackgroundImages() // worker reads is written again
	}
	frameHTML, frameImages := l.frameImages(page, &opts)
	requestedScroll := page.frameScroll
	rebuildChunks := page.Tree.Dirty()
	if rebuildChunks {
		l.currentFrame.Store(0)
	}
	chunkState, chunkReq := page.chunkState, page.chunkReq
	useChunks := l.cfg.Chunked
	html, openPopovers := page.Tree.SerializePresentation(frameHTML)
	opts.State.OpenPopovers = openPopovers
	opts.Replaced = videoContents(page, opts.Images)
	page.Tree.ClearDirty()
	l.pendingFrame = len(page.animation) > 0
	l.renderInFlight = true
	l.lastFrame = time.Now()
	gen := l.gen.Add(1)
	navigation := l.navGen.Load()
	l.cfg.Trace.Record("snapshot", map[string]any{"realm_frame": page.frameID, "top_level": l.cfg.frameParent == 0, "url": page.Base, "navigation": navigation, "frame": gen, "html": html, "videos": videoSizes(opts.Replaced), "scripts": len(page.Tree.Scripts), "loaded": page.loaded, "disabled": page.killed, "timers": len(page.timers), "animation_frames": len(page.animation), "dropped": l.dropped.Load()})
	viewport := l.viewport()
	if page.firstFrame {
		viewport.Origin = image.Point{}
		viewport.ZoomSteps = 0
	}
	linkNodes := make(map[string]dom.NodeID)
	buttonNodes := make(map[string]dom.NodeID)
	videoNodes := make(map[string]*dom.Node)
	videoIDs := make(map[string]dom.NodeID)
	anchorName := page.Tree.Anchors()
	dom.Walk(page.Tree.Root(), func(n *dom.Node) {
		if n.Tag() == "a" {
			linkNodes[anchorName(n)] = n.ID()
		} else if controlKind(n) == "button" && !dom.Disabled(n) {
			buttonNodes[anchorName(n)] = n.ID()
		} else if n.Tag() == "iframe" || n.Tag() == "video" {
			name := anchorName(n)
			if videoIDs[name] == 0 {
				videoIDs[name] = n.ID()
			}
			if videoNodes[name] == nil && (n.Tag() == "iframe" || dom.Focusable(n)) {
				videoNodes[name] = n
			}
		}
	})
	f := &frameJob{withoutPosters: videoContents(page, nil), buttonNodes: buttonNodes, linkNodes: linkNodes, videoNodes: videoNodes, videoIDs: videoIDs, measurements: page.Tree.MeasurementIDs(), page: page, opts: opts, loaderWarnings: loaderWarnings, injected: injected, frameImages: frameImages, frameHeight: l.cfg.FrameHeight, requestedScroll: requestedScroll, rebuildChunks: rebuildChunks, chunkState: chunkState, chunkReq: chunkReq, useChunks: useChunks, html: html, gen: gen, navigation: navigation, viewport: viewport}
	l.renderJobs <- func(worker *paintWorker) {
		l.renderFrame(f, worker)
		if f.res != nil && len(f.measurements) > 0 {
			f.clientRects = make(map[dom.NodeID]image.Rectangle)
			for _, box := range f.res.Boxes {
				if id, ok := f.measurements[box.Anchor]; ok && box.Tag != "anchor" {
					f.clientRects[id] = f.clientRects[id].Union(box.Bounds)
				}
			}
		}
		l.post(func() { l.commitFrame(f) })
	}
}

// frameJob carries one frame through its three steps: startRender snapshots
// the page on the VM goroutine, renderFrame lays it out and paints on the
// render worker, and commitFrame applies the result back on the VM
// goroutine. Between the first and the last step only the worker touches it.
type frameJob struct {
	buttonNodes  map[string]dom.NodeID
	linkNodes    map[string]dom.NodeID
	videoNodes   map[string]*dom.Node // that can play, and iframes, which may hold some
	videoIDs     map[string]dom.NodeID
	measurements map[string]dom.NodeID
	clientRects  map[dom.NodeID]image.Rectangle
	// The snapshot: immutable copies of what the page looked like.
	page            *Page
	opts            document.Options
	withoutPosters  map[string]document.ReplacedContent // for opts.Replaced, should the images be too much
	loaderWarnings  []string
	injected        []string // hrefs whose sheet is in this snapshot
	frameImages     map[dom.NodeID]framePresentation
	frameHeight     int // of an iframe's window: the loop's own may change meanwhile
	requestedScroll image.Point
	rebuildChunks   bool
	chunkState      *chunkRender
	chunkReq        chunkRequest
	useChunks       bool
	html            string
	gen, navigation uint64
	viewport        nthtml.PaintViewport

	// The worker's result.
	res            *document.Result
	painted        *nthtml.PaintedResult
	backgrounds    []string
	chunkInfo      ChunkInfo
	err            error
	embeddedImage  image.Image
	embeddedOrigin image.Point
}

// renderFrame runs on the render worker: parse, lay out, and paint the first
// band, all inside nthtml's budgets and the page's paint deadline.
func (l *Loop) renderFrame(f *frameJob, worker *paintWorker) {
	ctx, cancel := context.WithTimeout(f.page.paintCtx, l.cfg.PaintDeadline)
	defer cancel()
	// Parse and Render enforce nthtml's own byte/node/pixel budgets; a
	// hostile tree fails here with document.ErrLimit instead of
	// exhausting memory. One parse per frame also yields the CSS
	// background sources (decision 21).
	if f.useChunks {
		f.chunkInfo.Count = 1
	}
	var doc *document.Document
	if f.useChunks && f.chunkState != nil && !f.rebuildChunks {
		doc = f.chunkState.doc
	} else {
		doc, f.err = document.Parse(ctx, strings.NewReader(f.html), f.opts.Limits)
	}
	if f.err == nil && doc != nil {
		for _, src := range doc.ImageSourceList() {
			if src.Kind == "background" && !strings.HasPrefix(strings.ToLower(src.Src), "data:") {
				f.backgrounds = append(f.backgrounds, src.Src)
			}
		}
		renderDocument := func() {
			if f.useChunks {
				if f.chunkState == nil || f.rebuildChunks || f.chunkState.width != f.opts.Width || f.chunkState.diagramsDisabled != f.opts.DisableDiagrams || f.chunkState.media != f.opts.State.Media {
					old := f.chunkState
					f.chunkState, f.err = newChunkRender(ctx, doc, f.opts)
					if f.err == nil && old != nil && f.chunkReq.index == old.index && f.chunkReq.anchor == "" && old.place != "" {
						if start, end, ok := f.chunkState.source.ChunkRange(old.place); ok && (f.chunkReq.index < start || f.chunkReq.index >= end) {
							f.chunkReq.index = start
						}
					}
				}
				if f.err == nil {
					f.res, f.chunkInfo, f.err = f.chunkState.render(ctx, f.chunkReq, f.opts)
				}
			} else {
				f.res, f.err = doc.Render(ctx, f.opts)
			}
		}
		renderDocument()
		if !f.opts.DisableDiagrams && diagramBudgetExceeded(f.err) && ctx.Err() == nil {
			// Keep the same document, CSS, images, deadline and budgets.
			// nthtml's supported label/source fallback avoids rasterizing
			// diagrams; it does not grant a larger resource allowance.
			f.opts.DisableDiagrams = true
			renderDocument()
			f.loaderWarnings = append(f.loaderWarnings, diagramFallbackWarning)
		}
		if !f.useChunks && errors.Is(f.err, document.ErrLimit) && (f.opts.Images != nil || f.opts.BackgroundImages != nil) {
			// Images are the only thing the host added beside videos: drop them and
			// retry once so an image-heavy page degrades to placeholders
			// instead of a blank viewer (decision 16).
			f.opts.Images, f.opts.BackgroundImages, f.opts.Replaced = nil, nil, f.withoutPosters
			f.frameImages = nil
			f.res, f.err = doc.Render(ctx, f.opts)
			f.loaderWarnings = append(f.loaderWarnings, "page too large with images; rendered without them")
		}
	}
	f.embeddedOrigin = f.requestedScroll
	if f.frameHeight > 0 && f.err == nil && f.res != nil {
		f.embeddedOrigin.X = max(0, min(f.embeddedOrigin.X, f.res.Bounds().Dx()-f.opts.Width))
		f.embeddedOrigin.Y = max(0, min(f.embeddedOrigin.Y, f.res.Bounds().Dy()-f.frameHeight))
		f.embeddedImage, f.err = f.res.Paint(ctx, image.Rect(0, 0, f.opts.Width, f.frameHeight).Add(f.embeddedOrigin), 1)
		if f.err == nil && f.embeddedImage.Bounds().Size() != image.Pt(f.opts.Width, f.frameHeight) {
			canvas := image.NewRGBA(image.Rect(0, 0, f.opts.Width, f.frameHeight))
			draw.Draw(canvas, canvas.Bounds(), image.NewUniform(f.res.Background()), image.Point{}, draw.Src)
			draw.Draw(canvas, f.embeddedImage.Bounds(), f.embeddedImage, image.Point{}, draw.Src)
			f.embeddedImage = canvas
		}
	}
	if f.frameHeight == 0 && !f.useChunks && f.err == nil && f.res != nil {
		var painter *document.Painter
		var plan nthtml.PaintPlan
		painter, f.err = f.res.NewPainter(ctx)
		if f.err == nil {
			plan, f.err = nthtml.PlanPaint(f.res, f.viewport)
			if f.err == nil {
				var band *image.RGBA
				band, f.err = painter.Paint(ctx, plan.Area, plan.Scale)
				if f.err == nil {
					f.painted = &nthtml.PaintedResult{Result: f.res, Revision: f.gen, Plan: plan, Image: band}
					worker.close()
					worker.painter, worker.result, worker.revision, worker.ctx = painter, f.res, f.gen, f.page.paintCtx
				}
			}
			if f.err != nil {
				painter.Close()
			}
		}
	}
	if f.useChunks && f.err != nil && doc == nil {
		f.chunkState = nil
	}
}

// commitFrame runs back on the VM goroutine: it applies a finished frame to
// the page it was made for and sends it to the host.
func (l *Loop) commitFrame(f *frameJob) {
	l.renderInFlight = false
	if l.page != f.page || f.navigation != l.navGen.Load() {
		return // frame for a page we navigated away from
	}
	if f.opts.DisableDiagrams {
		f.page.diagramsDisabled = true
	}
	if f.opts.Width != l.cfg.Width || f.frameHeight != l.cfg.FrameHeight {
		l.currentFrame.Store(0)
		l.pendingFrame = true
		return
	}
	if f.useChunks {
		f.page.chunkState = f.chunkState
		// A newer chunk request supersedes this frame. Finish the worker
		// before starting another: the engine is never used concurrently.
		if f.page.chunkReq.seq != f.chunkReq.seq {
			l.pendingFrame = true
			return
		}
		f.page.chunkIndex = nil
		if f.chunkState != nil {
			f.page.chunkIndex = f.chunkState.source.ChunkSource
		}
		if f.chunkInfo.Count > 0 {
			f.page.chunkInfo = f.chunkInfo
			f.page.chunkReq.index = f.chunkInfo.Index
		}
		f.page.chunkReq.anchor, f.page.chunkReq.bottom = "", false
	}
	if !f.useChunks && errors.Is(f.err, document.ErrLimit) && len(f.injected) > 0 {
		// nthtml refused a page that only differs from the one it
		// would accept by the injected sheets: drop them for good and
		// render without, rather than show a failed frame forever.
		f.page.Tree.ClearStyles()
		for _, href := range f.injected {
			f.page.refused[href] = true
		}
		l.send(LogMsg{"error", fmt.Sprintf("stylesheets dropped, the renderer refused the page with them: %v (%s)", f.injected, f.err)})
		f.page.Tree.MarkDirty()
		return
	}
	if f.useChunks && f.err != nil {
		f.page.boxes, f.page.result = nil, nil
	}
	if f.res != nil && f.err == nil {
		f.page.boxes, f.page.result = f.res.Boxes, f.res
		f.page.clientRects = f.clientRects
		f.page.displayedFrames = f.frameImages
		if l.cfg.FrameHeight > 0 && f.page.frameScroll == f.requestedScroll {
			if f.page.frameScroll != f.embeddedOrigin {
				f.page.scrollEvent = true
			}
			f.page.frameScroll = f.embeddedOrigin
		}
		l.sizeFrames(f.page)
		l.autofocus(f.page)
	}
	if f.page.subres != nil {
		f.page.backgrounds = f.backgrounds
		f.page.subres.Discover(nil, nil, f.backgrounds)
		if f.page.firstFrame {
			f.page.firstFrame = false
			f.page.subres.FirstFrameRendered()
		}
		f.loaderWarnings = append(f.loaderWarnings, f.page.subres.Warnings()...)
	}
	if f.err == nil || f.useChunks {
		f.page.frameGen = f.gen
		if !f.page.Tree.Dirty() {
			l.currentFrame.Store(f.gen)
			l.frameNavigation.Store(f.navigation)
		}
		f.page.firstFrame = false
	}
	if title := f.page.Tree.Title(); title != f.page.sentTitle {
		f.page.sentTitle = title
		l.send(TitleMsg{title})
	}
	if f.embeddedImage != nil && l.cfg.frameDepth > 0 {
		l.unseen, l.unseenGen = time.Now(), f.gen
	}
	l.send(FrameMsg{ButtonNodes: f.buttonNodes, VideoNodes: f.videoIDs, LinkNodes: f.linkNodes, FrameImage: f.embeddedImage, FrameOrigin: f.embeddedOrigin, FrameRegions: l.frameRegions(f.page), Videos: l.videoBoxes(f), Width: f.opts.Width, Painted: f.painted, Navigation: f.navigation, Gen: f.gen, Result: f.res, Err: f.err, Warnings: f.loaderWarnings, Chunk: f.chunkInfo})
	if f.err == nil && !f.page.killed && l.cfg.Profile.ScriptsOn() {
		l.report(f.page.Sandbox.DeliverResizes())
	}
}

// startSubresources opens the page's subresource session and arms the
// first-frame deadline. Completions are posted through a wrapper that drops
// them after navigation and marks the tree dirty so a frame shows them
// (spec §7.5).
func (l *Loop) startSubresources(page *Page) {
	cfg := l.cfg.Subresources
	if !l.cfg.Profile.AllowsSubresources() || l.cfg.SubresourceTransport == nil || cfg.Mode == subres.ModeOff {
		return
	}
	post := func(fn func()) {
		l.post(func() {
			if l.page != page {
				return
			}
			fn()
			page.Tree.MarkDirty()
		})
	}
	page.subres = subres.NewSession(page.ctx, cfg, l.cfg.SubresourceTransport(page.Base), page.Base, post)
	page.subres.Discover(page.Tree.LinkedStyles(), page.Tree.ImageSources(), nil)
	time.AfterFunc(cfg.StyleTimeout, func() {
		l.post(func() {
			if l.page != page {
				return
			}
			page.styleDeadline = true
			if page.firstFrame {
				l.scheduleFrame() // only the frame the gate is holding; a quiet page gets no extra render
			}
		})
	})
}

// injectStyles charges the rule budget in document order at every render
// (decision 6): inline <style> elements present now count first, then each
// loaded external sheet is injected if it fits and removed if it does not.
func (l *Loop) injectStyles(page *Page) (warnings, injected []string) {
	budget := l.cfg.RenderLimit.Rules
	for _, text := range page.Tree.StyleTexts() {
		budget -= subres.CountRules(text)
	}
	for _, href := range page.Tree.LinkedStyles() {
		if page.refused[href] {
			continue
		}
		css, n, ok := page.subres.Style(href)
		if !ok {
			continue
		}
		if n > budget {
			_ = page.Tree.SetStyle(href, "")
			if !page.budgetWarned[href] {
				page.budgetWarned[href] = true
				warnings = append(warnings, fmt.Sprintf("stylesheet %q dropped: over the rule budget", href))
			}
			continue
		}
		if err := page.Tree.SetStyle(href, css); err != nil {
			warnings = append(warnings, fmt.Sprintf("stylesheet %q dropped: %v", href, err))
			continue
		}
		budget -= n
		injected = append(injected, href)
	}
	return warnings, injected
}

type frameCB struct {
	id int
	fn sobek.Callable
}

// runFrameCallbacks snapshots the batch before rendering. Newly registered
// callbacks wait for another frame; cancellation can still remove a callback
// from the active batch. Unstarted callbacks survive budget exhaustion.
func (l *Loop) runFrameCallbacks() {
	page := l.page
	if page == nil || len(page.animation) == 0 || page.killed {
		return
	}
	page.animating = page.animation
	page.animation = nil
	sb := page.Sandbox
	ts := sb.PerformanceNow()
	deadline := time.Now().Add(time.Duration(l.cfg.Profile.FrameBudget()) * time.Millisecond)
	for i := range page.animating {
		cb := page.animating[i]
		if cb.fn == nil {
			continue
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		page.animating[i].fn = nil
		l.report(sb.CallWithinBudget(remaining, cb.fn, sobek.Undefined(), sb.ToValue(ts)))
		if sb.Disabled() {
			break
		}
	}
	pending := make([]frameCB, 0, len(page.animating)+len(page.animation))
	if !sb.Disabled() {
		for _, cb := range page.animating {
			if cb.fn != nil {
				pending = append(pending, cb)
			}
		}
		pending = append(pending, page.animation...)
	}
	page.animating = nil
	page.animation = pending
}

// ---- timers ----

type timer struct {
	internal bool
	id       int
	when     time.Time
	interval time.Duration
	repeat   bool
	fn       sobek.Callable
	args     []sobek.Value
	index    int
}

type timerHeap []*timer

func (h timerHeap) Len() int           { return len(h) }
func (h timerHeap) Less(i, j int) bool { return h[i].when.Before(h[j].when) }
func (h timerHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i]; h[i].index, h[j].index = i, j }
func (h *timerHeap) Push(x any)        { t := x.(*timer); t.index = len(*h); *h = append(*h, t) }
func (h *timerHeap) Pop() any          { old := *h; t := old[len(old)-1]; *h = old[:len(old)-1]; return t }
func (h timerHeap) find(id int) *timer {
	for _, t := range h {
		if t.id == id {
			return t
		}
	}
	return nil
}

// fireTimers runs every due timer, each in its own watchdog slice, so one
// slow callback cannot starve the others or the frame.
func (l *Loop) fireTimers() {
	page := l.page
	if page == nil {
		return
	}
	now := time.Now()
	for len(page.timers) > 0 && !page.timers[0].when.After(now) {
		t := heap.Pop(&page.timers).(*timer)
		if t.repeat {
			t.when = now.Add(t.interval)
			heap.Push(&page.timers, t)
		}
		err := page.Sandbox.Call(t.fn, sobek.Undefined(), t.args...)
		if errors.Is(err, jsvm.ErrDisabled) {
			page.timers = nil
			return
		}
		l.report(err)
	}
}

// ---- jsvm.Host implementation (called on the VM goroutine) ----

type host Loop

func (h *host) SetTimer(delay time.Duration, repeat bool, fn sobek.Callable, args []sobek.Value) (int, bool) {
	l := (*Loop)(h)
	limit := l.cfg.Script.MaxTimers
	if limit <= 0 {
		limit = 256
	}
	sc := l.sched()
	if sc == nil || len(sc.timers) >= limit {
		return 0, false
	}
	l.nextID++
	heap.Push(&sc.timers, &timer{id: l.nextID, when: time.Now().Add(delay), interval: delay, repeat: repeat, fn: fn, args: args})
	return l.nextID, true
}

func (h *host) ClearTimer(id int) {
	if sc := (*Loop)(h).sched(); sc != nil {
		if t := sc.timers.find(id); t != nil && !t.internal {
			heap.Remove(&sc.timers, t.index)
		}
	}
}

// QueueTask uses the bounded timer scheduler without exposing its cancellation
// handle to clearTimeout/clearInterval. Navigation clears both task classes.
func (h *host) QueueTask(fn sobek.Callable) (int, bool) {
	id, ok := h.SetTimer(0, false, fn, nil)
	if ok {
		(*Loop)(h).sched().timers.find(id).internal = true
	}
	return id, ok
}
func (h *host) ClearTask(id int) {
	if sc := (*Loop)(h).sched(); sc != nil {
		if t := sc.timers.find(id); t != nil && t.internal {
			heap.Remove(&sc.timers, t.index)
		}
	}
}

// Later runs fn on the VM goroutine after delay for the current page only: a
// replaced or dropped page's callback is discarded. The sandbox uses it to end
// a heap grace; the usual post-task handling then drops a page it disabled.
func (h *host) Later(delay time.Duration, fn func()) {
	l := (*Loop)(h)
	page := l.page
	if page == nil {
		return
	}
	time.AfterFunc(delay, func() { // its own goroutine: it may wait for room
		l.post(func() {
			if l.page != page || page.killed {
				return
			}
			fn()
			l.afterTask()
		})
	})
}

// RequestFrame schedules a frame even when the tree is clean, so a page that
// only animates through rAF (reading state, drawing later) still gets its
// callback at the frame cadence.
func (h *host) RequestFrame(fn sobek.Callable) int {
	l := (*Loop)(h)
	sc := l.sched()
	if sc == nil {
		return 0
	}
	count := len(sc.animation)
	for _, cb := range sc.animating {
		if cb.fn != nil {
			count++
		}
	}
	if count >= l.cfg.Profile.FrameCallbackLimit() {
		return 0
	}
	l.nextID++
	sc.animation = append(sc.animation, frameCB{id: l.nextID, fn: fn})
	l.pendingFrame = true
	return l.nextID
}

func (h *host) CancelFrame(id int) {
	sc := (*Loop)(h).sched()
	if sc == nil {
		return
	}
	for i, cb := range sc.animating {
		if cb.id == id {
			sc.animating[i].fn = nil
			return
		}
	}
	for i, f := range sc.animation {
		if f.id == id {
			sc.animation = append(sc.animation[:i], sc.animation[i+1:]...)
			return
		}
	}
}

// Fetch runs the request on a worker and posts the completion back to the VM
// goroutine, which is the only place the Promise may be settled.
func (h *host) Fetch(req jsvm.FetchRequest, done func(jsvm.FetchResponse, error)) error {
	l := (*Loop)(h)
	page := l.page
	if page == nil {
		return errors.New("no page")
	}
	go func() {
		var resp netpolicy.Response
		var err error
		if f := l.cfg.Profile.Fetch; f == profile.FetchOrigin || f == profile.FetchAllowlist {
			resp, err = page.Fetcher.Do(page.ctx, netpolicy.Request{OmitCookies: req.OmitCookies, Method: req.Method, URL: req.URL, Headers: req.Headers, Body: req.Body})
		} else {
			err = fmt.Errorf("%w: fetch is off", netpolicy.ErrDenied)
			l.cfg.Trace.Record("network_error", map[string]string{"url": req.URL, "error": err.Error()})
		}
		l.post(func() {
			if l.page != page {
				return // promise belongs to a discarded runtime; let it be collected
			}
			done(jsvm.FetchResponse{Status: resp.Status, StatusText: resp.StatusText, URL: resp.URL, Headers: resp.Headers, Body: resp.Body}, err)
		})
	}()
	return nil
}

func (h *host) Log(level, line string) { (*Loop)(h).send(LogMsg{Level: level, Line: line}) }

func (l *Loop) evalScript(page *Page, name, source string, script dom.NodeID) {
	err := page.Sandbox.EvalScript(name, source, script)
	result := "ok"
	if err != nil {
		result = err.Error()
	}
	l.cfg.Trace.Record("script_result", map[string]string{"url": name, "result": result})
	if errors.Is(err, jsvm.ErrUnsupportedSyntax) {
		l.send(LogMsg{"warn", fmt.Sprintf("script skipped: %s uses %s", name, err)})
		return
	}
	l.report(err)
}

// RunCrypto keeps bounded CPU work off the VM owner. Every frame shares the
// worker limit, and only the originating live page can receive completion.
var cryptoJobs = make(chan struct{}, 32)
var cryptoWorkers = make(chan struct{}, 4)

func (h *host) RunCrypto(work func() func()) bool {
	l := (*Loop)(h)
	page := l.page
	if page == nil {
		return false
	}
	select {
	case cryptoJobs <- struct{}{}:
	default:
		return false
	}
	go func() {
		defer func() { <-cryptoJobs }()
		select {
		case cryptoWorkers <- struct{}{}:
		case <-page.ctx.Done():
			return
		}
		defer func() { <-cryptoWorkers }()
		if page.ctx.Err() != nil {
			return
		}
		done := work()
		l.post(func() {
			if l.page == page && !page.killed {
				done()
				l.afterTask()
			}
		})
	}()
	return true
}
