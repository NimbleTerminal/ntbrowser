// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"context"
	"image"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/profile"
)

// settle waits until the documents along path are on screen as they are.
func settle(t *testing.T, l *Loop, path ...string) {
	t.Helper()
	for deadline := time.Now().Add(patience); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		ok := true
		onLoop(l, func() {
			for i := range len(path) + 1 {
				d := inner(l, path[:i]...)
				if d == nil || !d.page.loaded || d.page.Tree.Dirty() || d.renderInFlight || d.pendingFrame {
					ok = false
					return
				}
				if i < len(path) {
					shown, displayed := d.page.displayedFrames[d.page.Tree.ByID(path[i]).ID()]
					if !displayed || shown.frame.child == nil || shown.generation != shown.frame.generation || shown.generation != shown.frame.child.currentFrame.Load() {
						ok = false
						return
					}
				}
			}
		})
		if ok {
			return
		}
	}
	t.Fatalf("%v never came to rest", path)
}

// focusLine is what a FocusMsg says, for comparison.
func focusLine(f FocusMsg) string {
	where := f.Source
	if f.InFrame {
		where += ">"
	}
	return strings.TrimSpace(where + " " + f.Control.Kind + " " + f.Control.Label)
}

// walk sends keys (tab, back, enter, leave) and checks what each focuses.
func walk(t *testing.T, l *Loop, sink chanSink, path []string, steps ...[2]string) {
	t.Helper()
	for i, s := range steps {
		settle(t, l, path...)
		switch s[0] {
		case "tab":
			l.FocusNext(false)
		case "back":
			l.FocusNext(true)
		case "enter":
			l.Activate()
		case "leave":
			l.LeaveFrameFocus()
		}
		if got := focusLine(waitFocus(t, sink)); got != s[1] {
			t.Fatalf("step %d, %s: focus on %q, want %q", i, s[0], got, s[1])
		}
	}
}

func TestFrameFocusOrder(t *testing.T) {
	const log = `<script>addEventListener('focusin', e => console.log('in ' + e.target.id))</script>`
	deep := `<button id=a>Deep</button>`
	middle := `<button id=a>One</button><input id=t aria-label=Field><select><option>x</select><a href="/x">Link</a>` +
		`<input type=checkbox aria-label=Check><video width=100 height=50 title=Film src="clip.mp4"></video>` +
		frameOf("g", "title=Nested", deep) + `<button id=z>Last</button>`
	page := `<button id=a>A</button>` + frameOf("f", "title=Inner", middle) + `<button id=b>B</button>` + log
	l, sink := videoLoop(t, testProfile.WithVideo(), page)
	walk(t, l, sink, []string{"f", "g"},
		[2]string{"tab", "a button A"},
		[2]string{"tab", "f iframe Inner"},
		[2]string{"tab", "b button B"}, // not entered, so passed
		[2]string{"back", "f iframe Inner"},
		[2]string{"enter", "f> iframe Inner"},
		[2]string{"tab", "f> button One"},
		[2]string{"tab", "f> checkbox Check"},
		[2]string{"tab", "f> video Film"},
		[2]string{"tab", "f> iframe Nested"},
		[2]string{"enter", "f> iframe Nested"},
		[2]string{"tab", "f> button Deep"},
		[2]string{"tab", "f> button Last"},
		[2]string{"tab", "b button B"},

		[2]string{"back", "f iframe Inner"},
		[2]string{"enter", "f> iframe Inner"},
		[2]string{"back", "f> button Last"}, // from the end, not from where it was left
		[2]string{"back", "f> iframe Nested"},
		[2]string{"enter", "f> iframe Nested"},
		[2]string{"back", "f> button Deep"},
		[2]string{"back", "f> video Film"},
		[2]string{"back", "f> checkbox Check"},
		[2]string{"back", "f> button One"},
		[2]string{"back", "a button A"},

		[2]string{"tab", "f iframe Inner"},
		[2]string{"enter", "f> iframe Inner"},
		[2]string{"tab", "f> button One"},
		[2]string{"leave", "f iframe Inner"},
		[2]string{"enter", "f> iframe Inner"},
		[2]string{"tab", "f> button One"},
	)
	onLoop(l, func() {
		if got := l.page.Sandbox.Active(); got != l.page.Tree.ByID("f").ID() {
			t.Error("document.activeElement is not the iframe")
		}
	})
}

