// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"context"
	"image/color"
	"strings"
	"testing"

	"nimbleterminal.dev/nthtml"
)

func TestMathMLRendering(t *testing.T) {
	const page = `<p>Area <math><msup><mi>x</mi><mn>2</mn></msup></math></p>
		<math display="block" style="font-size:32px"><semantics><mfrac>
		<mn mathcolor="#ff0000">12</mn><mn mathcolor="#0000ff">34</mn>
		</mfrac><annotation encoding="application/x-tex">hidden-source</annotation></semantics></math>`
	for _, mode := range []string{"css", "chunked"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			sink := make(chanSink, 64)
			l := New(ctx, Config{Width: 400, Chunked: mode == "chunked"}, sink)
			l.SetViewport(nthtml.PaintViewport{Cols: 40, Rows: 24, CellWidth: 10, CellHeight: 20})
			go l.Run()
			l.LoadPage(page, "https://example.test/math", nil)
			f := nextFrame(t, sink)
			img := f.Result.Image
			wantFraction := "12/34"
			if mode == "css" {
				if f.Painted == nil {
					t.Fatal("missing painted CSS viewport")
				}
				img = f.Painted.Image
				wantFraction = "─"
			}
			if img == nil {
				t.Fatal("missing raster")
			}
			num := colorBounds(img, color.RGBA{R: 255, A: 255})
			den := colorBounds(img, color.RGBA{B: 255, A: 255})
			if num.Empty() || den.Empty() || num.Max.Y > den.Min.Y || num.Min.X >= den.Max.X || den.Min.X >= num.Max.X {
				t.Errorf("fraction should stack numerator %v over denominator %v", num, den)
			}
			text, err := f.Result.TTY(ctx, 60)
			if err != nil || !strings.Contains(text, "x²") || !strings.Contains(text, wantFraction) || strings.Contains(text, "hidden-source") {
				t.Errorf("TTY math: %q, err %v", text, err)
			}
		})
	}
}
