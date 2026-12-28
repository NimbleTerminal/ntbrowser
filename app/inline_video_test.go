// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"fmt"
	"image"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/kitty"

	"nimbleterminal.dev/ntbrowser/loop"
)

func TestVideoCells(t *testing.T) {
	const most = 100000
	for _, c := range []struct {
		name           string
		picture, clip  image.Rectangle // clip is picture when empty
		origin         image.Point
		place, visible image.Rectangle
	}{
		{"exact", image.Rect(100, 200, 420, 400), image.Rectangle{}, image.Pt(0, 0), image.Rect(10, 10, 42, 20), image.Rect(10, 10, 42, 20)},
		{"the size is rounded down", image.Rect(100, 200, 429, 405), image.Rectangle{}, image.Pt(0, 0), image.Rect(10, 10, 42, 20), image.Rect(10, 10, 42, 20)},
		{"no wider than its shape", image.Rect(100, 200, 429, 419), image.Rectangle{}, image.Pt(0, 0), image.Rect(11, 10, 41, 20), image.Rect(11, 10, 41, 20)},
		{"no higher than its shape", image.Rect(100, 200, 219, 440), image.Rectangle{}, image.Pt(0, 0), image.Rect(10, 10, 21, 21), image.Rect(10, 10, 21, 21)},
		{"the position to the nearest", image.Rect(96, 209, 416, 409), image.Rectangle{}, image.Pt(0, 0), image.Rect(10, 10, 42, 20), image.Rect(10, 10, 42, 20)},
		{"scrolled", image.Rect(100, 1200, 420, 1400), image.Rectangle{}, image.Pt(0, 1000), image.Rect(10, 10, 42, 20), image.Rect(10, 10, 42, 20)},
		{"over the top", image.Rect(100, 1200, 420, 1400), image.Rectangle{}, image.Pt(0, 1300), image.Rect(10, -5, 42, 5), image.Rect(10, 0, 42, 5)},
		{"over the bottom", image.Rect(100, 700, 420, 900), image.Rectangle{}, image.Pt(0, 0), image.Rect(10, 35, 42, 45), image.Rect(10, 35, 42, 40)},
		{"over the left", image.Rect(100, 200, 420, 400), image.Rectangle{}, image.Pt(200, 0), image.Rect(-10, 10, 22, 20), image.Rect(0, 10, 22, 20)},
		{"over the right", image.Rect(700, 200, 1020, 400), image.Rectangle{}, image.Pt(0, 0), image.Rect(70, 10, 102, 20), image.Rect(70, 10, 80, 20)},
		{"out of the window", image.Rect(100, 1200, 420, 1400), image.Rectangle{}, image.Pt(0, 0), image.Rect(10, 60, 42, 70), image.Rectangle{}},
		{"clipped by an iframe", image.Rect(100, 200, 420, 400), image.Rect(150, 240, 300, 380), image.Pt(0, 0), image.Rect(10, 10, 42, 20), image.Rect(15, 12, 30, 19)},
		{"one side clipped", image.Rect(96, 209, 416, 409), image.Rect(96, 209, 416, 300), image.Pt(0, 0), image.Rect(10, 10, 42, 20), image.Rect(10, 10, 42, 15)},
		{"clipped away", image.Rect(100, 200, 420, 400), image.Rect(0, 0, 0, 1), image.Pt(0, 0), image.Rect(10, 10, 42, 20), image.Rectangle{}},
		{"letterboxed", image.Rect(50, 0, 150, 100), image.Rectangle{}, image.Pt(0, 0), image.Rect(5, 0, 15, 5), image.Rect(5, 0, 15, 5)},
		{"cover", image.Rect(-100, 200, 500, 400), image.Rect(0, 200, 400, 400), image.Pt(0, 0), image.Rect(-10, 10, 50, 20), image.Rect(0, 10, 40, 20)},
		{"cover, half scrolled out", image.Rect(0, -300, 400, 700), image.Rect(0, 100, 400, 300), image.Pt(0, 200), image.Rect(0, -25, 40, 25), image.Rect(0, 0, 40, 5)},
		{"cover, too wide", image.Rect(-1600, 0, 2000, 2000), image.Rect(0, 0, 400, 2000), image.Pt(0, 0), image.Rect(-128, 9, 167, 91), image.Rect(0, 9, 40, 40)},
		{"too wide and high", image.Rect(0, 0, most, most), image.Rectangle{}, image.Pt(most/2-400, most/2-400), image.Rect(-108, -54, 188, 94), image.Rect(0, 0, 80, 40)},
		{"less than a cell", image.Rect(100, 200, 105, 210), image.Rectangle{}, image.Pt(0, 0), image.Rectangle{}, image.Rectangle{}},
	} {
		if c.clip == (image.Rectangle{}) {
			c.clip = c.picture
		}
		place, visible := videoCells(loop.VideoBox{Picture: c.picture, Clip: c.clip}, [2]float64{10, 20}, c.origin, 80, 40)
		if place != c.place || visible != c.visible {
			t.Errorf("%s: %v %v, want %v %v", c.name, place, visible, c.place, c.visible)
		}
	}
}

