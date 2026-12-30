// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"context"
	"html"
	"image"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"nimbleterminal.dev/ntbrowser/dom"
	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/profile"
)

func isVideo(m tea.Msg) bool { _, ok := m.(VideoMsg); return ok }

func waitVideo(t *testing.T, sink chanSink) VideoMsg {
	t.Helper()
	return waitFor(t, sink, isVideo).(VideoMsg)
}

// videoLoop runs a page whose frames, down to two levels, may have videos.
func videoLoop(t *testing.T, p profile.Profile, page string) (*Loop, chanSink) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	p.Frames = profile.FramesOrigin
	sink := make(chanSink, 1024)
	l := New(ctx, Config{Profile: p, Width: 400, MinFrame: time.Millisecond, Script: jsvm.Config{Slice: 5 * time.Second}}, sink)
	go l.Run()
	l.LoadPage(page, "https://example.test/dir/page", nil)
	return l, sink
}

// inner is the loop of the document that holds path, a list of iframe ids.
// Call it on the page's loop.
func inner(l *Loop, path ...string) *Loop {
	for _, id := range path {
		if l == nil || l.page == nil {
			return nil
		}
		n := l.page.Tree.ByID(id)
		if n == nil || l.page.frames[n.ID()] == nil {
			return nil
		}
		l = l.page.frames[n.ID()].child
	}
	if l == nil || l.page == nil {
		return nil
	}
	return l
}

// onLoop runs f on the page's loop. All loops of a page take turns, so f may
// look at any of them.
func onLoop(l *Loop, f func()) {
	done := make(chan struct{})
	l.post(func() { defer close(done); f() })
	<-done
}

// press clicks the middle of an element with a real mouse click, in the
// iframe that path names, once everything on screen is up to date.
func press(t *testing.T, l *Loop, id string, path ...string) {
	t.Helper()
	for deadline := time.Now().Add(patience); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		clicked := false
		onLoop(l, func() {
			at := image.Point{}
			for i := len(path); i >= 0; i-- {
				d := inner(l, path[:i]...)
				if d == nil || !d.page.loaded || d.page.Tree.Dirty() || d.renderInFlight || d.pendingFrame {
					return
				}
				name := id
				if i < len(path) {
					name = path[i]
					shown, ok := d.page.displayedFrames[d.page.Tree.ByID(name).ID()]
					if !ok || shown.frame.child == nil || shown.generation != shown.frame.generation || shown.generation != shown.frame.child.currentFrame.Load() {
						return
					}
					at = at.Sub(shown.offset)
				}
				found := false
				for _, b := range d.page.boxes {
					if b.Anchor == dom.AnchorID(d.page.Tree, d.page.Tree.ByID(name)) && !b.Bounds.Empty() {
						if i == len(path) {
							at = b.Bounds.Min.Add(b.Bounds.Size().Div(2))
						} else {
							at = at.Add(b.Bounds.Min)
						}
						found = true
						break
					}
				}
				if !found {
					return
				}
			}
			clicked = true
			l.ClickAt(image.Rectangle{Min: at, Max: at.Add(image.Pt(1, 1))})
		})
		if clicked {
			return
		}
	}
	t.Fatalf("%s in %v never became clickable", id, path)
}

const (
	aVideo  = `<video id=v width=200 height=100 src="clip.mp4"></video>`
	logPlay = `const v = document.getElementById('v'); const play = who => v.play().then(() => console.log(who + ': plays'), e => console.log(who + ': ' + e.name));`
)

func frameOf(id, attrs, page string) string {
	return `<iframe id=` + id + ` ` + attrs + ` style="width:360px;height:260px" srcdoc="` + html.EscapeString(page) + `"></iframe>`
}