func TestFrameFocusSkipsWhatHasNoDocument(t *testing.T) {
	button := `<button>In</button>`
	for _, tc := range []struct {
		name, attrs, inner string
		frames             profile.Frames
		enter              string
	}{
		{"no control", "", `<p>text<input>`, profile.FramesOrigin, "f"},
		{"frames off", "", button, profile.FramesOff, ""},
		{"failed", `sandbox="allow-everything"`, button, profile.FramesOrigin, ""},
		{"failed, with a tabindex", `sandbox="allow-everything" tabindex=0`, button, profile.FramesOrigin, ""},
		{"taken out of the order", `tabindex=-1`, button, profile.FramesOrigin, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, sink := framesWith(t, tc.frames, `<button id=a>A</button>`+frameOf("f", tc.attrs, tc.inner)+`<button id=b>B</button>`)
			if strings.HasPrefix(tc.name, "failed") {
				waitLogContaining(t, sink, "unsupported iframe sandbox")
			}
			path := []string{}
			if tc.enter != "" || strings.HasPrefix(tc.name, "taken") {
				path = append(path, "f")
			}
			steps := [][2]string{{"tab", "a button A"}, {"tab", "b button B"}}
			if tc.enter != "" {
				steps = [][2]string{{"tab", "a button A"}, {"tab", "f iframe"}, {"enter", "f> iframe"}, {"tab", "b button B"}, {"back", "f iframe"}, {"enter", "f> iframe"}, {"back", "a button A"}}
			}
			walk(t, l, sink, path, steps...)
		})
	}
}

func TestFrameActivate(t *testing.T) {
	middle := `<button id=b>Play</button><input type=checkbox id=c aria-label=Check>` + aVideo + `<video id=w width=200 height=100 src="other.mp4"></video><script>` + logPlay + `
document.getElementById('b').onclick = () => { console.log('pressed'); play('button') };
document.getElementById('c').onchange = e => console.log('checked ' + e.target.checked);
addEventListener('keydown', e => console.log('key ' + e.key));</script>`
	page := `<button id=b>Top</button>` + frameOf("f", "", middle) + `<script>addEventListener('click', e => console.log('page clicked ' + e.target.id))</script>`
	l, sink := videoLoop(t, testProfile.WithVideo(), page)
	walk(t, l, sink, []string{"f"},
		[2]string{"tab", "b button Top"},
		[2]string{"tab", "f iframe"},
		[2]string{"enter", "f> iframe"},
		[2]string{"tab", "f> button Play"})
	want := func(what, id, file string) {
		t.Helper()
		m := waitVideo(t, sink)
		var target VideoTarget
		onLoop(l, func() {
			d := inner(l, "f")
			target = d.videoTarget(d.page, d.page.Tree.ByID(id).ID())
		})
		if m.Kind != jsvm.VideoPlay || m.Target != target || !strings.HasSuffix(m.Href, file) {
			t.Errorf("%s: %+v, want %+v", what, m, target)
		}
	}
	settle(t, l, "f")
	l.Activate()
	want("the button", "v", "/clip.mp4") // its script may start a video, so this was a press
	settle(t, l, "f")
	l.InputAt(0, tea.KeyPressMsg{Code: 'x', Text: "x"})
	waitLogContaining(t, sink, "key x")
	walk(t, l, sink, []string{"f"}, [2]string{"tab", "f> checkbox Check"})
	settle(t, l, "f")
	l.Activate()
	waitLogContaining(t, sink, "checked true")
	walk(t, l, sink, []string{"f"}, [2]string{"tab", "f> video"})
	settle(t, l, "f")
	l.FocusNext(false)
	f := waitFocus(t, sink)
	onLoop(l, func() {
		if d := inner(l, "f"); f.Video != d.videoTarget(d.page, d.page.Tree.ByID("w").ID()) {
			t.Errorf("focus on the video %+v", f.Video)
		}
	})
	settle(t, l, "f")
	l.Activate()
	want("the video", "w", "/other.mp4")
	noMessage(t, sink, 50*time.Millisecond, isLogWith("page clicked"))
}

