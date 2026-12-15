// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package dom

import (
	"context"
	"errors"
	"strings"
	"testing"

	"nimbleterminal.dev/nthtml/document"
)

// Whatever the page, a tree inside dom.Limits serializes to at most its
// accounted bytes and to HTML nthtml's parser accepts.
func FuzzParseSerializeRoundTrip(f *testing.F) {
	f.Add("<p>x</p>")
	f.Add("<a href='/x'>y</a><ul><li>z")
	f.Add("<style>a</b</style>")
	f.Add("<p>a\xff\x00b</p>")
	f.Add("<link rel=stylesheet href=a.css media=print><noscript><p>x</p></noscript>")
	f.Fuzz(func(t *testing.T, html string) {
		tr, err := Parse(strings.NewReader(html), Limits{})
		if err != nil {
			return
		}
		out := tr.Serialize()
		if len(out) > tr.Bytes() {
			t.Fatalf("serialized %d > accounted %d", len(out), tr.Bytes())
		}
		if err := tr.SetStyle("a.css", "p{color:red}"); err == nil {
			if styled := tr.Serialize(); len(styled) > tr.Bytes() {
				t.Fatalf("with an injected sheet: serialized %d > accounted %d", len(styled), tr.Bytes())
			}
		}
		if _, err := document.Parse(context.Background(), strings.NewReader(out), document.DefaultLimits); err != nil && !errors.Is(err, document.ErrLimit) {
			t.Fatalf("nthtml rejects within-budget output: %v", err)
		}
	})
}

// A selected image URL is one the element already carried: src, or a
// candidate copied out of srcset. Selection never invents a URL.
func FuzzImageSource(f *testing.F) {
	f.Add("large", "small 384w, medium 640w, large 1200w", "(max-width: 768px) 100vw, 546px", 1200, 1.0)
	f.Add("one", "two 2x", "", 320, 2.0)
	f.Add("", "only 1x", "100vw", 0, 1.0)
	f.Fuzz(func(t *testing.T, src, srcset, sizes string, width int, scale float64) {
		if len(src) > 2048 || len(srcset) > 4096 || len(sizes) > 2048 {
			return
		}
		tree, err := Parse(strings.NewReader(`<img id=i>`), Limits{})
		if err != nil {
			t.Fatal(err)
		}
		n := tree.ByID("i")
		if tree.SetAttr(n, "src", src) != nil || tree.SetAttr(n, "srcset", srcset) != nil || tree.SetAttr(n, "sizes", sizes) != nil {
			return
		}
		tree.SetImageViewport(width, scale)
		got, ok := tree.ImageSource(n)
		storedSrc, _ := n.Attr("src")
		storedSet, _ := n.Attr("srcset")
		if !ok && got != "" {
			t.Fatalf("empty selection returned %q", got)
		}
		if got != "" && got != storedSrc && !strings.Contains(storedSet, got) {
			t.Fatalf("selected %q from src=%q srcset=%q", got, storedSrc, storedSet)
		}
	})
}