func TestPressStartsVideo(t *testing.T) {
	for name, c := range map[string]struct {
		script string
		target string // "v" when empty
		starts int
	}{
		"bare":                       {``, "", 1},
		"a listener that plays":      {`v.addEventListener('click', () => play('l'))`, "", 1},
		"two that play":              {`v.addEventListener('click', () => { play('a'); play('b') }); document.body.addEventListener('click', () => play('c'))`, "", 1},
		"a page that prevents it":    {`document.body.addEventListener('click', e => e.preventDefault())`, "", 0},
		"plays and prevents":         {`v.addEventListener('click', e => { play('l'); e.preventDefault() })`, "", 1},
		"plays after a promise":      {`v.addEventListener('click', async e => { e.preventDefault(); await null; play('l') })`, "", 1},
		"plays from a timer":         {`v.addEventListener('click', e => { e.preventDefault(); setTimeout(() => play('l'), 0) })`, "", 0},
		"the page's own button":      {`document.getElementById('b').addEventListener('click', () => play('b'))`, "b", 1},
		"the page's own box":         {`document.getElementById('d').addEventListener('click', () => play('d'))`, "d", 1},
		"a key listener is no click": {`document.addEventListener('keydown', () => play('k'))`, "b", 0},
	} {
		t.Run(name, func(t *testing.T) {
			l, sink := videoLoop(t, testProfile.WithVideo(), `<p>`+aVideo+`</p><p><button id=b type=button>play</button></p><div id=d>a box of the page</div><script>`+logPlay+c.script+`</script>`)
			target := c.target
			if target == "" {
				target = "v"
			}
			press(t, l, target)
			if c.starts > 0 {
				got := waitVideo(t, sink)
				if got.Kind != jsvm.VideoPlay || got.Href != "https://example.test/dir/clip.mp4" || got.Start == 0 || got.Framed() || got.Target.Navigation != l.navGen.Load() || got.Target.Node == 0 {
					t.Fatalf("%+v", got)
				}
			}
			noMessage(t, sink, 100*time.Millisecond, func(m tea.Msg) bool { return isVideo(m) || isNavigate(m) })
		})
	}
	t.Run("by keyboard", func(t *testing.T) {
		l, sink := videoLoop(t, testProfile.WithVideo(), `<p>`+aVideo+`</p><script>`+logPlay+`v.addEventListener('click', () => play('l'))</script>`)
		waitFor(t, sink, func(m tea.Msg) bool { f, ok := m.(FrameMsg); return ok && f.Err == nil && f.Result != nil })
		l.FocusNext(false)
		waitFocus(t, sink)
		l.Activate()
		if got := waitVideo(t, sink); got.Kind != jsvm.VideoPlay {
			t.Fatalf("%+v", got)
		}
		noMessage(t, sink, 100*time.Millisecond, isVideo)
	})
}

func TestLabelIsOnePress(t *testing.T) {
	l, sink := videoLoop(t, testProfile.WithVideo(), `<p>`+aVideo+`</p><p><label id=l for=c>a label</label> <input id=c type=checkbox></p><script>`+logPlay+`
document.getElementById('l').addEventListener('click', () => { play('label'); v.pause() });
document.getElementById('c').addEventListener('click', () => play('control'));</script>`)
	press(t, l, "l")
	if got := waitVideo(t, sink); got.Kind != jsvm.VideoPlay {
		t.Fatalf("%+v", got)
	}
	if got := waitVideo(t, sink); got.Kind != jsvm.VideoStop {
		t.Fatalf("%+v", got)
	}
	waitLog(t, sink, "control: NotAllowedError")
	noMessage(t, sink, 100*time.Millisecond, isVideo)
}

const frameVideo = `<style>body{margin:0}</style>` + aVideo + `<script>` + logPlay + `
for (const e of ['play', 'playing', 'ended', 'pause']) v.addEventListener(e, () => console.log('event ' + e));
v.addEventListener('click', () => play('l'))</script>`

func TestVideoInFrame(t *testing.T) {
	grandchild := `<style>body{margin:0}</style>` + frameOf("g", "", frameVideo)
	for name, c := range map[string]struct {
		page string
		path []string
	}{
		"child":      {frameOf("f", "", frameVideo), []string{"f"}},
		"grandchild": {frameOf("f", "", grandchild), []string{"f", "g"}},
	} {
		t.Run(name, func(t *testing.T) {
			l, sink := videoLoop(t, testProfile.WithVideo(), c.page)
			press(t, l, "v", c.path...)
			got := waitVideo(t, sink)
			var frame, revision uint64
			onLoop(l, func() {
				d := inner(l, c.path...)
				frame, revision = d.cfg.frameID, l.cfg.frameHub.endpoints[d.cfg.frameID].revision
			})
			if !got.Framed() || got.Target.Frame != frame || got.Target.Revision != revision || got.Target.Navigation != l.navGen.Load() || got.Href != "https://example.test/dir/clip.mp4" {
				t.Fatalf("%+v, want frame %d, revision %d", got, frame, revision)
			}
			noMessage(t, sink, 50*time.Millisecond, isVideo)
		})
	}
	t.Run("a press in the page", func(t *testing.T) {
		l, sink := videoLoop(t, testProfile.WithVideo(), `<button id=b type=button>go</button>`+frameOf("f", "", `<style>body{margin:0}</style>`+aVideo+`<script>`+logPlay+`
addEventListener('message', () => play('told')); parent.postMessage('ready', '*')</script>`)+`<script>
document.getElementById('b').addEventListener('click', () => document.getElementById('f').contentWindow.postMessage('go', '*'))
addEventListener('message', e => console.log(e.data))</script>`)
		waitLog(t, sink, "ready")
		press(t, l, "b")
		waitLog(t, sink, "iframe: told: NotAllowedError")
		noMessage(t, sink, 50*time.Millisecond, isVideo)
	})
	t.Run("opaque", func(t *testing.T) {
		l, sink := videoLoop(t, testProfile.WithVideo(), frameOf("f", `sandbox="allow-scripts"`, frameVideo))
		press(t, l, "v", "f")
		waitFor(t, sink, func(m tea.Msg) bool {
			log, ok := m.(LogMsg)
			return ok && log.Line == "iframe: l: NotSupportedError"
		})
		noMessage(t, sink, 50*time.Millisecond, func(m tea.Msg) bool { return isVideo(m) || isNavigate(m) })
	})
}

