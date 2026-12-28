// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package dom

import (
	"image"
	"slices"
	"strings"
)

// maxShape is document.MaxReplacedSize, the most that the renderer takes.
const maxShape = 16384

// A <video>'s content comes from the player and not from the page. What the
// renderer has to know of it goes beside the markup, by the element's id
// (Videos), so neither script nor the page's budget sees any of it.

// SetVideoShape says how large the picture of a <video> is, once that is known,
// or, if not exact, what shape it has: the size is then that of some frame.
func (t *Tree) SetVideoShape(n *Node, size image.Point, exact bool) {
	size = image.Pt(min(size.X, maxShape), min(size.Y, maxShape))
	if n == nil || n.tag != "video" || size.X <= 0 || size.Y <= 0 || size == n.shape && exact == n.exact {
		return
	}
	n.shape, n.exact, t.dirty = size, exact, true
}

// ForgetVideoShape is for a <video> that has got another source.
func (t *Tree) ForgetVideoShape(n *Node) {
	if n.shape != (image.Point{}) {
		n.shape, n.exact, t.dirty = image.Point{}, false, true
	}
}

// VideoShape is what SetVideoShape said, or zero.
func (n *Node) VideoShape() (size image.Point, exact bool) { return n.shape, n.exact }

// SetVideoShown says whether the player shows its picture in the element's
// place, which then needs none from the page.
func (t *Tree) SetVideoShown(n *Node, on bool) {
	if n == nil || n.tag != "video" || on == n.shown {
		return
	}
	n.shown, t.dirty = on, true
}

func (n *Node) VideoShown() bool { return n.shown }

// Videos are the <video> elements that the last Serialize wrote for the host to
// fill, by the ids that it wrote. No two elements have one of these ids.
func (t *Tree) Videos() map[string]*Node { return t.videos }

// filled says that the host may supply what the element shows.
func (n *Node) filled() bool {
	return n.tag == "video" && (n.composedRoot().videos || n.Poster() != "")
}

// Poster is the address of the image that a <video> shows until it plays, "" for
// none.
func (n *Node) Poster() string {
	if n.tag != "video" {
		return ""
	}
	poster, _ := n.Attr("poster")
	if strings.TrimSpace(poster) == "" {
		return ""
	}
	return poster
}

// AllowVideos lets the reader play the document's videos. The loop calls it only
// when the profile opened video.
func (t *Tree) AllowVideos() { t.root.videos = true }

func (t *Tree) VideosAllowed() bool { return t.root.videos }

// Playable reports a <video> that the reader can start.
func Playable(n *Node) bool {
	return n.tag == "video" && n.composedRoot().videos && n.hasSource()
}

func (n *Node) hasSource() bool {
	if _, ok := n.Attr("src"); ok {
		return true
	}
	return slices.ContainsFunc(n.children, func(c *Node) bool { return c.tag == "source" })
}
