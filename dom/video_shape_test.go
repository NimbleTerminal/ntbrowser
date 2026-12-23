// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package dom

import (
	"strings"
	"testing"
)

// A video's default size is for the renderer alone.
func TestVideoShapeIsNotInTheDocument(t *testing.T) {
	const page = `<html><head><title>x</title></head><body><video id="v" style="color:red"></video><video id="w" width="640" height="480"></video></body></html>`
	plain, _ := Parse(strings.NewReader(page), DefaultLimits)
	tree, err := Parse(strings.NewReader(page), DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if tree.SetVideoShape(tree.ByID("v"), 4, 3); tree.Serialize() != plain.Serialize() {
		t.Errorf("without the media gate: %s", tree.Serialize())
	}
	tree.AllowVideos()
	v, before := tree.ByID("v"), tree.InnerHTML(tree.ByID("v").Parent())
	tree.ClearDirty()
	for _, c := range []struct {
		w, h  int
		dirty bool
		want  string
	}{
		{640, 480, true, "640/480"}, {640, 480, false, "640/480"},
		{0, 480, false, "640/480"}, {640, -1, false, "640/480"},
		{100000, 1, true, "9999/1"},
	} {
		tree.SetVideoShape(v, c.w, c.h)
		if tree.Dirty() != c.dirty {
			t.Errorf("%dx%d: dirty %v", c.w, c.h, tree.Dirty())
		}
		tree.ClearDirty()
		if out := tree.Serialize(); !strings.Contains(out, "--nt-shape:"+c.want+";color:red") || strings.Count(out, ":where(video)") != 1 {
			t.Errorf("%dx%d: %s", c.w, c.h, out)
		}
	}
	if style, _ := v.Attr("style"); style != "color:red" || tree.InnerHTML(v.Parent()) != before {
		t.Errorf("a script sees it: %q %s", style, tree.InnerHTML(v.Parent()))
	}
	if _, ok := v.Attr("width"); ok {
		t.Error("a script sees a width")
	}
}

func TestVideoShapeIsPaidFor(t *testing.T) {
	tree, err := Parse(strings.NewReader("<html><head></head><body></body></html>"), DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	tree.AllowVideos()
	n, err := tree.NewElement("video")
	if err != nil {
		t.Fatal(err)
	}
	if err := tree.Append(tree.Body(), n); err != nil {
		t.Fatal(err)
	}
	tree.SetVideoShape(n, 9999, 9999)
	if out := tree.Serialize(); len(out) > tree.Bytes() {
		t.Errorf("%d bytes for the renderer, %d charged: %s", len(out), tree.Bytes(), out)
	}
}