// A picture that has not the shape of its cells leaves some of them to the
// terminal, whose background is not the page's.
func TestVideoCellsHaveThePicturesShape(t *testing.T) {
	const cellW, cellH = 9, 18
	for w := 72; w < 700; w += 7 {
		for h := 72; h < 700; h += 11 {
			box := image.Rect(0, 0, w, h)
			place, _ := videoCells(loop.VideoBox{Picture: box, Clip: box}, [2]float64{cellW, cellH}, image.Point{}, 100, 100)
			cols, rows := float64(place.Dx()*cellW), float64(place.Dy()*cellH)
			if cols > float64(w) || rows > float64(h) {
				t.Fatalf("%d×%d: %v is larger", w, h, place.Size())
			}
			shape := float64(w) / float64(h)
			beside, below := cols-rows*shape, rows-cols/shape
			if beside > max(cellW, cellH*shape)/2+0.01 || below > max(cellH, cellW/shape)/2+0.01 {
				t.Fatalf("%d×%d: %v leaves %.1f pixels beside and %.1f below", w, h, place.Size(), beside, below)
			}
		}
	}
}

// Rounding the box's edges one by one would change its size by a cell on the
// way, and every change costs a new picture and a new size for the helper.
func TestVideoCellsStableWhileScrolling(t *testing.T) {
	t.Parallel()
	site := newVideoSite(t)
	site.page("/", `<p style="height:700px"></p><video src="/clip.mp4" style="margin-left:33px;width:487px;height:273px"></video><p style="height:9000px">`)
	r := live(t, liveProfile(), site.URL+"/")
	for _, c := range []struct {
		name string
		cols int
		zoom string
	}{{"plain", 80, ""}, {"zoomed", 80, "+++"}, {"wide", 700, ""}} {
		r.update(tea.WindowSizeMsg{Width: c.cols, Height: 40})
		for _, k := range c.zoom {
			r.start(r.m.viewer.Update(tea.KeyPressMsg{Code: k, Text: string(k)}))
		}
		r.until("the layout", func() bool { return r.m.frameInputReady() && r.m.frameWidth == r.m.documentWidth() })
		sizes, seen := map[image.Point]bool{}, 0
		for i := range 400 {
			r.m.viewer.Pan(0, 7)
			if c.zoom != "" && i%3 == 0 {
				r.m.viewer.Pan(1, 0)
			}
			perCell, ok := r.m.perCell()
			if !ok || len(r.m.videos) != 1 {
				t.Fatalf("%s: %v %v", c.name, perCell, r.m.videos)
			}
			place, visible := videoCells(r.m.videos[0], perCell, r.m.viewer.PaintViewport().Origin, r.m.viewer.Bounds().Dx(), r.m.viewRows())
			sizes[place.Size()] = true
			if !visible.Empty() {
				seen++
			}
		}
		if len(sizes) != 1 || seen < 20 {
			t.Errorf("%s: sizes %v, seen %d times", c.name, sizes, seen)
		}
		r.m.viewer.Pan(0, -100000)
	}
}

// cellsOf splits a row into its cells, each with the colours that it has.
func cellsOf(row string) (out []string) {
	style, state := "", byte(0)
	for row != "" {
		seq, width, n, next := ansi.DecodeSequence(row, state, nil)
		if width > 0 {
			out = append(out, style+seq)
		} else if strings.HasPrefix(seq, "\x1b[") {
			if seq == "\x1b[m" || seq == "\x1b[0m" || seq == "\x1b[39m" {
				style = ""
			} else {
				style = seq
			}
		}
		row, state = row[n:], next
	}
	return out
}

