// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package subres

import (
	"os"
	"strings"
	"testing"
)

func BenchmarkStylesheetAdmission(b *testing.B) {
	hn, err := os.ReadFile("testdata/hn.css")
	if err != nil {
		b.Fatal(err)
	}
	sheet := string(hn)
	var urls strings.Builder
	for i := range 40 {
		urls.WriteString("a{background:url(img/")
		urls.WriteString(strings.Repeat("x", i%7))
		urls.WriteString(".png)}")
	}
	many := urls.String()
	b.Run("rules", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if n := CountRules(sheet); n < 1 {
				b.Fatal(n)
			}
		}
	})
	b.Run("imports", func(b *testing.B) {
		css, err := os.ReadFile("testdata/imports.css")
		if err != nil {
			b.Fatal(err)
		}
		text := string(css)
		b.ReportAllocs()
		for b.Loop() {
			stmts, _ := Imports(text)
			if len(stmts) == 0 {
				b.Fatal("no imports")
			}
		}
	})
	b.Run("absolutize", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if Absolutize(many, "https://cdn.test/css/t.css") == many {
				b.Fatal("nothing rewritten")
			}
		}
	})
}
