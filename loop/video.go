// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"errors"
	"image"
	"image/color"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"

	"nimbleterminal.dev/nthtml/document"

	"nimbleterminal.dev/ntbrowser/content"
	"nimbleterminal.dev/ntbrowser/dom"
	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/profile"
)

// VideoTarget names a <video> in one document. Another document in the same
// iframe has another Revision, and another page another Navigation.
type VideoTarget struct {
	Navigation, Frame, Revision uint64 // Frame 0 is the top page
	Node                        dom.NodeID
}

// VideoBox is where a frame shows a <video>, in document pixels of the page
// that the frame is of: Picture is the place of the whole picture, which can be
// larger than the element, and Clip the part of it that the element, the page
// and its iframes let through, empty when it is scrolled out of sight.
type VideoBox struct {
	Target        VideoTarget
	Picture, Clip image.Rectangle
}

const maxVideoBoxes = 64

// likelyVideo is the size of a video of which nothing is known. Browsers take
// 300×150; with the most common shape, few change their size when they start.
var likelyVideo = image.Pt(300, 169)

// videoContents is what the renderer is told of the page's videos: their sizes,
// and what they show while the player does not draw there. images are those that
// have arrived. Where the profile allows no video, one without a poster keeps
// its fallback content.
func videoContents(page *Page, images map[string]image.Image) map[string]document.ReplacedContent {
	videos := page.Tree.Videos()
	out := make(map[string]document.ReplacedContent, len(videos))
	for id, n := range videos {
		poster := images[n.Poster()]
		if poster == nil && !page.Tree.VideosAllowed() {
			continue
		}
		size, exact := n.VideoShape()
		if !exact {
			natural := expectedVideo(n)
			if poster != nil {
				natural = poster.Bounds().Size()
			}
			size = reshaped(natural, size)
		}
		c := document.ReplacedContent{Size: size}
		switch {
		case n.VideoShown():
		case poster != nil:
			c.Still = poster
		case dom.Playable(n):
			c.Still = playMark()
		}
		out[id] = c
	}
	return out
}

// videoSizes is what a diagnostic snapshot needs beside the HTML, which does not
// say how large a video is.
func videoSizes(contents map[string]document.ReplacedContent) map[string]image.Point {
	out := make(map[string]image.Point, len(contents))
	for id, c := range contents {
		out[id] = c.Size
	}
	return out
}

// reshaped is a size as wide as the given one, but of another shape, if that is
// known.
func reshaped(size, shape image.Point) image.Point {
	if shape == (image.Point{}) {
		return size
	}
	high := (size.X*shape.Y + shape.X/2) / shape.X
	return image.Pt(size.X, max(1, min(high, document.MaxReplacedSize)))
}

// expectedVideo is the size of a video until its own is known: that of its
// width and height attributes, if it has both.
func expectedVideo(n *dom.Node) image.Point {
	pixels := func(name string) int {
		s, _ := n.Attr(name)
		v, err := strconv.ParseFloat(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), "px"), 64)
		if err != nil || !(v > 0) {
			return 0
		}
		return int(min(math.Ceil(v), document.MaxReplacedSize))
	}
	if size := image.Pt(pixels("width"), pixels("height")); size.X > 0 && size.Y > 0 {
		return size
	}
	return likelyVideo
}

// playMark stands in the place of a video that can be played: without it, an
// element that shows nothing yet could not be found. It is see-through, so that
// it can be made out on any page, and square, so that it suits any shape.
var playMark = sync.OnceValue(func() image.Image {
	const side, radius, half = 256, 40, 20 // half the triangle's height
	img := image.NewNRGBA(image.Rect(0, 0, side, side))
	for y := -radius; y < radius; y++ {
		for x := -radius; x < radius; x++ {
			c := color.NRGBA{128, 128, 128, 64}
			if x >= -half*2/3 && max(y, -y) <= half-(x+half*2/3)/2 {
				c.A = 255
			} else if x*x+y*y > radius*radius {
				continue
			}
			img.SetNRGBA(side/2+x, side/2+y, c)
		}
	}
	return img
})

// VideoMsg is what a document wants of the player. Only an act of the reader
// makes a VideoPlay (jsvm.Press). Its Start is 0 when the document has no
// running scripts; the states of such a start are for its layout alone.
type VideoMsg struct {
	jsvm.VideoCommand
	Target VideoTarget
}

// Leaves says that the document itself has gone, with every video that it
// started: a VideoStop for no element.
func (v VideoMsg) Leaves() bool { return v.Kind == jsvm.VideoStop && v.Target.Node == 0 }

// Framed says that the video is in an iframe.
func (v VideoMsg) Framed() bool { return v.Target.Frame != 0 }