func TestSpliceVideo(t *testing.T) {
	kittyGrid := func(id, cols, rows int) string {
		var lines []string
		for y := range rows {
			line := fmt.Sprintf("\x1b[38;2;0;0;%dm", id)
			for x := range cols {
				line += string([]rune{kitty.Placeholder, kitty.Diacritic(y), kitty.Diacritic(x)})
			}
			lines = append(lines, line+"\x1b[39m")
		}
		return strings.Join(lines, "\n")
	}
	glyphGrid := func(id, cols, rows int) string {
		var lines []string
		for y := range rows {
			line := ""
			for x := range cols {
				line += fmt.Sprintf("\x1b[38;2;%d;%d;%dm▀", id, x, y)
			}
			lines = append(lines, line+"\x1b[m")
		}
		return strings.Join(lines, "\n")
	}
	const cols, rows = 12, 6
	for mode, grid := range map[string]func(id, cols, rows int) string{"kitty": kittyGrid, "glyph": glyphGrid} {
		for name, place := range map[string]image.Rectangle{
			"middle": image.Rect(3, 1, 9, 4), "left": image.Rect(0, 1, 6, 4), "right": image.Rect(6, 1, 12, 4), "top": image.Rect(3, 0, 9, 3), "bottom": image.Rect(3, 3, 9, 6),
			"cut left": image.Rect(-2, 1, 4, 4), "cut right": image.Rect(8, 1, 14, 4), "cut above": image.Rect(3, -2, 9, 1), "cut below": image.Rect(3, 4, 9, 8), "cut everywhere": image.Rect(-3, -2, 15, 9),
		} {
			page, video := grid(1, cols, rows), grid(2, place.Dx(), place.Dy())
			visible := place.Intersect(image.Rect(0, 0, cols, rows))
			got := strings.Split(spliceVideo(page, video, place, visible), "\n")
			if len(got) != rows {
				t.Fatalf("%s %s: %d rows", mode, name, len(got))
			}
			pageRows, videoRows := strings.Split(page, "\n"), strings.Split(video, "\n")
			for y, row := range got {
				cells := cellsOf(row)
				if len(cells) != cols || ansi.StringWidth(row) != cols {
					t.Fatalf("%s %s: row %d has %d cells: %q", mode, name, y, len(cells), row)
				}
				for x, cell := range cells {
					want := cellsOf(pageRows[y])[x]
					if image.Pt(x, y).In(visible) {
						want = cellsOf(videoRows[y-place.Min.Y])[x-place.Min.X]
					}
					if cell != want {
						t.Fatalf("%s %s: cell %d,%d is %q, want %q", mode, name, x, y, cell, want)
					}
				}
			}
		}
		// A short page, and a picture that still has another size.
		out := spliceVideo("ab\n\nc", grid(2, 2, 1), image.Rect(4, 0, 8, 2), image.Rect(4, 0, 8, 2))
		if lines := strings.Split(out, "\n"); len(lines) != 3 || ansi.StringWidth(lines[0]) != 8 || ansi.StringWidth(lines[1]) != 8 || ansi.Strip(lines[1]) != strings.Repeat(" ", 8) || lines[2] != "c" {
			t.Errorf("%s: %q", mode, out)
		}
	}
}

// inBoxRig plays a video in its box. The page has script, and before and after
// the video what the caller gives.
func inBoxRig(t *testing.T, before, after, script string) *liveRig {
	t.Helper()
	site := newVideoSite(t)
	site.page("/", before+element("/clip.mp4", script)+after)
	r := live(t, liveProfile(), site.URL+"/")
	r.click("v")
	r.log("plays")
	r.playing()
	if r.m.player.where != inBox || r.m.overlay() {
		t.Fatalf("the video is not in its box: %+v", r.m.player)
	}
	return r
}

func TestVideoPlaysInItsBox(t *testing.T) {
	t.Parallel()
	r := inBoxRig(t, `<p style="height:40px;margin:0">x</p>`, "", "")
	p := r.m.player
	if p.place != image.Rect(0, 2, 32, 11) || p.visible != p.place || p.sized != image.Pt(320, 180) {
		t.Fatalf("place %v, visible %v, frames of %v", p.place, p.visible, p.sized)
	}
	r.until("the picture", func() bool { return !p.pic.Status().Busy })
	rows, page := strings.Split(r.m.View().Content, "\n"), strings.Split(r.m.viewer.View(), "\n")
	for y, video := range strings.Split(p.pic.View(), "\n") {
		got, under := cellsOf(rows[y+2]), cellsOf(page[y+2])
		if want := cellsOf(video); strings.Join(got[:32], "") != strings.Join(want, "") || strings.Join(got[32:], "") != strings.Join(under[32:], "") {
			t.Fatalf("row %d: %q", y+2, rows[y+2])
		}
	}
	if len(rows) != r.m.rows {
		t.Errorf("%d rows", len(rows))
	}
}