// The reader must see what has the focus, though only the iframe's own document
// can scroll to it.
func TestFrameFocusScrollsIntoView(t *testing.T) {
	middle := `<button>Top</button><div style="height:900px"></div><button id=z>Low</button><div style="height:900px"></div>`
	l, sink := videoLoop(t, testProfile.WithVideo(), frameOf("f", "", middle))
	walk(t, l, sink, []string{"f"},
		[2]string{"tab", "f iframe"}, [2]string{"enter", "f> iframe"}, [2]string{"tab", "f> button Top"}, [2]string{"tab", "f> button Low"})
	settle(t, l, "f")
	inView := func(id string) (in bool) {
		onLoop(l, func() {
			d := inner(l, "f")
			window := image.Rectangle{Max: image.Pt(d.cfg.Width, d.cfg.FrameHeight)}.Add(d.page.frameScroll)
			for _, b := range d.page.boxes {
				in = in || b.Anchor == id && !b.Bounds.Empty() && b.Bounds.In(window)
			}
		})
		return in
	}
	if !inView("z") {
		t.Error("the focused button is out of sight")
	}
	walk(t, l, sink, []string{"f"}, [2]string{"back", "f> button Top"})
	settle(t, l, "f")
	if inView("z") {
		t.Error("did not scroll back")
	}
}

// Focus goes where scripts and the reader send it, and what is left behind
// keeps no keys.
func TestFrameFocusMoves(t *testing.T) {
	middle := `<button id=b>In</button><input type=password id=t aria-label=Secret value=hunter2><script>
document.getElementById('b').onclick = () => document.getElementById('t').focus();
addEventListener('keydown', e => console.log('inner key ' + e.key))</script>`
	page := `<button id=a>A</button>` + frameOf("f", "", middle) + `<script>addEventListener('keydown', e => {
	console.log('page key ' + e.key);
	if (e.key === 'r') document.getElementById('f').remove()
})</script>`
	l, sink := videoLoop(t, testProfile.WithVideo(), page)
	into := [][2]string{{"tab", "f iframe"}, {"enter", "f> iframe"}, {"tab", "f> button In"}}
	walk(t, l, sink, []string{"f"}, append([][2]string{{"tab", "a button A"}}, into...)...)

	// The document in the iframe focuses its own field: told, without its value.
	settle(t, l, "f")
	l.Activate()
	f := waitFocus(t, sink)
	if focusLine(f) != "f> password Secret" || f.Control.Value != "" || f.User {
		t.Errorf("%+v", f)
	}
	// The page takes the focus back.
	settle(t, l, "f")
	onLoop(l, func() { l.report(l.page.Sandbox.SetFocus(l.page.Tree.ByID("a").ID())) })
	if f := waitFocus(t, sink); focusLine(f) != "a button A" {
		t.Errorf("%+v", f)
	}
	l.InputAt(0, tea.KeyPressMsg{Code: 'x', Text: "x"})
	waitLogContaining(t, sink, "page key x")

	// A click inside enters as well.
	press(t, l, "b", "f")
	waitFor(t, sink, func(m tea.Msg) bool { f, ok := m.(FocusMsg); return ok && focusLine(f) == "f> button In" })
	settle(t, l, "f")
	l.InputAt(0, tea.KeyPressMsg{Code: 'y', Text: "y"})
	waitLogContaining(t, sink, "inner key y")
	l.LeaveFrameFocus()
	waitFor(t, sink, func(m tea.Msg) bool { f, ok := m.(FocusMsg); return ok && focusLine(f) == "f iframe" })

	// The iframe goes while it has the keys.
	walk(t, l, sink, []string{"f"}, [2]string{"enter", "f> iframe"})
	onLoop(l, func() {
		_, err := l.page.Sandbox.Dispatch(jsvm.Event{Type: "keydown", Key: "r"}) // the page's script takes it away
		l.report(err)
	})
	if f := waitFocus(t, sink); focusLine(f) != "" || f.InFrame {
		t.Errorf("%+v", f)
	}
	l.InputAt(0, tea.KeyPressMsg{Code: 'z', Text: "z"})
	waitLogContaining(t, sink, "page key z")
}

