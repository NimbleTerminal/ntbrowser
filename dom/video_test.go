// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package dom

import (
	"context"
	"fmt"
	"image"
	"maps"
	"slices"
	"strings"
	"testing"

	"nimbleterminal.dev/nthtml/document"
)

// A video's shape is for the layout alone: neither script nor the markup that
// the renderer gets has it, and it costs the page nothing.
func TestVideoShapeIsNotInTheDocument(t *testing.T) {
	const page = `<html><head><title>x</title></head><body><video id="v" style="color:red"></video><video id="w" width="640" height="480"></video></body></html>`
	tree, err := Parse(strings.NewReader(page), DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	v, plain, bytes := tree.ByID("v"), tree.Serialize(), tree.Bytes()
	tree.AllowVideos()
	inner := tree.InnerHTML(v.Parent())
	tree.ClearDirty()
	for _, c := range []struct {
		size  image.Point
		exact bool
		dirty bool
		want  image.Point
	}{
		{image.Pt(320, 240), false, true, image.Pt(320, 240)}, {image.Pt(320, 240), true, true, image.Pt(320, 240)},
		{image.Pt(640, 480), true, true, image.Pt(640, 480)}, {image.Pt(640, 480), true, false, image.Pt(640, 480)},
		{image.Pt(0, 480), true, false, image.Pt(640, 480)}, {image.Pt(640, -1), true, false, image.Pt(640, 480)},
		{image.Pt(100000, 1), true, true, image.Pt(document.MaxReplacedSize, 1)}, {image.Pt(200000, 1), true, false, image.Pt(document.MaxReplacedSize, 1)},
	} {
		tree.SetVideoShape(v, c.size, c.exact)
		if size, exact := v.VideoShape(); tree.Dirty() != c.dirty || size != c.want || exact != c.exact {
			t.Errorf("%v: dirty %v, %v, exact %v", c.size, tree.Dirty(), size, exact)
		}
		tree.ClearDirty()
	}
	for _, on := range []bool{true, true, false, false} {
		was := v.VideoShown()
		if tree.SetVideoShown(v, on); tree.Dirty() != (on != was) || v.VideoShown() != on {
			t.Errorf("shown %v after %v: dirty %v", on, was, tree.Dirty())
		}
		tree.ClearDirty()
	}
	if out := tree.Serialize(); out != plain || tree.InnerHTML(v.Parent()) != inner || tree.Bytes() != bytes {
		t.Errorf("%d bytes, not %d: %s", tree.Bytes(), bytes, out)
	}
	p, _ := tree.NewElement("p")
	tree.SetVideoShape(p, image.Pt(4, 3), true)
	tree.SetVideoShown(p, true)
	tree.SetVideoShape(nil, image.Pt(4, 3), true)
	tree.SetVideoShown(nil, true)
	if size, _ := p.VideoShape(); size != (image.Point{}) || p.VideoShown() {
		t.Error("a paragraph has a shape")
	}
	tree.ClearDirty()
	for _, dirty := range []bool{true, false} {
		tree.ForgetVideoShape(v)
		if size, exact := v.VideoShape(); tree.Dirty() != dirty || exact || size != (image.Point{}) {
			t.Errorf("forgotten: dirty %v, %v", tree.Dirty(), size)
		}
		tree.ClearDirty()
	}
}

// Whatever ids a page gives, each video's content comes to that video.
func TestVideosAreKnownByTheIDsWritten(t *testing.T) {
	const video = `<video src="a.mp4"></video>`
	for name, c := range map[string]struct {
		page string
		ids  []string // set by script, for the videos in turn
	}{
		"none":              {video + video, nil},
		"same":              {video + video + video, []string{"v", "v", "v"}},
		"of a paragraph":    {`<p id=v>x</p>` + video + video, []string{"v", "w"}},
		"of a later canvas": {video + `<canvas id=v width=9 height=9></canvas>`, []string{"v"}},
		"of a script":       {`<script id=v></script>` + video + video, []string{"v", "v"}},
		"synthetic":         {video + video + video, []string{"nt-h-7", "nt-h-6", "nt-h-5"}},
		"alike once parsed": {strings.Repeat(video, 9), []string{
			"a\x00", "a\ufffd", "a\xff", "b\r", "b\n", "b\r\n", " c ", "c", "c&amp;"}},
		"bytes in the page": {"<video id=a\x00></video><video id=a\xff></video><video id=\"a\ufffd\"></video>", nil},
		"markup":            {video + video, []string{`"><video id="w`, "w"}},
		"nested":            {`<table><tr><td>` + video + `</table><details open>` + video + `</details>`, []string{"v", "v"}},
	} {
		t.Run(name, func(t *testing.T) {
			tree, err := Parse(strings.NewReader(c.page), DefaultLimits)
			if err != nil {
				t.Fatal(err)
			}
			tree.AllowVideos()
			var videos []*Node
			Walk(tree.Root(), func(n *Node) {
				if n.Tag() == "video" {
					videos = append(videos, n)
				}
			})
			for i, id := range c.ids {
				if err := tree.SetAttr(videos[i], "id", id); err != nil {
					t.Fatal(err)
				}
			}
			doc, err := document.Parse(context.Background(), strings.NewReader(tree.Serialize()), document.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			byID, anchor := tree.Videos(), tree.Anchors()
			if len(byID) != len(videos) {
				t.Fatalf("%d of %d videos: %v", len(byID), len(videos), byID)
			}
			// Each gets a size of its own, by which its box is known again.
			contents := map[string]document.ReplacedContent{}
			for i, n := range videos {
				if byID[anchor(n)] != n {
					t.Errorf("video %d is not known as %q", i, anchor(n))
				}
				contents[anchor(n)] = document.ReplacedContent{Size: image.Pt(20+i, 10)}
			}
			res, err := doc.Render(context.Background(), document.Options{Width: 4000, NoImage: true, Replaced: contents})
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Replaced) != len(videos) {
				t.Fatalf("%d boxes of %d", len(res.Replaced), len(videos))
			}
			for i, b := range res.Replaced { // in paint order, which is the document's here
				if byID[b.ID] != videos[i] || b.Bounds.Dx() != 20+i {
					t.Errorf("box %d, %v wide, is of %q", i, b.Bounds.Dx(), b.ID)
				}
			}
		})
	}
}

func TestPosters(t *testing.T) {
	tree, err := Parse(strings.NewReader(`<video id=a poster="a.png">no</video><img src="b.png" poster="no.png"><video id=c poster=" "></video><video id=d poster="b.png" tabindex=0><source src=d.mp4></video><p id=e poster="no.png">`), DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(tree.ImageSources(), ","); got != "a.png,b.png" {
		t.Errorf("sources %q", got)
	}
	videos := func() string {
		tree.Serialize()
		return strings.Join(slices.Sorted(maps.Keys(tree.Videos())), ",")
	}
	if got := videos(); got != "a,d" || tree.VideosAllowed() || Playable(tree.ByID("d")) {
		t.Errorf("without the gate: %s", got)
	}
	tree.AllowVideos()
	if got := videos(); got != "a,c,d" || !tree.VideosAllowed() || !Playable(tree.ByID("d")) || Playable(tree.ByID("a")) || Playable(tree.ByID("e")) {
		t.Errorf("with the gate: %s", got)
	}
}

func TestVideosOnlyWithTheGate(t *testing.T) {
	tree, err := Parse(strings.NewReader(`<video id=v src="a.mp4">no</video><svg><video id=w></video></svg><video>no</video>`), DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if out := tree.Serialize(); len(tree.Videos()) != 0 || strings.Contains(out, syntheticPrefix) {
		t.Errorf("%v in %s", tree.Videos(), out)
	}
	tree.AllowVideos()
	tree.Serialize()
	got := tree.Videos()
	if len(got) != 2 || got["v"] == nil {
		t.Errorf("%v", got)
	}
	for id, n := range got { // the one without a source has an id as well
		if id == "" || n != tree.ByID("v") && id != syntheticID(n.ID()) {
			t.Errorf("%q", id)
		}
	}
	tree.Detach(tree.ByID("v"))
	if tree.Serialize(); len(tree.Videos()) != 1 {
		t.Errorf("%v after one was removed", fmt.Sprint(tree.Videos()))
	}
}