func TestScrollingDoesNotResize(t *testing.T) {
	t.Parallel()
	r := inBoxRig(t, `<p style="height:213px">x</p>`, `<p style="height:4000px">x`, "")
	p := r.m.player
	sized, cells, places := p.sized, p.cells, map[image.Rectangle]bool{}
	for i := range 50 {
		button := tea.MouseWheelDown
		if i >= 25 {
			button = tea.MouseWheelUp
		}
		r.update(tea.MouseWheelMsg{X: 70, Y: 1, Button: button})
		r.idle(2 * time.Millisecond)
		places[p.visible] = true
		if r.m.player != p || p.sized != sized || p.cells != cells {
			t.Fatalf("step %d: %v %v, was %v %v", i, p.sized, p.cells, sized, cells)
		}
	}
	if len(places) < 5 {
		t.Errorf("the video did not follow the page: %v", places)
	}
}

func TestRepaintingPageKeepsVideo(t *testing.T) {
	t.Parallel()
	r := inBoxRig(t, "", `<p id=n>`, `setInterval(() => { document.getElementById('n').textContent = Date.now() }, 1)`)
	p, first := r.m.player, r.m.gen
	sized, cells, frames := p.sized, p.cells, p.frames
	r.until("100 frames of the page", func() bool {
		if r.m.player != p || p.sized != sized || p.cells != cells || p.where != inBox {
			t.Fatalf("%v %v, was %v %v", p.sized, p.cells, sized, cells)
		}
		return r.m.gen >= first+100 && p.frames > frames+3
	})
}

func TestWindowResizeMovesVideo(t *testing.T) {
	t.Parallel()
	site := newVideoSite(t)
	site.page("/", `<style>video{width:50%!important;height:auto!important;aspect-ratio:16/9!important}</style>`+element("/clip.mp4", ""))
	r := live(t, liveProfile(), site.URL+"/")
	r.click("v")
	r.playing()
	p := r.m.player
	before := p.sized
	if before != image.Pt(390, 220) { // 11 rows fit in a box of 400×225, and 39 columns have their shape
		t.Fatalf("%v", before)
	}
	r.update(tea.WindowSizeMsg{Width: 120, Height: 40})
	if p.sized != before {
		t.Fatalf("%v before the page is laid out anew", p.sized)
	}
	sizes := []image.Point{before}
	r.until("the new layout", func() bool {
		if s := p.sized; s != sizes[len(sizes)-1] {
			sizes = append(sizes, s)
		}
		return r.m.frameInputReady() && r.m.frameWidth == 1200
	})
	if len(sizes) != 2 || sizes[1] != image.Pt(570, 320) || p.place != image.Rect(1, 0, 58, 16) {
		t.Errorf("sizes %v, place %v", sizes, p.place)
	}
	r.update(tea.WindowSizeMsg{Width: 120, Height: 12}) // only fewer rows
	r.idle(20 * time.Millisecond)
	if p.sized != sizes[1] || p.visible != image.Rect(1, 0, 58, 10) {
		t.Errorf("in a low window: %v %v", p.sized, p.visible)
	}
}

// The media answer often comes before the page's next frame, when the box of a
// video that the click uncovers is still unknown.
func TestFastStartGoesInline(t *testing.T) {
	t.Parallel()
	for name, page := range map[string]string{
		"uncovered": `<button id=b>play</button><video id=v src="/clip.mp4" style="display:none;width:320px;height:180px"></video>
<script>document.getElementById('b').onclick = () => { const v = document.getElementById('v'); v.style.display = 'block'; v.play().then(() => console.log('plays')) }</script>`,
		"created": `<button id=b>play</button><script>document.getElementById('b').onclick = () => {
const v = document.createElement('video'); v.src = '/live.m3u8'; v.style.cssText = 'display:block;width:320px;height:180px'; document.body.append(v);
v.play().then(() => console.log('plays')) }</script>`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site := newVideoSite(t)
			site.page("/", page)
			r := live(t, liveProfile(), site.URL+"/")
			r.hold = func(msg tea.Msg) bool { f, ok := msg.(loop.FrameMsg); return ok && len(f.Videos) > 0 }
			r.click("b")
			r.until("a player", func() bool { return r.m.player != nil })
			if p := r.m.player; p.where != awaitingBox || r.m.overlay() || p.sized != (image.Point{}) {
				t.Fatalf("%+v", p)
			}
			r.release()
			r.playing()
			if p := r.m.player; p.where != inBox || p.sized != image.Pt(320, 180) {
				t.Fatalf("%+v", p)
			}
			r.log("plays")
		})
	}
}