func playing(m VideoMsg) jsvm.VideoState {
	return jsvm.VideoState{Start: m.Start, Seq: m.Seq, Phase: jsvm.VideoPlaying, Duration: 100 * time.Second, Width: 1280, Height: 720, Natural: image.Pt(1280, 720), Shown: true}
}

func TestSetVideoReachesItsDocument(t *testing.T) {
	grandchild := `<style>body{margin:0}</style>` + frameOf("g", "", frameVideo)
	l, sink := videoLoop(t, testProfile.WithVideo(), frameOf("f", "", grandchild))
	press(t, l, "v", "f", "g")
	first := waitVideo(t, sink)
	l.SetVideo(first.Target, playing(first))
	waitLog(t, sink, "iframe: iframe: event playing")

	// A new document in the same iframe hears nothing of the old one's video,
	// which is stopped.
	onLoop(l, func() {
		d := inner(l, "f")
		n := d.page.Tree.ByID("g")
		page, _ := n.Attr("srcdoc")
		_ = d.page.Tree.SetAttr(n, "srcdoc", page+"<p>again")
	})
	document := first.Target
	document.Node = 0
	if got := waitVideo(t, sink); !got.Leaves() || got.Target != document {
		t.Fatalf("%+v", got)
	}
	press(t, l, "v", "f", "g")
	second := waitVideo(t, sink)
	if second.Target == first.Target {
		t.Fatalf("the same target for two documents: %+v", second)
	}
	ended := playing(first)
	ended.Phase = jsvm.VideoEnded
	l.SetVideo(first.Target, ended)
	l.SetVideo(second.Target, playing(second))
	waitLog(t, sink, "iframe: iframe: event playing")
	ended = playing(second)
	ended.Phase = jsvm.VideoEnded

	l.LoadPage(frameOf("f", "", grandchild), "https://example.test/dir/other", nil)
	l.SetVideo(second.Target, ended)
	press(t, l, "v", "f", "g")
	third := waitFor(t, sink, func(m tea.Msg) bool {
		if log, ok := m.(LogMsg); ok && strings.HasSuffix(log.Line, "event ended") {
			t.Fatal("a state reached another document")
		}
		v, ok := m.(VideoMsg)
		return ok && v.Kind == jsvm.VideoPlay
	}).(VideoMsg)
	if third.Target.Navigation == second.Target.Navigation {
		t.Fatalf("%+v", third)
	}
}

// The reader ends a video and presses it again while the page is busy. The page
// must have heard of the end first, or the press does nothing.
func TestEndIsHeardBeforeTheNextPress(t *testing.T) {
	for name, path := range map[string][]string{"page": nil, "iframe": {"f"}} {
		t.Run(name, func(t *testing.T) {
			page := frameVideo
			if path != nil {
				page = frameOf("f", "", frameVideo)
			}
			l, sink := videoLoop(t, testProfile.WithVideo(), page)
			press(t, l, "v", path...)
			for i := range 12 { // the order was a matter of luck
				v := waitVideo(t, sink)
				if v.Kind != jsvm.VideoPlay {
					t.Fatalf("press %d: %+v", i, v)
				}
				l.SetVideo(v.Target, playing(v))
				waitLog(t, sink, strings.Repeat("iframe: ", len(path))+"event playing")
				ended := playing(v)
				ended.Phase = jsvm.VideoStopped
				busy, free := make(chan struct{}), make(chan struct{})
				l.post(func() { close(busy); <-free })
				<-busy
				l.SetVideo(v.Target, ended)
				l.tryPost(func() { // as clickAtFrame does
					d := inner(l, path...)
					d.tryPost(func() {
						if err := d.page.Sandbox.StartVideo(d.page.Tree.ByID("v").ID(), d.page.Sandbox.NewPress()); err != nil {
							t.Error(err)
						}
					})
				})
				close(free)
			}
			waitVideo(t, sink)
		})
	}
}