// Nothing takes keys when an iframe's document gives way to one that never comes.
func TestFrameFocusLostWithItsDocument(t *testing.T) {
	page := frameOf("f", "", `<button id=b>In</button>`) + `<button id=a>A</button><script>
addEventListener('keydown', e => { console.log('page key ' + e.key); if (e.key === 'r') document.getElementById('f').setAttribute('sandbox', 'allow-everything') })</script>`
	l, sink := videoLoop(t, testProfile.WithVideo(), page)
	walk(t, l, sink, []string{"f"}, [2]string{"tab", "f iframe"}, [2]string{"enter", "f> iframe"}, [2]string{"tab", "f> button In"})
	onLoop(l, func() {
		_, err := l.page.Sandbox.Dispatch(jsvm.Event{Type: "keydown", Key: "r"})
		l.report(err)
	})
	waitLogContaining(t, sink, "unsupported iframe sandbox")
	if f := waitFocus(t, sink); focusLine(f) != "" || f.InFrame {
		t.Errorf("%+v", f)
	}
	walk(t, l, sink, nil, [2]string{"tab", "a button A"}, [2]string{"tab", "a button A"})
}

// An iframe that loads itself again, as a player does when its event begins,
// keeps the focus and the keys.
func TestFrameFocusOutlivesReload(t *testing.T) {
	site := newFrameSite(t, `<button id=b></button><script>document.getElementById('b').textContent = 'Load ' + n;
if (n === 1) document.getElementById('b').onclick = () => location.reload()</script>`)
	l, sink, f := scriptTestLoop(t, reloadProfile(profile.ScriptNavOrigin), site.URL)
	l.LoadPage(`<button id=a>A</button><iframe id=f src="/child"></iframe>`, site.URL+"/", f)
	walk(t, l, sink, []string{"f"},
		[2]string{"tab", "a button A"}, [2]string{"tab", "f iframe"}, [2]string{"enter", "f> iframe"}, [2]string{"tab", "f> button Load 1"})
	settle(t, l, "f")
	l.Activate()
	for deadline := time.Now().Add(patience); site.count("/child") < 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no second load")
		}
	}
	waitChild(t, l)
	settle(t, l, "f")
	l.FocusNext(false)
	waitFor(t, sink, func(m tea.Msg) bool { f, ok := m.(FocusMsg); return ok && focusLine(f) == "f> button Load 2" })
}

func waitLogContaining(t *testing.T, sink chanSink, text string) {
	t.Helper()
	waitFor(t, sink, isLogWith(text))
}

func framesWith(t *testing.T, frames profile.Frames, page string) (*Loop, chanSink) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	p := testProfile.WithVideo()
	p.Frames = frames
	sink := make(chanSink, 256)
	l := New(ctx, Config{Profile: p, Script: jsvm.Config{Slice: patience}, Width: 400, MinFrame: time.Millisecond}, sink)
	go l.Run()
	l.LoadPage(page, "https://example.test/", nil)
	return l, sink
}

// Leaving an iframe with the mouse is told as well, so that the status line does
// not go on naming a control in it.
func TestFrameFocusLeftByMouse(t *testing.T) {
	inside := `<button id=b>In</button><div style="height:900px">long</div>`
	page := `<style>body{margin:0}</style>` + frameOf("f", "", inside) + frameOf("g", "", inside)
	l, sink := videoLoop(t, testProfile.WithVideo(), page)
	settle(t, l, "g")
	wheel := func(id string) {
		t.Helper()
		settle(t, l, id)
		onLoop(l, func() {
			for _, b := range l.page.boxes {
				if b.Anchor == id && !b.Bounds.Empty() {
					l.ScrollFrameAt(l.page.frameGen, image.Rectangle{Max: image.Pt(1, 1)}.Add(b.Bounds.Min.Add(image.Pt(20, 90))), image.Pt(0, 40))
					return
				}
			}
			t.Error("no box")
		})
		settle(t, l, id)
	}
	in := [][2]string{{"enter", "f> iframe"}, {"tab", "f> button In"}}
	walk(t, l, sink, []string{"f"}, append([][2]string{{"tab", "f iframe"}}, in...)...)
	wheel("f")
	noMessage(t, sink, 50*time.Millisecond, func(m tea.Msg) bool { _, ok := m.(FocusMsg); return ok })
	onLoop(l, func() {
		if !l.inFrame(l.page) || inner(l, "f").page.frameScroll.Y != 40 {
			t.Error("the wheel over the iframe with the focus took it away, or did not scroll")
		}
	})
	wheel("g")
	if f := waitFocus(t, sink); focusLine(f) != "f iframe" {
		t.Errorf("wheel over another iframe: %+v", f)
	}
	onLoop(l, func() {
		if l.page.frameFocus != l.page.Tree.ByID("g").ID() || l.inFrame(l.page) {
			t.Error("the wheel gave more than the scrolling keys")
		}
	})
	walk(t, l, sink, []string{"f"}, in...)
	settle(t, l, "f")
	onLoop(l, func() { l.ClickAtFrame(0, image.Rect(390, 5000, 391, 5001)) }) // beside everything
	if f := waitFocus(t, sink); f.InFrame {
		t.Errorf("click beside: %+v", f)
	}
}

