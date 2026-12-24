// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"image"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"nimbleterminal.dev/ntbrowser/loop"
)

// ticking changes a document all the time, beside everything else in it.
func ticking(every string) string {
	return `<p id=n>0</p><script>let n = 0; setInterval(() => { document.getElementById('n').textContent = ++n }, ` + every + `)</script>`
}

// holdClick presses the mouse on an element of the top page, as long as it takes the
// page to be painted again, and lets go. It never clicks twice.
func (r *liveRig) holdClick(id string) {
	r.t.Helper()
	var cell image.Point
	r.until("the place of "+id, func() (ok bool) { cell, _, ok = r.cellOf(id); return ok })
	r.update(tea.MouseClickMsg{X: cell.X, Y: cell.Y, Button: tea.MouseLeft})
	gen := r.m.gen
	r.until("another picture of the page", func() bool { return r.m.gen != gen })
	r.update(tea.MouseReleaseMsg{X: cell.X, Y: cell.Y, Button: tea.MouseLeft})
}

// One click is enough, also when the page or the iframe is painted again between
// the press and the release. People hold a button for about a tenth of a second.
func TestClickOutlivesARepaint(t *testing.T) {
	t.Parallel()
	button := `<style>body{margin:0}</style><button id=b style="display:block;width:320px;height:100px">In</button><script>
document.getElementById('b').onclick = () => console.log('pressed')</script>`
	for name, c := range map[string]struct{ page, inside, id, line string }{
		"a video":                 {element("/clip.mp4", "") + ticking("100"), "", "v", "plays"},
		"an iframe":               {framed("f", "/in") + ticking("100"), button, "f", "pressed"},
		"an iframe that repaints": {framed("f", "/in"), button + ticking("33"), "f", "pressed"},
		"a video without a source": {`<video id=v style="width:320px;height:180px"></video><script>
document.getElementById('v').onclick = () => console.log('pressed')</script>` + ticking("33"), "", "v", "pressed"},
		"a video in an iframe": {framed("f", "/in") + ticking("100"), element("/clip.mp4", ""), "f", "plays"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site := newVideoSite(t)
			site.page("/", c.page)
			site.page("/in", c.inside)
			r := live(t, liveProfile(), site.URL+"/")
			if c.line == "plays" {
				r.until("the video", func() bool { return len(r.m.videos) > 0 })
			} else { // an iframe is there before its first picture is
				r.click(c.id)
				r.idle(400 * time.Millisecond)
				r.logs = nil
			}
			r.holdClick(c.id)
			clicks := func() (n int) {
				for _, l := range r.logs {
					if strings.TrimPrefix(l, "iframe: ") == c.line {
						n++
					}
				}
				return n
			}
			for end := time.Now().Add(3 * time.Second); clicks() == 0 && time.Now().Before(end); {
				r.idle(20 * time.Millisecond)
			}
			r.idle(400 * time.Millisecond) // as long as a click is tried again
			if n := clicks(); n != 1 {
				t.Errorf("one click counted %d times: console %q", n, r.logs)
			}
		})
	}
}

// The page and an iframe can have changed when a click comes to them. It is then
// tried on their next picture, for as long as the reader would expect.
func TestMissedClickIsTriedAgain(t *testing.T) {
	t.Parallel()
	site := newVideoSite(t)
	site.page("/", framed("f", "/in"))
	site.page("/in", element("/clip.mp4", "")+ticking("100"))
	r := live(t, liveProfile(), site.URL+"/")
	r.until("the video", func() bool { return len(r.m.videos) > 0 })
	r.holdClick("f")
	r.until("the click", func() bool { return r.m.clickGen != 0 })
	first := r.m.clickGen
	if r.update(loop.ClickMissedMsg{Gen: first - 1}); !r.m.pointerReleaseDeadline.IsZero() {
		t.Error("another click's miss counts for this one")
	}
	if r.update(loop.ClickMissedMsg{Gen: first}); r.m.pointerReleaseDeadline.IsZero() || r.m.clickGen != first {
		t.Fatalf("not tried again, or on the same picture: %v, picture %d", r.m.pointerReleaseDeadline, r.m.clickGen)
	}
	r.until("another try", func() bool { return r.m.clickGen != first || r.m.pointerReleaseDeadline.IsZero() })
	r.idle(500 * time.Millisecond)
	r.m.pointerReleaseDeadline, r.m.clickGen = time.Time{}, r.m.gen
	r.update(loop.ClickMissedMsg{Gen: r.m.clickGen}) // too late
	last := r.m.clickGen
	r.idle(300 * time.Millisecond)
	if r.m.clickGen != last {
		t.Error("tried again long after the click")
	}
}

// A click goes to what was pressed or to nothing.
func TestClickIsNotForWhatComesNext(t *testing.T) {
	t.Parallel()
	site := newVideoSite(t)
	site.page("/", framed("f", "/in")+`<script>addEventListener('keydown', () => {
	const g = document.createElement('iframe'); g.id = 'g'; g.src = '/in'; g.style.cssText = 'width:320px;height:180px';
	const f = document.getElementById('f'); f.parentNode.replaceChild(g, f) })</script>`)
	site.page("/in", `<style>body{margin:0}</style><button id=b style="display:block;width:320px;height:180px">In</button><script>
document.getElementById('b').onclick = () => console.log('pressed'); console.log('here')</script>`)
	r := live(t, liveProfile(), site.URL+"/")
	r.log("here")
	var cell image.Point
	r.until("the iframe", func() (ok bool) { cell, _, ok = r.cellOf("f"); return ok })
	r.update(tea.MouseClickMsg{X: cell.X, Y: cell.Y, Button: tea.MouseLeft})
	r.m.loop.InputAt(0, tea.KeyPressMsg{Code: 'x', Text: "x"})
	r.log("here")
	r.until("the other iframe", func() (ok bool) { _, _, ok = r.cellOf("g"); return ok })
	r.idle(200 * time.Millisecond)
	r.update(tea.MouseReleaseMsg{X: cell.X, Y: cell.Y, Button: tea.MouseLeft})
	r.idle(400 * time.Millisecond)
	if len(r.logs) != 0 {
		t.Errorf("console %q", r.logs)
	}
	r.click("g") // it can be clicked by itself
	r.log("pressed")
}
