// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"context"
	"fmt"
	"image"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"nimbleterminal.dev/ntbrowser/profile"
)

// waitBox waits for a frame with one video, for which ok is true.
func waitBox(t *testing.T, sink chanSink, ok func(VideoBox) bool) (box VideoBox) {
	t.Helper()
	waitFor(t, sink, func(m tea.Msg) bool {
		f, frame := m.(FrameMsg)
		if !frame || len(f.Videos) != 1 {
			return false
		}
		box = f.Videos[0]
		return ok(box)
	})
	return box
}

func TestVideoBox(t *testing.T) {
	const (
		plain = `<style>body{margin:0}iframe,video{border:0;display:block}</style>`
		video = plain + `<p style="height:50px;margin:0">x</p><video id=v src="clip.mp4" style="width:200px;height:100px"></video>`
		tall  = video + `<p style="height:900px">`
	)
	at := image.Rect(0, 50, 200, 150)
	for _, c := range []struct {
		name, page   string
		bounds, clip image.Rectangle
	}{
		{"page", video, at, at},
		{"iframe", plain + `<p style="height:20px;margin:0">x</p>` + frameOf("f", "", video), at.Add(image.Pt(0, 20)), at.Add(image.Pt(0, 20))},
		{"two levels", plain + frameOf("f", "", plain+`<p style="height:30px;margin:0">x</p>`+frameOf("g", "", video)), at.Add(image.Pt(0, 30)), at.Add(image.Pt(0, 30))},
		{"scrolled", plain + frameOf("f", "", tall+`<script>onload=()=>scrollTo(0,90)</script>`), at.Sub(image.Pt(0, 90)), image.Rect(0, 0, 200, 60)},
		{"scrolled in both", plain + frameOf("f", "", plain+frameOf("g", "", tall+`<script>onload=()=>scrollTo(0,90)</script>`)+`<p style="height:900px"><script>onload=()=>scrollTo(0,30)</script>`), at.Sub(image.Pt(0, 120)), image.Rect(0, 0, 200, 30)},
		{"out of sight", plain + frameOf("f", "", tall+`<script>onload=()=>scrollTo(0,400)</script>`), at.Sub(image.Pt(0, 400)), image.Rectangle{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			l, sink := videoLoop(t, testProfile.WithVideo(), c.page)
			var last VideoBox
			got := waitBox(t, sink, func(b VideoBox) bool { last = b; return b.Bounds == c.bounds })
			if got.Clip != c.clip {
				t.Errorf("clip %v, want %v (last %v)", got.Clip, c.clip, last)
			}
			if c.clip.Empty() {
				return
			}
			// What is at the box is the video: a click there reaches it.
			middle := c.clip.Min.Add(c.clip.Size().Div(2))
			click := time.NewTicker(20 * time.Millisecond) // a click on a frame that is being replaced is lost
			defer click.Stop()
			for {
				select {
				case m := <-sink:
					if v, ok := m.(VideoMsg); ok {
						if v.Target != got.Target {
							t.Fatalf("a click at %v reached %+v, not %+v", middle, v.Target, got.Target)
						}
						return
					}
				case <-click.C:
					l.ClickAt(image.Rectangle{Min: middle, Max: middle.Add(image.Pt(1, 1))})
				case <-time.After(patience):
					t.Fatal("no click reached the video")
				}
			}
		})
	}
}

func TestVideoBoxOnlyOfVideosThatCanPlay(t *testing.T) {
	for name, c := range map[string]struct {
		p    profile.Profile
		page string
	}{
		"hidden":      {testProfile.WithVideo(), `<video src="a.mp4" width=200 style="display:none"></video>`},
		"no source":   {testProfile.WithVideo(), `<video width=200 height=100></video>`},
		"media=image": {testProfile, aVideo},
	} {
		t.Run(name, func(t *testing.T) {
			_, sink := videoLoop(t, c.p, c.page)
			f := waitFor(t, sink, func(m tea.Msg) bool { _, ok := m.(FrameMsg); return ok }).(FrameMsg)
			if f.Err != nil || len(f.Videos) != 0 {
				t.Errorf("%v %+v", f.Err, f.Videos)
			}
		})
	}
	_, sink := videoLoop(t, testProfile.WithVideo(), strings.Repeat(`<video src="a.mp4" width=20 height=10></video>`, maxVideoBoxes+5))
	if f := waitFor(t, sink, func(m tea.Msg) bool { _, ok := m.(FrameMsg); return ok }).(FrameMsg); len(f.Videos) != maxVideoBoxes {
		t.Errorf("%d boxes", len(f.Videos))
	}
}