// A wheel over an iframe gives it the scrolling keys, never Enter: also when the
// iframe is the page's focused element already, or a script makes it that.
func TestWheelDoesNotEnterAnIframe(t *testing.T) {
	inside := `<button id=b>In</button><div style="height:900px">long</div><script>
document.getElementById('b').onclick = () => console.log('pressed');
document.getElementById('b').focus()</script>`
	for _, by := range []string{"reader", "script"} {
		t.Run("focused by "+by, func(t *testing.T) {
			l, sink := videoLoop(t, testProfile.WithVideo(), `<button id=a>A</button>`+frameOf("f", "", inside))
			settle(t, l, "f")
			if by == "reader" {
				walk(t, l, sink, []string{"f"}, [2]string{"tab", "a button A"}, [2]string{"tab", "f iframe"})
				settle(t, l, "f")
			}
			onLoop(l, func() {
				for _, b := range l.page.boxes {
					if b.Anchor == "f" && !b.Bounds.Empty() {
						l.ScrollFrameAt(l.page.frameGen, image.Rectangle{Max: image.Pt(1, 1)}.Add(b.Bounds.Min.Add(image.Pt(20, 90))), image.Pt(0, 40))
						return
					}
				}
				t.Error("no box")
			})
			waitFor(t, sink, func(m tea.Msg) bool { f, ok := m.(FrameFocusMsg); return ok && f.Active })
			settle(t, l, "f")
			if by == "script" {
				onLoop(l, func() { l.report(l.page.Sandbox.SetFocus(l.page.Tree.ByID("f").ID())) })
				if f := waitFocus(t, sink); focusLine(f) != "f iframe" {
					t.Fatalf("%+v", f)
				}
				settle(t, l, "f")
			}
			walk(t, l, sink, []string{"f"}, [2]string{"enter", "f> iframe"})
			waitFor(t, sink, func(m tea.Msg) bool {
				if isLogWith("pressed")(m) {
					t.Error("Enter went to a button that the reader had not reached")
				}
				f, ok := m.(FocusMsg)
				return ok && focusLine(f) == "f> button In"
			})
			settle(t, l, "f")
			l.Activate()
			waitLogContaining(t, sink, "pressed")
		})
	}
}

// Esc works however much an iframe has to say: its console lines go through the
// same queue as the reader's keys.
func TestLeaveFrameWithAFullInbox(t *testing.T) {
	l, sink := videoLoop(t, testProfile.WithVideo(), frameOf("f", "", `<button id=b>In</button>`)+`<button id=a>A</button>`)
	walk(t, l, sink, []string{"f"}, [2]string{"tab", "f iframe"}, [2]string{"enter", "f> iframe"}, [2]string{"tab", "f> button In"})
	settle(t, l, "f")
	var child *Loop
	onLoop(l, func() { child = inner(l, "f") })
	busy, free := make(chan struct{}), make(chan struct{})
	l.tryPost(func() { close(busy); <-free })
	<-busy
	for _, full := range []*Loop{l, child} {
		for full.tryPost(func() {}) {
		}
		time.Sleep(5 * time.Millisecond) // the iframe's loop takes one, and waits for the page's
		for full.tryPost(func() {}) {
		}
	}
	l.LeaveFrameFocus()
	close(free)
	if f := waitFocus(t, sink); focusLine(f) != "f iframe" {
		t.Fatalf("%+v", f)
	}
	settle(t, l, "f")
	left := false
	onLoop(l, func() {
		if l.page.frameFocus != 0 {
			t.Error("the iframe still has the keys")
		}
	})
	// The iframe's own loop lets go of the focus when its turn comes.
	for deadline := time.Now().Add(patience); !left && time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		onLoop(l, func() { left = child.page.Sandbox.Active() == 0 })
	}
	if !left {
		t.Error("a control in the iframe still has the focus")
	}
}