// videoQueue takes the messages of all documents of a page to the host, past
// inboxes that may be full: a lost start or stop would leave a play() waiting
// for ever. It stays short by itself. Each start needs a press, and a start has
// one pause, one stop and, here, only its newest seek. An element has only its
// newest word on its sound.
type videoQueue struct {
	sync.Mutex
	queue   []VideoMsg
	started map[uint64]VideoTarget // the documents in iframes that have started one, by iframe
	wake    chan struct{}
}

func newVideoQueue() *videoQueue {
	return &videoQueue{started: map[uint64]VideoTarget{}, wake: make(chan struct{}, 1)}
}

func (q *videoQueue) put(m VideoMsg) {
	q.Lock()
	defer q.Unlock()
	switch m.Kind {
	case jsvm.VideoPlay:
		if m.Framed() {
			m := m.Target
			m.Node = 0
			q.started[m.Frame] = m
		}
	case jsvm.VideoSeek:
		q.queue = slices.DeleteFunc(q.queue, func(old VideoMsg) bool {
			return old.Kind == m.Kind && old.Target == m.Target && old.Start == m.Start
		})
	case jsvm.VideoSound:
		q.queue = slices.DeleteFunc(q.queue, func(old VideoMsg) bool {
			return old.Kind == m.Kind && old.Target == m.Target
		})
	}
	q.add(m)
}

func (q *videoQueue) add(m VideoMsg) {
	q.queue = append(q.queue, m)
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// gone stops the videos of an iframe whose document has gone. There can be more
// than one: a video plays on while the next is asked about, or loads.
func (q *videoQueue) gone(frame uint64) {
	if q == nil {
		return
	}
	q.Lock()
	defer q.Unlock()
	document, ok := q.started[frame]
	if !ok {
		return
	}
	delete(q.started, frame)
	q.add(VideoMsg{VideoCommand: jsvm.VideoCommand{Kind: jsvm.VideoStop}, Target: document})
}

func (q *videoQueue) take() []VideoMsg {
	q.Lock()
	defer q.Unlock()
	out := q.queue
	q.queue = nil
	return out
}

// setupVideo connects a document's <video> elements to the host.
func (l *Loop) setupVideo(page *Page, cfg *jsvm.Config) {
	media := l.cfg.Profile.Media
	cfg.Video, cfg.CanPlay = nil, nil
	cfg.VideoSource = func(id dom.NodeID) string {
		if n := page.Tree.Node(id); n != nil {
			return l.videoSource(page, n)
		}
		return ""
	}
	if !media.Allows(profile.MediaVideo) {
		return
	}
	page.Tree.AllowVideos()
	cfg.CanPlay = func(mime string) string { return canPlay(mime, media) }
	if l.cfg.frameOpaque {
		return // a sandboxed document may not make the reader's player load anything
	}
	cfg.Video = func(c jsvm.VideoCommand) error {
		l.cfg.videos.put(VideoMsg{VideoCommand: c, Target: l.videoTarget(page, c.Node)})
		return nil
	}
}

func (l *Loop) videoTarget(page *Page, node dom.NodeID) VideoTarget {
	t := VideoTarget{Navigation: page.debugNavigation, Node: node}
	if l.cfg.frameID != 0 {
		t.Navigation, t.Frame, t.Revision = l.cfg.frameHub.navigation, l.cfg.frameID, page.frameRevision
	}
	return t
}

// videoBoxes finds the videos of a finished frame. Those in iframes come from
// the child's frame whose picture this one shows, never from a newer one, and
// are mapped like a click on that picture (clickFrame).
func (l *Loop) videoBoxes(f *frameJob) []VideoBox {
	if len(f.videoNodes) == 0 || f.useChunks || f.res == nil || f.err != nil {
		return nil
	}
	var out []VideoBox
	for _, b := range f.res.Replaced {
		if n := f.videoNodes[b.ID]; n != nil && !b.Picture.Empty() {
			picture := snapped(b.Picture, b.Content)
			out = append(out, VideoBox{l.videoTarget(f.page, n.ID()), picture, picture.Intersect(b.Content).Intersect(b.Clip)})
		}
	}
	seen := map[*dom.Node]bool{}
	for _, b := range f.res.Boxes {
		n := f.videoNodes[b.Anchor]
		if n == nil || n.Tag() != "iframe" || seen[n] || b.Tag == "anchor" || b.Bounds.Empty() {
			continue
		}
		seen[n] = true
		clip := b.Bounds
		if !b.Clip.Empty() {
			clip = clip.Intersect(b.Clip)
		}
		shown, ok := f.frameImages[n.ID()]
		if !ok {
			continue
		}
		for _, v := range shown.videos {
			out = append(out, VideoBox{v.Target, shown.onPage(v.Picture, b.Bounds), shown.onPage(v.Clip, b.Bounds).Intersect(clip)})
		}
	}
	return out[:min(len(out), maxVideoBoxes)]
}

// snapped has a picture fill the box that it would fill if its shape were known
// exactly: what is known is a size in whole pixels, often of a small frame.
func snapped(picture, content image.Rectangle) image.Rectangle {
	near := func(a, b int) bool { return max(a-b, b-a) <= 1+b/200 }
	if near(picture.Dx(), content.Dx()) && near(picture.Dy(), content.Dy()) {
		return content
	}
	return picture
}

// onPage maps a part of a child's document to the page that shows the child's
// picture in the box at.
func (p framePresentation) onPage(r, at image.Rectangle) image.Rectangle {
	if r.Empty() {
		return image.Rectangle{}
	}
	size := p.image.Bounds().Size()
	point := func(q image.Point) image.Point {
		q = q.Sub(p.offset)
		return at.Min.Add(image.Pt(q.X*at.Dx()/max(1, size.X), q.Y*at.Dy()/max(1, size.Y)))
	}
	return image.Rectangle{Min: point(r.Min), Max: point(r.Max)}
}

// pressVideo is the default action of the reader's press on a <video>.
func (l *Loop) pressVideo(page *Page, n *dom.Node, press jsvm.Press) {
	err := page.Sandbox.StartVideo(n.ID(), press)
	if !errors.Is(err, jsvm.ErrDisabled) {
		l.report(err)
		return
	}
	// Scripts were stopped; the reader's click still works, as on a link.
	if l.cfg.frameOpaque || !l.cfg.Profile.Media.Allows(profile.MediaVideo) {
		return
	}
	if href := l.videoSource(page, n); href != "" {
		_, muted := n.Attr("muted")
		l.cfg.videos.put(VideoMsg{VideoCommand: jsvm.VideoCommand{Kind: jsvm.VideoPlay, Node: n.ID(), Href: href, Muted: muted, Volume: 1}, Target: l.videoTarget(page, n.ID())})
	}
}

// videoSource is a <video>'s src, else its first <source> that the media gate
// can play.
func (l *Loop) videoSource(page *Page, n *dom.Node) string {
	if raw, ok := n.Attr("src"); ok {
		return document.ResolveURL(page.Base, raw)
	}
	for _, c := range n.Children() {
		if c.Tag() != "source" {
			continue
		}
		raw, _ := c.Attr("src")
		typ, _ := c.Attr("type")
		href := document.ResolveURL(page.Base, raw)
		if href == "" {
			continue
		}
		switch kind := content.Classify(typ, href); kind {
		case content.Video, content.Stream:
			if content.Allowed(kind, l.cfg.Profile.Media) {
				return href
			}
		}
	}
	return ""
}

// canPlay is canPlayType's answer: as sure as HTML lets a browser be of a type
// that names its codecs, and less sure of one that does not.
func canPlay(mime string, media profile.Media) string {
	typ, params, _ := strings.Cut(mime, ";")
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "video/mp4", "video/webm", "video/quicktime", "video/x-m4v":
		if strings.Contains(strings.ToLower(params), "codecs") {
			return "probably"
		}
		return "maybe"
	}
	if content.Classify(typ, "") == content.Stream && content.Allowed(content.Stream, media) {
		return "maybe"
	}
	return ""
}

