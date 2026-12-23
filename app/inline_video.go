// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"image"
	"math"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"nimbleterminal.dev/nthtml"

	"nimbleterminal.dev/ntbrowser/loop"
)

// A video of the page plays where the page has it: its picture is drawn over
// the cells of its box, and follows the box as the page scrolls and changes.

type videoPlace uint8

const (
	wholeWindow videoPlace = iota // a link's, and any without a usable box
	awaitingBox                   // the page is on screen, and its next frames may bring the box
	inBox
)

// videoBoxWait is how long a video waits for a box to be drawn in. A page often
// shows its video only once the reader has pressed play.
var videoBoxWait = time.Second

// A smaller box shows nothing worth watching when the video starts.
const minVideoCols, minVideoRows = 8, 4

type videoBoxTimeoutMsg struct{ of *player }

// inline reports a video that leaves the page on screen.
func (p *player) inline() bool { return p != nil && p.where != wholeWindow }

// perCell is how many document pixels a cell of the page covers.
func (m *Model) perCell() ([2]float64, bool) {
	if m.viewer == nil || !m.cssPainted {
		return [2]float64{}, false
	}
	plan, err := nthtml.PlanPaint(m.viewer.Result(), m.viewer.PaintViewport())
	if err != nil || plan.Cols*plan.CellWidth <= 0 {
		return [2]float64{}, false
	}
	width := float64(plan.Area.Dx()) / float64(plan.Cols)
	return [2]float64{width, width * float64(plan.CellHeight) / float64(plan.CellWidth)}, width > 0
}

// videoCells is the place of a video on screen, and the part of it to be seen,
// for a page that shows cols × rows cells from origin. The size depends on the
// box alone, never on the scroll position: another size costs a new picture.
func videoCells(b loop.VideoBox, perCell [2]float64, origin image.Point, cols, rows int) (place, visible image.Rectangle) {
	size := func(length int, cell float64) int {
		return min(int(float64(length)/cell+1e-6), nthtml.MaxKittyPlaceholderCells())
	}
	nearest := func(p image.Point) image.Point {
		p = p.Sub(origin)
		return image.Pt(int(math.Round(float64(p.X)/perCell[0])), int(math.Round(float64(p.Y)/perCell[1])))
	}
	cells := image.Pt(size(b.Bounds.Dx(), perCell[0]), size(b.Bounds.Dy(), perCell[1]))
	if cells.X < 1 || cells.Y < 1 {
		return image.Rectangle{}, image.Rectangle{}
	}
	at := nearest(b.Bounds.Min)
	place = image.Rectangle{Min: at, Max: at.Add(cells)}
	if b.Clip.Empty() {
		return place, image.Rectangle{}
	}
	visible = place
	from, to := nearest(b.Clip.Min), nearest(b.Clip.Max)
	if b.Clip.Min.X != b.Bounds.Min.X {
		visible.Min.X = max(visible.Min.X, from.X)
	}
	if b.Clip.Min.Y != b.Bounds.Min.Y {
		visible.Min.Y = max(visible.Min.Y, from.Y)
	}
	if b.Clip.Max.X != b.Bounds.Max.X {
		visible.Max.X = min(visible.Max.X, to.X)
	}
	if b.Clip.Max.Y != b.Bounds.Max.Y {
		visible.Max.Y = min(visible.Max.Y, to.Y)
	}
	return place, visible.Intersect(image.Rect(0, 0, cols, rows))
}

// awaitBox leaves the page on screen until the video's box is known, or too
// much time has passed.
func (m *Model) awaitBox() tea.Cmd {
	p := m.player
	p.where = awaitingBox
	m.sendSize()
	return tea.Batch(m.placeVideo(), tea.Tick(videoBoxWait, func(time.Time) tea.Msg { return videoBoxTimeoutMsg{p} }))
}

func (m *Model) fillWindow() tea.Cmd {
	p := m.player
	p.where = wholeWindow
	cmd := p.pic.SetSize(m.cols, m.viewRows())
	m.sendSize()
	return cmd
}

// placeVideo has the video follow its box. It keeps its size while the page is
// still laid out for another width, so that a new window means one new size.
func (m *Model) placeVideo() tea.Cmd {
	p := m.player
	if !p.inline() || p.element == nil {
		return nil
	}
	old := p.visible
	p.visible = image.Rectangle{}
	var box *loop.VideoBox
	for i := range m.videos {
		if m.videos[i].Target == p.element.Target {
			box = &m.videos[i]
		}
	}
	perCell, ok := m.perCell()
	if box == nil || !ok {
		return nil
	}
	view, shown := m.viewer.DocumentViewport()
	if !shown {
		return nil
	}
	place, visible := videoCells(*box, perCell, view.Min, m.viewer.Bounds().Dx(), m.viewRows())
	cells := place.Size()
	var cmds []tea.Cmd
	if m.frameWidth == m.documentWidth() {
		if p.where == awaitingBox && (cells.X < minVideoCols || cells.Y < minVideoRows) || cells.X < 1 {
			return nil
		}
		p.where = inBox
		if cells != p.cells {
			p.cells = cells
			cmds = append(cmds, p.pic.SetSize(cells.X, cells.Y))
		}
		m.sendSize()
	} else if p.where == awaitingBox {
		return nil
	} else if cells != p.cells { // of the layout before
		place.Max = place.Min.Add(p.cells)
		visible = visible.Intersect(place)
	}
	p.place, p.visible = place, visible
	if old.Empty() && !visible.Empty() {
		cmds = append(cmds, m.showFrame()) // the newest has waited
	}
	return tea.Batch(cmds...)
}

// withVideo draws the video of the page over the page.
func (m *Model) withVideo(page string) string {
	p := m.player
	if !p.inline() || p.frames == 0 || p.visible.Empty() {
		return page
	}
	video := p.pic.View()
	if video == "" {
		return page
	}
	return spliceVideo(page, video, p.place, p.visible)
}

// spliceVideo puts the visible part of a video over the rows of a page. Both
// are cells with colours; each side of a seam starts from none.
func spliceVideo(page, video string, place, visible image.Rectangle) string {
	const reset = "\x1b[m"
	pageRows, videoRows := strings.Split(page, "\n"), strings.Split(video, "\n")
	padded := func(s string, width int) string {
		return s + strings.Repeat(" ", max(0, width-ansi.StringWidth(s)))
	}
	for y := visible.Min.Y; y < visible.Max.Y; y++ {
		for y >= len(pageRows) {
			pageRows = append(pageRows, "")
		}
		row, over := pageRows[y], ""
		if i := y - place.Min.Y; i < len(videoRows) {
			over = ansi.Cut(videoRows[i], visible.Min.X-place.Min.X, visible.Max.X-place.Min.X)
		}
		out := padded(ansi.Cut(row, 0, visible.Min.X), visible.Min.X) + reset + padded(over, visible.Dx()) + reset
		if width := ansi.StringWidth(row); width > visible.Max.X {
			out += ansi.Cut(row, visible.Max.X, width)
		}
		pageRows[y] = out
	}
	return strings.Join(pageRows, "\n")
}