// The iframe scrolls twice, and moves its video, while its page is being drawn.
// The box in a message is where the picture in the same message shows it.
func TestVideoBoxMatchesItsPicture(t *testing.T) {
	const child = `<style>body{margin:0}video{border:0;display:block}</style><div id=space style="height:20px"></div><div style="height:200px;background:#f00"></div>` +
		`<video src="clip.mp4" style="width:200px;height:40px;background:#fff"></video><p style="height:4000px">`
	l, sink := videoLoop(t, testProfile.WithVideo(), `<style>body{margin:0}iframe{border:0;display:block}</style>`+frameOf("f", "", child))
	next := func() int {
		var f FrameMsg
		waitFor(t, sink, func(m tea.Msg) bool { f, _ = m.(FrameMsg); return len(f.Videos) == 1 })
		img, err := f.Result.Paint(context.Background(), image.Rect(0, 0, 400, 260), 1)
		if err != nil {
			t.Fatal(err)
		}
		end := -1 // of the red, which is where the video starts
		for y := range 260 {
			if r, g, _, _ := img.At(300, y).RGBA(); r > 0xf000 && g < 0x1000 {
				end = y + 1
			}
		}
		if top := f.Videos[0].Bounds.Min.Y; top != end {
			t.Fatalf("the video is at %d, its box at %d", end, top)
		}
		return end
	}
	for next() != 220 {
	}
	entered, release := make(chan struct{}), make(chan struct{})
	l.renderJobs <- func(*paintWorker) { close(entered); <-release }
	<-entered
	scroll := func(y int, space string, done func() bool) {
		onLoop(l, func() {
			child := inner(l, "f")
			_ = child.page.Tree.SetAttr(child.page.Tree.ByID("space"), "style", "height:"+space)
			child.setFrameScroll(image.Pt(0, y))
		})
		for ok, end := false, time.Now().Add(patience); !ok; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("the iframe never scrolled to %d", y)
			}
			onLoop(l, func() {
				f := l.page.frames[l.page.Tree.ByID("f").ID()]
				ok = f.offset.Y == y && done()
			})
		}
	}
	scroll(10, "20px", func() bool { return l.renderInFlight && !l.page.Tree.Dirty() })
	scroll(30, "25px", func() bool { return true })
	close(release)
	if got := next(); got != 210 {
		t.Errorf("the frame that waited shows the video at %d", got)
	}
	if got := next(); got != 195 {
		t.Errorf("the next one at %d", got)
	}
}

// A video without a height gets one from the shape of its picture. What the
// page says about its size wins.
func TestVideoHeight(t *testing.T) {
	for _, c := range []struct {
		css, attrs      string
		unknown, square image.Point // before and after a picture of 400×400
	}{
		{"", ``, image.Pt(300, 169), image.Pt(300, 300)},
		{"", `width=160`, image.Pt(160, 90), image.Pt(160, 160)},
		{"", `style="width:100%"`, image.Pt(400, 225), image.Pt(400, 400)},
		{"video{width:100%}", ``, image.Pt(400, 225), image.Pt(400, 400)},
		{"video{max-width:100%;height:auto}", `width=1200`, image.Pt(400, 225), image.Pt(400, 400)},
		{"video{max-width:100%;height:auto}", `width=200 height=150`, image.Pt(200, 150), image.Pt(200, 200)},
		{"", `width=200 height=50`, image.Pt(200, 50), image.Pt(200, 50)},
		{"video{height:80px}", ``, image.Pt(300, 80), image.Pt(300, 80)},
		{"*{height:80px}", ``, image.Pt(300, 80), image.Pt(300, 80)},
		{"video{max-height:80px}", ``, image.Pt(300, 80), image.Pt(300, 80)},
		{"video{width:200px;aspect-ratio:2/1}", ``, image.Pt(200, 100), image.Pt(200, 100)},
	} {
		t.Run(fmt.Sprint(c.css, c.attrs), func(t *testing.T) {
			l, sink := videoLoop(t, testProfile.WithVideo(), `<style>body{margin:0}`+c.css+`</style><video id=v src="clip.mp4" `+c.attrs+`></video>`)
			first := true
			box := waitBox(t, sink, func(b VideoBox) bool {
				if first && b.Bounds.Size() != c.unknown {
					t.Fatalf("%v, want %v in the first frame", b.Bounds.Size(), c.unknown)
				}
				first = false
				return true
			})
			press(t, l, "v")
			m := waitVideo(t, sink)
			if m.Target != box.Target {
				t.Fatalf("%+v %+v", m.Target, box.Target)
			}
			st := playing(m)
			st.Width, st.Height = 400, 400
			l.SetVideo(m.Target, st)
			waitBox(t, sink, func(b VideoBox) bool { return b.Bounds.Size() == c.square })
		})
	}
}
