// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package dom

import (
	"strings"
	"testing"
)

func BenchmarkImageSource(b *testing.B) {
	var html strings.Builder
	html.WriteString(`<img id=hero src="fallback" sizes="(max-width: 768px) 100vw, 546px" srcset="`)
	for i := 1; i <= 8; i++ {
		if i > 1 {
			html.WriteString(", ")
		}
		html.WriteString("img/")
		html.WriteString(strings.Repeat("n", i))
		html.WriteString(".png ")
		html.WriteString(strings.Repeat("1", i))
		html.WriteString("w")
	}
	html.WriteString(`">`)
	tree, err := Parse(strings.NewReader(html.String()), Limits{})
	if err != nil {
		b.Fatal(err)
	}
	n := tree.ByID("hero")
	b.ReportAllocs()
	width := 400
	for b.Loop() {
		width = 1600 - width
		tree.SetImageViewport(width, 2)
		if src, ok := tree.ImageSource(n); !ok || src == "" || src == "fallback" {
			b.Fatalf("source %q ok=%v", src, ok)
		}
	}
}