func TestVideoMessagesAreNotLost(t *testing.T) {
	const page = `<style>body{margin:0}</style>` + aVideo + `<script>` + logPlay + `
let clicks = 0;
v.addEventListener('ended', () => console.log('event ended'));
v.addEventListener('playing', () => console.log('event playing'));
v.addEventListener('click', e => {
 e.preventDefault();
 switch (++clicks) {
 case 1: v.play().catch(() => {}); v.pause(); break;
 case 2: v.play().catch(() => {}); break;
 case 3: for (let i = 1; i <= 1000; i++) { v.currentTime = i / 100; v.pause() } break;
 }
});</script>`
	l, sink := videoLoop(t, testProfile.WithVideo(), frameOf("f", "", page))
	press(t, l, "v", "f") // so that everything is up
	start, stop := waitVideo(t, sink), waitVideo(t, sink)
	if start.Kind != jsvm.VideoPlay || stop.Kind != jsvm.VideoStop || stop.Start != start.Start || stop.Seq <= start.Seq {
		t.Fatalf("%+v, %+v", start, stop)
	}
	click := func(d *Loop) {
		id := d.page.Tree.ByID("v").ID()
		if _, err := d.page.Sandbox.Dispatch(jsvm.Event{Type: "click", Target: id, Press: d.page.Sandbox.NewPress()}); err != nil {
			t.Error(err)
		}
	}
	fill := func(d *Loop) {
		for d.tryPost(func() {}) {
		}
	}

	// The page is busy: the child's start arrives.
	onLoop(l, func() { fill(l); click(inner(l, "f")) })
	start = waitVideo(t, sink)
	if start.Kind != jsvm.VideoPlay {
		t.Fatalf("%+v", start)
	}
	l.SetVideo(start.Target, playing(start))
	waitLog(t, sink, "iframe: event playing")

	// Many commands become the newest of each kind.
	waiting := 0
	onLoop(l, func() {
		fill(l)
		click(inner(l, "f"))
		l.cfg.videos.Lock()
		defer l.cfg.videos.Unlock()
		waiting = len(l.cfg.videos.queue)
	})
	if waiting > 2 {
		t.Errorf("%d messages wait", waiting)
	}
	var last VideoMsg
	for pauses := 0; last.At != 10*time.Second || pauses != 1; {
		m := waitVideo(t, sink)
		if m.Kind == jsvm.VideoPause {
			pauses++
		} else if last = m; m.Kind != jsvm.VideoSeek || m.Start != start.Start {
			t.Fatalf("%+v", m)
		}
	}
	noMessage(t, sink, 50*time.Millisecond, isVideo)

	// The child is busy: the last state still arrives.
	onLoop(l, func() {
		fill(inner(l, "f"))
		for i := range 1000 {
			st := playing(start)
			st.Seq, st.Position = last.Seq, time.Duration(i)*time.Millisecond
			l.SetVideo(start.Target, st)
		}
		st := playing(start)
		st.Phase = jsvm.VideoEnded
		l.SetVideo(start.Target, st)
	})
	waitLog(t, sink, "iframe: event ended")
}

func TestVideoStartsWithoutScripts(t *testing.T) {
	off := testProfile.WithVideo()
	off.Scripts = profile.ScriptsOff
	l, sink := videoLoop(t, off, `<p>`+aVideo+`</p>`)
	press(t, l, "v")
	if got := waitVideo(t, sink); got.Kind != jsvm.VideoPlay || got.Href != "https://example.test/dir/clip.mp4" {
		t.Fatalf("%+v", got)
	}

	stopped := func(p profile.Profile) (*Loop, chanSink) {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		sink := make(chanSink, 256)
		l := New(ctx, Config{Profile: p, Width: 400, MinFrame: time.Millisecond, Script: jsvm.Config{Slice: 20 * time.Millisecond, Strikes: 1}}, sink)
		go l.Run()
		l.LoadPage(`<p>`+aVideo+`</p><script>for(;;);</script>`, "https://example.test/dir/page", nil)
		f := waitFor(t, sink, func(m tea.Msg) bool { f, ok := m.(FrameMsg); return ok && f.Err == nil && f.Result != nil }).(FrameMsg)
		if _, killed, _ := pageState(t, l); !killed {
			t.Fatal("the page still runs")
		}
		l.ClickAt(centre(boxOf(t, f.Result, "v")))
		return l, sink
	}
	_, sink = stopped(testProfile.WithVideo())
	if got := waitVideo(t, sink); got.Kind != jsvm.VideoPlay || got.Start != 0 || got.Href != "https://example.test/dir/clip.mp4" {
		t.Fatalf("%+v", got)
	}
	noMessage(t, sink, 50*time.Millisecond, isVideo)
}