// Tab leaves an iframe whose scripts were stopped. Its page goes on.
func TestTabLeavesAStoppedIframe(t *testing.T) {
	l, sink := videoLoop(t, testProfile.WithVideo(), `<button id=a>A</button>`+frameOf("f", "", `<button id=b>In</button>`)+`<button id=z>Z</button>`)
	in := [][2]string{{"tab", "f iframe"}, {"enter", "f> iframe"}, {"tab", "f> button In"}}
	walk(t, l, sink, []string{"f"}, append([][2]string{{"tab", "a button A"}}, in...)...)
	settle(t, l, "f")
	onLoop(l, func() { child := inner(l, "f"); child.dropPage(child.page) })
	l.FocusNext(false)
	if f := waitFocus(t, sink); focusLine(f) != "z button Z" {
		t.Fatalf("Tab: %+v", f)
	}
	for _, s := range [][3]string{{"back", "f iframe"}, {"enter", "f> iframe"}, {"back", "a button A"}} {
		switch s[0] {
		case "back":
			l.FocusNext(true)
		case "enter":
			l.Activate()
		}
		if f := waitFocus(t, sink); focusLine(f) != s[1] {
			t.Fatalf("%s: %+v", s[0], f)
		}
	}
}

// A click that comes too late for the picture it was made on is told, and does
// nothing else: the host may try it on the next one.
func TestLateClickIsTold(t *testing.T) {
	page := `<style>body{margin:0}</style>` + frameOf("f", "", `<style>body{margin:0}</style><button id=b style="display:block;width:200px;height:80px">In</button><script>
document.getElementById('b').onclick = () => console.log('pressed')</script>`)
	missed := func(gen uint64) func(tea.Msg) bool {
		return func(m tea.Msg) bool { c, ok := m.(ClickMissedMsg); return ok && c.Gen == gen }
	}
	for name, late := range map[string]func(*Loop){
		"the page has changed":    func(l *Loop) { l.page.Tree.MarkDirty() },
		"the iframe has changed":  func(l *Loop) { inner(l, "f").page.Tree.MarkDirty() },
		"the iframe is far ahead": func(l *Loop) { l.page.frames[l.page.Tree.ByID("f").ID()].generation++ },
	} {
		t.Run(name, func(t *testing.T) {
			l, sink := videoLoop(t, testProfile.WithVideo(), page)
			settle(t, l, "f")
			var gen uint64
			var area image.Rectangle
			onLoop(l, func() {
				gen = l.page.frameGen
				for _, b := range l.page.boxes {
					if b.Anchor == "f" && !b.Bounds.Empty() {
						area = image.Rectangle{Max: image.Pt(1, 1)}.Add(b.Bounds.Min.Add(image.Pt(20, 20)))
					}
				}
				late(l)
				l.ClickAtFrame(gen, area)
			})
			waitFor(t, sink, func(m tea.Msg) bool {
				if isLogWith("pressed")(m) {
					t.Error("clicked")
				}
				return missed(gen)(m)
			})
			noMessage(t, sink, 50*time.Millisecond, isLogWith("pressed"))
		})
	}
	l, sink := videoLoop(t, testProfile.WithVideo(), page)
	press(t, l, "b", "f")
	waitFor(t, sink, func(m tea.Msg) bool {
		if _, ok := m.(ClickMissedMsg); ok {
			t.Error("a click that was made is told as missed")
		}
		return isLogWith("pressed")(m)
	})
}