// SetVideo tells a document how its video does. It never waits: only the newest
// state counts.
func (l *Loop) SetVideo(t VideoTarget, st jsvm.VideoState) {
	l.videoState.Lock()
	if l.videoState.states == nil {
		l.videoState.states = map[VideoTarget]jsvm.VideoState{}
	}
	l.videoState.states[t] = st
	l.videoState.Unlock()
	select {
	case l.videoWake <- struct{}{}:
	default:
	}
}

type videoStates struct {
	sync.Mutex
	states map[VideoTarget]jsvm.VideoState
}

// takeVideoStates hands on what SetVideo left: to the document itself, or to
// the iframe's loop. A document that has been replaced hears nothing.
func (l *Loop) takeVideoStates() {
	l.videoState.Lock()
	states := l.videoState.states
	l.videoState.states = nil
	l.videoState.Unlock()
	page := l.page
	if page == nil {
		return
	}
	for t, st := range states {
		if t == l.videoTarget(page, t.Node) {
			n := page.Tree.Node(t.Node)
			// A page that has given up a start may have another source by now.
			current := st.Start == 0 || page.killed || page.Sandbox.VideoStart(t.Node) == st.Start
			if shape, exact := st.Natural, st.Natural != (image.Point{}); current && exact {
				page.Tree.SetVideoShape(n, shape, true)
			} else if current {
				page.Tree.SetVideoShape(n, image.Pt(st.Width, st.Height), false)
			}
			page.Tree.SetVideoShown(n, current && st.Shown && st.Phase < jsvm.VideoStopped)
			if !page.killed {
				l.report(ignoreDisabled(page.Sandbox.SetVideo(t.Node, st)))
			}
		} else if l.cfg.frameID == 0 && t.Navigation == page.debugNavigation && l.cfg.frameHub != nil {
			if to := l.cfg.frameHub.find(t.Frame, t.Revision); to != nil {
				to.SetVideo(t, st)
			}
		}
	}
}