func TestVideoFocusableOnceItHasASource(t *testing.T) {
	const page = `<p><video id=v width=200 height=100></video></p><script>
const v = document.getElementById('v'); let clicks = 0;
addEventListener('go', () => { if (++clicks === 1) v.src = 'late.mp4'; else { v.removeAttribute('src'); v.innerHTML = '<source src="other.mp4" type="video/mp4">' } })</script>`
	focusable := func(l *Loop) (ok bool) {
		onLoop(l, func() { ok = dom.Focusable(l.page.Tree.ByID("v")) })
		return ok
	}
	send := func(l *Loop) {
		onLoop(l, func() { l.report(l.page.Sandbox.Eval("go.js", `dispatchEvent(new Event('go'))`)) })
	}
	l, sink, _ := videoProfileLoop(t, true, page)
	if focusable(l) {
		t.Fatal("focusable without a source")
	}
	send(l)
	if !focusable(l) {
		t.Fatal("not focusable with a src set by script")
	}
	send(l)
	if !focusable(l) {
		t.Fatal("not focusable with a <source> added by script")
	}
	press(t, l, "v")
	if got := waitVideo(t, sink); got.Href != "https://example.test/dir/other.mp4" {
		t.Fatalf("%+v", got)
	}
	l, _, _ = videoProfileLoop(t, false, page)
	send(l)
	if focusable(l) {
		t.Fatal("focusable without media=video")
	}
}

func TestCanPlayFollowsTheGate(t *testing.T) {
	const page = `<p>page<script>const v = document.createElement('video');
console.log(['application/vnd.apple.mpegurl', 'application/x-mpegURL', 'video/mp4', 'video/mp4; codecs="avc1.4d401f"', 'video/webm', 'video/x-unknown', 'audio/mpeg', 'text/html', '', 'mp4'].map(t => v.canPlayType(t) || '-').join(' '))</script>`
	for want, p := range map[string]profile.Profile{
		"maybe maybe maybe probably maybe - - - - -": testProfile.WithStream(),
		"- - maybe probably maybe - - - - -":         testProfile.WithVideo(),
		"- - - - - - - - - -":                        testProfile,
	} {
		_, sink := videoLoop(t, p, page)
		waitLog(t, sink, want)
	}
}

// An iframe whose scripts were stopped can get another document, and that one
// hears of its video.
func TestFrameHearsAgainAfterItsScriptsStopped(t *testing.T) {
	l, sink := videoLoop(t, testProfile.WithVideo(), frameOf("f", "", `<p>stops</p>`+frameVideo))
	press(t, l, "v", "f")
	waitVideo(t, sink)
	onLoop(l, func() {
		d := inner(l, "f")
		d.dropPage(d.page)
		_ = l.page.Tree.SetAttr(l.page.Tree.ByID("f"), "srcdoc", frameVideo+`<script>console.log('another')</script>`)
	})
	waitLog(t, sink, "iframe: another")
	press(t, l, "v", "f")
	start := waitFor(t, sink, func(m tea.Msg) bool { v, ok := m.(VideoMsg); return ok && v.Kind == jsvm.VideoPlay }).(VideoMsg)
	l.SetVideo(start.Target, playing(start))
	waitLog(t, sink, "iframe: event playing")
}

// Enter in a field submits its form, and is no press.
func TestImplicitSubmitStartsNoVideo(t *testing.T) {
	for name, form := range map[string]string{
		"submit": `<form id=g><input id=q></form><script>const at = document.getElementById('g'), on = 'submit';`,
		"button": `<form id=g><input id=q><button id=b>go</button></form><script>const at = document.getElementById('b'), on = 'click';`,
	} {
		t.Run(name, func(t *testing.T) {
			l, sink := videoLoop(t, testProfile.WithVideo(), aVideo+form+logPlay+`
at.addEventListener(on, e => { e.preventDefault(); play('entered') })</script>`)
			waitFor(t, sink, func(m tea.Msg) bool { f, ok := m.(FrameMsg); return ok && f.Err == nil && f.Result != nil })
			l.ImplicitSubmit("q")
			waitLog(t, sink, "entered: NotAllowedError")
			noMessage(t, sink, 50*time.Millisecond, isVideo)
		})
	}
}
