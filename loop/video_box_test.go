// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"nimbleterminal.dev/nthtml/document"

	"nimbleterminal.dev/ntbrowser/jsvm"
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
		video = plain + `<p style="height:50px;margin:0">x</p><video id=v src="clip.mp4" style="width:200px;height:100px;object-fit:fill"></video>`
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
			got := waitBox(t, sink, func(b VideoBox) bool { last = b; return b.Picture == c.bounds })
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
		`<video src="clip.mp4" style="width:200px;height:40px;background:#fff;object-fit:fill"></video><p style="height:4000px">`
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
		if top := f.Videos[0].Picture.Min.Y; top != end {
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

// waitFrame waits for a frame with one video in the page itself.
func waitFrame(t *testing.T, sink chanSink, ok func(FrameMsg) bool) (f FrameMsg) {
	t.Helper()
	waitFor(t, sink, func(m tea.Msg) bool {
		var frame bool
		f, frame = m.(FrameMsg)
		return frame && f.Result != nil && len(f.Result.Replaced) == 1 && len(f.Videos) == 1 && ok(f)
	})
	return f
}

// A video is as large as CSS makes one of its shape: the same as in Chromium,
// but for one that nothing gives a size before its own is known. That is laid
// out as 16:9 where browsers take 300×150 (likelyVideo).
func TestVideoSize(t *testing.T) {
	for _, c := range []struct {
		css, attrs      string
		unknown, square image.Point // before and after a picture of 400×400
	}{
		{"", ``, image.Pt(300, 169), image.Pt(400, 400)},
		{"", `width=160`, image.Pt(160, 90), image.Pt(160, 160)},
		{"", `style="width:100%"`, image.Pt(400, 225), image.Pt(400, 400)},
		{"video{width:100%}", ``, image.Pt(400, 225), image.Pt(400, 400)},
		{"video{max-width:100%;height:auto}", `width=1200`, image.Pt(400, 225), image.Pt(400, 400)},
		{"video{max-width:100%;height:auto}", `width=200 height=150`, image.Pt(200, 150), image.Pt(200, 200)},
		{"video{max-width:100%;height:auto}", `width=" 200px" height=150px`, image.Pt(200, 150), image.Pt(200, 200)},
		{"video{width:200px;height:auto}", `width=100% height=150`, image.Pt(200, 113), image.Pt(200, 200)},
		{"video{width:120px;height:auto}", `width=0.4 height=0.1`, image.Pt(120, 120), image.Pt(120, 120)},
		{"video{width:120px;height:auto}", `width=1e99 height=NaN`, image.Pt(120, 68), image.Pt(120, 120)},
		{"video{width:16px;height:auto}", `width=1e99 height=inf`, image.Pt(16, 16), image.Pt(16, 16)},
		{"", `width=200 height=50`, image.Pt(200, 50), image.Pt(200, 50)},
		{"video{height:80px}", ``, image.Pt(142, 80), image.Pt(80, 80)},
		{"*{height:80px}", ``, image.Pt(142, 80), image.Pt(80, 80)},
		{"video{max-height:80px}", ``, image.Pt(142, 80), image.Pt(80, 80)},
		{"video{width:200px;aspect-ratio:2/1}", ``, image.Pt(200, 100), image.Pt(200, 100)},
	} {
		t.Run(fmt.Sprint(c.css, c.attrs), func(t *testing.T) {
			l, sink := videoLoop(t, testProfile.WithVideo(), `<style>body{margin:0}`+c.css+`</style><video id=v src="clip.mp4" `+c.attrs+`></video>`)
			size := func(f FrameMsg) image.Point { return f.Result.Replaced[0].Bounds.Size() }
			f := waitFrame(t, sink, func(FrameMsg) bool { return true })
			if got := size(f); got != c.unknown {
				t.Fatalf("%v, want %v in the first frame", got, c.unknown)
			}
			press(t, l, "v")
			m := waitVideo(t, sink)
			if m.Target != f.Videos[0].Target {
				t.Fatalf("%+v %+v", m.Target, f.Videos[0].Target)
			}
			st := playing(m)
			st.Natural = image.Pt(400, 400)
			l.SetVideo(m.Target, st)
			waitFrame(t, sink, func(f FrameMsg) bool { return size(f) == c.square })
		})
	}
}

// What the player gets is the place of the whole picture, and how much of it
// the element shows.
func TestVideoPicture(t *testing.T) {
	const square = `<style>body{margin:0}iframe,video{border:0;display:block}video{width:200px;height:100px}</style><video id=v src="clip.mp4" style="%s"></video>`
	content := image.Rect(0, 0, 200, 100)
	for _, c := range []struct {
		style         string
		picture, clip image.Rectangle
	}{
		{"", image.Rect(50, 0, 150, 100), image.Rect(50, 0, 150, 100)},
		{"object-fit:cover", image.Rect(0, -50, 200, 150), content},
		{"object-fit:none", image.Rect(-100, -150, 300, 250), content},
		{"object-fit:scale-down", image.Rect(50, 0, 150, 100), image.Rect(50, 0, 150, 100)},
		{"object-fit:fill", content, content},
		{"object-fit:cover;border:10px solid;padding:5px;box-sizing:border-box", image.Rect(15, -35, 185, 135), image.Rect(15, 15, 185, 85)},
		{"object-fit:cover;visibility:hidden", image.Rect(0, -50, 200, 150), image.Rectangle{}},
	} {
		for _, framed := range []bool{false, true} {
			t.Run(fmt.Sprint(c.style, " ", framed), func(t *testing.T) {
				page, path, off := fmt.Sprintf(square, c.style), []string(nil), image.Point{}
				if framed {
					page, path, off = `<style>body{margin:0}iframe{border:0;display:block}</style><p style="height:20px;margin:0">x</p>`+frameOf("f", "", page), []string{"f"}, image.Pt(0, 20)
				}
				l, sink := videoLoop(t, testProfile.WithVideo(), page)
				waitBox(t, sink, func(VideoBox) bool { return true })
				var target VideoTarget
				onLoop(l, func() {
					d := inner(l, path...)
					target = d.videoTarget(d.page, d.page.Tree.ByID("v").ID())
				})
				l.SetVideo(target, jsvm.VideoState{Natural: image.Pt(400, 400), Shown: true})
				got := waitBox(t, sink, func(b VideoBox) bool { return b.Picture == c.picture.Add(off) })
				want := c.clip
				if !want.Empty() {
					want = want.Add(off)
				}
				if got.Clip != want {
					t.Errorf("%+v, want the clip %v", got, want)
				}
			})
		}
	}
}

// Shapes are known to a pixel in 300 or so. That is no reason to leave a strip
// of the page beside a picture that has its box's shape.
func TestVideoFillsABoxOfItsShape(t *testing.T) {
	for _, c := range []struct{ box, natural, want image.Point }{
		{image.Pt(400, 225), image.Pt(300, 169), image.Pt(400, 225)},
		{image.Pt(1920, 1080), image.Pt(300, 169), image.Pt(1920, 1080)},
		{image.Pt(1920, 1080), image.Pt(1920, 1080), image.Pt(1920, 1080)},
		{image.Pt(1080, 1920), image.Pt(300, 535), image.Pt(1080, 1920)},
		{image.Pt(400, 230), image.Pt(300, 169), image.Pt(400, 225)},
		{image.Pt(410, 225), image.Pt(300, 169), image.Pt(399, 225)},
	} {
		for _, fit := range []string{"contain", "cover"} {
			picture := func(size image.Point) image.Rectangle {
				at := c.box.Sub(size).Div(2)
				return image.Rectangle{Min: at, Max: at.Add(size)}
			}
			res, err := document.Render(context.Background(), strings.NewReader(fmt.Sprintf(`<style>body{margin:0}</style><video id=v style="display:block;width:%dpx;height:%dpx;object-fit:%s">`, c.box.X, c.box.Y, fit)),
				document.Options{Width: 2000, NoImage: true, Replaced: map[string]document.ReplacedContent{"v": {Size: c.natural}}})
			if err != nil {
				t.Fatal(err)
			}
			got := snapped(res.Replaced[0].Picture, res.Replaced[0].Content)
			if fit == "contain" && got != picture(c.want) || fit == "cover" && (got == res.Replaced[0].Content) != (c.want == c.box) {
				t.Errorf("%v in %v, %s: %v", c.natural, c.box, fit, got)
			}
		}
	}
}

// middle is the colour in the middle of the frame's video.
func middle(t *testing.T, f FrameMsg) color.Color {
	t.Helper()
	box := f.Result.Replaced[0].Bounds
	img, err := f.Result.Paint(context.Background(), box, 1)
	if err != nil {
		t.Fatal(err)
	}
	return img.At(box.Dx()/2, box.Dy()/2)
}

var (
	white   = color.Color(color.RGBA{255, 255, 255, 255})
	marked  = color.Color(color.RGBA{128, 128, 128, 255}) // playMark
	posterA = color.Color(color.RGBA{200, 0, 0, 255})
	posterB = color.Color(color.RGBA{0, 0, 200, 255})
)

// Until the player shows its picture, and again once it has gone, a mark shows
// where the video is.
func TestVideoIsMarkedUntilItPlays(t *testing.T) {
	l, sink := videoLoop(t, testProfile.WithVideo(), `<style>body{margin:0}</style><video id=v src="clip.mp4"></video>`)
	until := func(want color.Color) {
		t.Helper()
		waitFrame(t, sink, func(f FrameMsg) bool { return middle(t, f) == want })
	}
	until(marked)
	var old VideoMsg
	for _, c := range []struct{ during, after jsvm.VideoPhase }{{jsvm.VideoPlaying, jsvm.VideoStopped}, {jsvm.VideoPaused, jsvm.VideoEnded}, {jsvm.VideoWaiting, jsvm.VideoFailed}} {
		press(t, l, "v")
		m := waitVideo(t, sink)
		st := playing(m)
		st.Phase = c.during
		l.SetVideo(m.Target, st)
		until(white)
		st.Phase = c.after
		l.SetVideo(m.Target, st)
		until(marked)
		old = m
	}
	// A start that is over says nothing more.
	st := playing(old)
	st.Natural = image.Pt(100, 100)
	l.SetVideo(old.Target, st)
	noMessage(t, sink, 50*time.Millisecond, func(m tea.Msg) bool { _, ok := m.(FrameMsg); return ok })
}

// Only a video that can be played has the mark.
func TestVideoWithoutASourceIsNotMarked(t *testing.T) {
	_, sink := videoLoop(t, testProfile.WithVideo(), `<style>body{margin:0}</style><video id=v tabindex=0></video>`)
	if got := middle(t, waitFrame(t, sink, func(FrameMsg) bool { return true })); got != white {
		t.Errorf("%v", got)
	}
}

// The player reports four times a second. Only what changes the page costs a
// frame of it.
func TestVideoStatesCauseOneLayout(t *testing.T) {
	l, sink := videoLoop(t, testProfile.WithVideo(), `<video id=v src="clip.mp4"></video>`)
	waitFrame(t, sink, func(FrameMsg) bool { return true })
	press(t, l, "v")
	m := waitVideo(t, sink)
	isFrame := func(m tea.Msg) bool { _, ok := m.(FrameMsg); return ok }
	noMessage(t, sink, 50*time.Millisecond, isFrame)
	for i := range 20 {
		st := playing(m)
		st.Position = time.Duration(i) * time.Second
		l.SetVideo(m.Target, st)
		if i == 0 {
			waitFrame(t, sink, func(f FrameMsg) bool { return f.Result.Replaced[0].Bounds.Dx() > 300 })
		}
		noMessage(t, sink, 10*time.Millisecond, isFrame)
	}
}
