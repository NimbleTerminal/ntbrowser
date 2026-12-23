// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package dom

import (
	"fmt"
	"image"
	"strconv"
)

const (
	// videoRule makes a <video> as high as the shape of its picture asks, unless
	// the page gives it a height. :where has no weight and the rule comes first,
	// so whatever a page says about its videos wins.
	videoRule = `<style>:where(video){aspect-ratio:var(--nt-shape,16/9)}:where(video:not([height])){height:auto}</style>`
	// The renderer gives a video a box only when it has a size of its own.
	videoWidth = "300"
	maxShape   = 9999
	// videoCost is what one <video> can add to the renderer's input.
	videoCost = len(videoRule) + len(` width="`+videoWidth+`" style="--nt-shape:9999/9999;"`)
)

// SetVideoShape says how large the picture of a <video> is. It changes only what
// the renderer is given, never the document.
func (t *Tree) SetVideoShape(n *Node, width, height int) {
	shape := image.Pt(min(width, maxShape), min(height, maxShape))
	if n == nil || n.tag != "video" || width <= 0 || height <= 0 || shape == n.shape {
		return
	}
	n.shape = shape
	if t.root.videos {
		t.dirty = true
	}
}

// videoAttrs are the attributes of a <video> for the renderer. Until the shape
// of the picture is known, a page's width and height attributes give it, as in
// browsers.
func videoAttrs(n *Node) []*Attr {
	shape := n.shape
	if shape == (image.Point{}) {
		w, _ := n.Attr("width")
		h, _ := n.Attr("height")
		shape.X, _ = strconv.Atoi(w)
		shape.Y, _ = strconv.Atoi(h)
	}
	style := ""
	if shape.X > 0 && shape.Y > 0 {
		style = fmt.Sprintf("--nt-shape:%d/%d;", min(shape.X, maxShape), min(shape.Y, maxShape))
	}
	attrs := make([]*Attr, 0, len(n.attrs)+2)
	sized, styled := false, style == ""
	for _, a := range n.attrs {
		switch a.Name {
		case "width":
			sized = true
		case "style":
			a, styled = &Attr{a.Name, style + a.Value}, true
		}
		attrs = append(attrs, a)
	}
	if !sized {
		attrs = append(attrs, &Attr{"width", videoWidth})
	}
	if !styled {
		attrs = append(attrs, &Attr{"style", style})
	}
	return attrs
}
