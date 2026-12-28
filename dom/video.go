// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package dom

import "image"

// maxShape is document.MaxReplacedSize, the most that the renderer takes.
const maxShape = 16384

// A <video>'s content comes from the player and not from the page. What the
// renderer has to know of it goes beside the markup, by the element's id
// (Videos), so neither script nor the page's budget sees any of it.

// SetVideoShape says how large the picture of a <video> is, once that is known.
func (t *Tree) SetVideoShape(n *Node, size image.Point) {
	size = image.Pt(min(size.X, maxShape), min(size.Y, maxShape))
	if n == nil || n.tag != "video" || size.X <= 0 || size.Y <= 0 || size == n.shape {
		return
	}
	n.shape, t.dirty = size, true
}

// VideoShape is what SetVideoShape said, or zero.
func (n *Node) VideoShape() image.Point { return n.shape }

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

// filled says that the host supplies what the element shows.
func (n *Node) filled() bool { return n.tag == "video" && n.composedRoot().videos }
