// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"image"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"nimbleterminal.dev/nthtml"

	"nimbleterminal.dev/ntbrowser/internal/hlstest"
	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/loop"
)

// layoutRig opens a page with a video of the given style, whose pictures have
// the given shape, and plays it in its place. pages counts the layouts and
// paints of the page.
func layoutRig(t *testing.T, src, style string, shape image.Point, config ...func(*loop.Config)) (r *liveRig, pages *int) {
	t.Helper()
	site := newVideoSite(t)
	site.live.Variants = append(site.live.Variants, hlstest.Variant{Name: "1080", Bandwidth: 5_000_000, Width: 1920, Height: 1080, Codecs: "avc1.640028,mp4a.40.2"})
	site.page("/", `<video id=v style="display:block;`+style+`" src="`+src+`"></video><p style="height:3000px">x`)
	r, pages = live(t, liveProfile(), site.URL+"/", config...), new(int)
	r.d.shape = shape
	r.hold = func(m tea.Msg) bool {
		switch m.(type) {
		case loop.FrameMsg, nthtml.PaintRequest, nthtml.PaintReady:
			*pages++
		}
		return false
	}
	r.update(tea.WindowSizeMsg{Width: 80, Height: 140}) // for the middle of any video
	r.click("v")
	r.playing()
	return r, pages
}

func (r *liveRig) box() image.Rectangle {
	if res := r.m.viewer.Result(); res != nil && len(res.Replaced) == 1 {
		return res.Replaced[0].Bounds
	}
	return image.Rectangle{}
}

func TestVideoFrameCostsNoPage(t *testing.T) {
	t.Parallel()
	r, pages := layoutRig(t, "/clip.mp4", "", image.Point{})
	p := r.m.player
	r.until("the page around the picture", func() bool { return r.m.viewer.InputReady() && p.frames > 5 })
	r.idle(100 * time.Millisecond)
	before, frames, gen := *pages, p.frames, r.m.gen
	if before == 0 || before > 4 {
		t.Errorf("the start cost %d layouts and paints", before)
	}
	r.until("20 frames of the video", func() bool { return p.frames >= frames+20 })
	if *pages != before || r.m.gen != gen {
		t.Errorf("%d frames of the video cost %d of the page", p.frames-frames, *pages-before)
	}
}

// The page takes the shape of the pictures, and gives the video its place back
// when the reader stops it.
func TestPortraitVideo(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		style      string
		box, place image.Rectangle
	}{
		"without a size": {"", image.Rect(0, 0, 300, 533), image.Rect(0, 0, 29, 26)},
		"in a wide box":  {"width:640px;height:320px;background:#000", image.Rect(0, 0, 640, 320), image.Rect(23, 0, 41, 16)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, _ := layoutRig(t, "/clip.mp4", c.style, image.Pt(18, 32))
			p := r.m.player
			r.until("a portrait picture", func() bool { return r.box() == c.box && p.place == c.place })
			if p.sized != image.Pt(c.place.Dx()*10, c.place.Dy()*20) {
				t.Errorf("frames of %v for %v", p.sized, p.place)
			}
			r.update(tea.KeyPressMsg{Code: tea.KeyEscape})
			r.idle(100 * time.Millisecond)
			if r.m.player != nil || r.box() != c.box {
				t.Errorf("after it stopped: %v", r.box())
			}
		})
	}
}

// A picture that covers its box is larger than the box, but the helper and the
// terminal are never asked for more than they take.
func TestCoverStaysWithinItsLimits(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		style   string
		visible image.Rectangle
	}{
		"small": {"width:200px;height:400px;object-fit:cover", image.Rect(0, 0, 20, 20)},
		"huge":  {"width:400px;height:2600px;object-fit:cover", image.Rect(0, 23, 40, 106)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, _ := layoutRig(t, "/clip.mp4", c.style, image.Point{})
			p := r.m.player
			r.until("its place", func() bool { return p.visible == c.visible })
			if cells := p.place.Size(); max(cells.X, cells.Y) > nthtml.MaxKittyPlaceholderCells() || cells.X <= p.visible.Dx() || cells != p.cells {
				t.Errorf("%v cells, %v", cells, p.cells)
			}
			if p.sized.X*p.sized.Y > maxVideoPixels || p.sized.X*9/16-p.sized.Y > 20 || p.sized.Y-p.sized.X*9/16 > 20 {
				t.Errorf("frames of %v", p.sized)
			}
		})
	}
}

// The quality is chosen by the size of the picture. If the page laid the video
// out by the quality in turn, one would hold the other where it is.
func TestQualityDoesNotSizeTheVideo(t *testing.T) {
	t.Parallel()
	r, pages := layoutRig(t, "/live.m3u8", "", image.Point{})
	p := r.m.player
	first := p.state.Width
	r.until("the best quality's size", func() bool { return r.box().Size() == image.Pt(800, 450) })
	r.idle(100 * time.Millisecond)
	before := *pages
	r.until("another quality", func() bool { return p.state.Width != first })
	r.idle(100 * time.Millisecond)
	if first != 640 || p.state.Width != 1920 || *pages != before || r.box().Size() != image.Pt(800, 450) {
		t.Errorf("from %d to %d: %d layouts, %v", first, p.state.Width, *pages-before, r.box())
	}
}

// A page whose scripts were stopped is laid out like any other.
func TestVideoShapeWithoutScripts(t *testing.T) {
	t.Parallel()
	site := newVideoSite(t)
	site.page("/", `<video id=v src="/clip.mp4"></video><script>for(;;);</script>`)
	r := live(t, liveProfile(), site.URL+"/", func(c *loop.Config) { c.Script = jsvm.Config{Slice: 20 * time.Millisecond, Strikes: 1} })
	r.d.shape = image.Pt(18, 32)
	r.click("v")
	r.playing()
	if r.m.player.element.Start != 0 {
		t.Fatal("the page still runs")
	}
	r.until("a portrait box", func() bool { return r.box().Size() == image.Pt(300, 533) })
}