func TestTinyOrMissingBoxUsesWholeWindow(t *testing.T) {
	t.Parallel()
	for name, style := range map[string]string{"tiny": "width:60px;height:60px", "hidden": "display:none"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site := newVideoSite(t)
			site.page("/", `<button id=b>play</button><video id=v src="/clip.mp4" style="`+style+`"></video><script>document.getElementById('b').onclick = () => document.getElementById('v').play().then(() => console.log('plays'))</script>`)
			r := live(t, liveProfile(), site.URL+"/")
			r.click("b")
			r.until("a player", func() bool { return r.m.player != nil })
			began := time.Now()
			if r.m.overlay() || r.m.player.where != awaitingBox {
				t.Fatalf("no wait: %+v", r.m.player)
			}
			r.until("the whole window", func() bool { return r.m.player.where == wholeWindow })
			if waited := time.Since(began); waited < videoBoxWait/2 || r.m.player.sized != image.Pt(800, 440) || !r.m.overlay() {
				t.Errorf("after %v: %+v", waited, r.m.player)
			}
			r.log("plays")
		})
	}
	t.Run("chunked", func(t *testing.T) {
		t.Parallel()
		site := newVideoSite(t)
		site.page("/", element("/clip.mp4", ""))
		r := live(t, liveProfile(), site.URL+"/", func(c *loop.Config) { c.Chunked = true })
		r.click("v")
		r.until("a player", func() bool { return r.m.player != nil })
		if r.m.player.where != wholeWindow {
			t.Errorf("%+v", r.m.player)
		}
	})
	t.Run("later", func(t *testing.T) {
		t.Parallel()
		r := inBoxRig(t, "", "", `setTimeout(() => { v.style.width = '40px'; console.log('small') }, 300)`)
		r.log("small")
		r.until("a small video", func() bool { return r.m.player.cells.X < minVideoCols })
		if r.m.player.where != inBox {
			t.Errorf("%+v", r.m.player)
		}
	})
}

func TestHiddenVideoSendsNoFrames(t *testing.T) {
	t.Parallel()
	r := inBoxRig(t, "", `<p style="height:4000px">x`, "")
	p := r.m.player
	wheel := func(b tea.MouseButton) { r.update(tea.MouseWheelMsg{X: 70, Y: 1, Button: b}) }
	for i := 0; !p.visible.Empty(); i++ {
		if i > 50 {
			t.Fatalf("still visible: %v", p.visible)
		}
		wheel(tea.MouseWheelDown)
	}
	r.until("a frame that waits", func() bool { return p.waiting && !p.pic.Status().Busy })
	frames := p.frames
	r.idle(100 * time.Millisecond)
	if p.frames != frames || !p.playing || r.m.player != p {
		t.Fatalf("%d frames went to a picture that nobody sees", p.frames-frames)
	}
	for i := 0; p.visible.Empty(); i++ {
		if i > 50 {
			t.Fatal("never visible again")
		}
		wheel(tea.MouseWheelUp)
	}
	if p.frames != frames+1 {
		t.Errorf("%d new frames with the message that brought it back", p.frames-frames)
	}
}

// A video that starts below the window plays, for its page as well.
func TestVideoOutOfSightPlays(t *testing.T) {
	t.Parallel()
	site := newVideoSite(t)
	site.page("/", `<button id=b>play</button><p style="height:3000px"></p>`+element("/clip.mp4", `document.getElementById('b').onclick = () => v.play().then(() => console.log('plays unseen'))`))
	r := live(t, liveProfile(), site.URL+"/")
	r.click("b")
	r.log("plays unseen")
	if p := r.m.player; p.where != inBox || p.frames != 0 {
		t.Errorf("%+v", p)
	}
}

func TestPageWorksAroundVideo(t *testing.T) {
	t.Parallel()
	r := inBoxRig(t, `<button id=b style="display:block;height:40px" onclick="0">x</button>`, `<p style="height:4000px">x`, `document.getElementById('b').onclick = () => console.log('clicked')`)
	r.update(tea.MouseMotionMsg{X: 1, Y: 1, Button: tea.MouseNone})
	if !r.m.hoverActive {
		t.Error("no hover")
	}
	r.click("b")
	r.log("clicked")
	before := r.m.viewer.PaintViewport().Origin
	r.update(tea.MouseWheelMsg{X: 70, Y: 1, Button: tea.MouseWheelDown})
	if r.m.viewer.PaintViewport().Origin == before {
		t.Error("the wheel does not scroll the page")
	}
	if r.m.player == nil || r.m.player.where != inBox {
		t.Error("the video is gone")
	}
}
