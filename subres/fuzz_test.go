// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package subres

import (
	"context"
	"errors"
	"strings"
	"testing"

	"nimbleterminal.dev/nthtml/document"
)

// CountRules is the loader's estimate of what nthtml will charge against
// Limits.Rules. Under-counting lets a stylesheet through that then fails the
// whole frame, so: if nthtml can lay the sheet out at all, it must also do
// so within CountRules' figure.
func FuzzCountRules(f *testing.F) {
	for _, css := range []string{
		"p{color:red} h1,h2 , h3{margin:0}",
		"@media\n\t(min-width: 1px){a{color:red} b{color:blue}}",
		"@supports (display:grid){a{}} b{}",
		"a[title=\"x,y\"]{} b:not(.c,.d){} /* , } */ e{}",
		"@media x}y {\na{} b{} c{}\n}\np{}",
		"@font-face{src:url(x)} a{} @media a}b{c{}d{}e{}}",
		"a{content:\"\\n\"} b{} c{}",
		"\uFEFF@charset \"x\"; @import url(a.css); a{}",
		"a{b:c}}}{{d,e{}",
	} {
		f.Add(css)
	}
	ctx := context.Background()
	f.Fuzz(func(t *testing.T, css string) {
		n := CountRules(css)
		if n < 0 || n > document.MaxLimits.Rules+1 {
			t.Fatalf("CountRules = %d for %d bytes", n, len(css))
		}
		if len(css) > 4096 || strings.ContainsAny(css, "<\x00") {
			return // would leave the <style> element; the count above still ran
		}
		doc := "<style>" + css + "</style><p>x</p>"
		unlimited := document.DefaultLimits
		unlimited.Rules = 1 << 20
		if _, err := document.Parse(ctx, strings.NewReader(doc), unlimited); err != nil {
			return // nthtml refuses it for another reason
		}
		limited := document.DefaultLimits
		limited.Rules = max(n, 1) // zero means nthtml's default
		if _, err := document.Parse(ctx, strings.NewReader(doc), limited); errors.Is(err, document.ErrLimit) {
			t.Fatalf("CountRules = %d under-counts: %v\n%q", n, err, css)
		}
	})
}

// Imports must keep statement ranges inside the sheet. When neither scanner
// has to unescape or skip a comment, every URL nthtml accepts appears, in
// order, among the loader's URLs.
func FuzzImports(f *testing.F) {
	f.Add(`@charset "utf-8";@import url(a.css);p{}`)
	f.Add("\uFEFF@charset \"utf-8\";\n@import url(\"a.css\");\n@import \"b.css\" screen;\n@import url(c.css) layer(base);\n.x{}")
	f.Add(`@import url(a.css); @import "late.css";`)
	f.Add(`@import0;@import"0";`)
	f.Add(`@import" 0";`)
	f.Add(`@import url(")");`)
	f.Add(`@import url("00)")00000000"0";`)
	f.Add(`@ import url(0);`)
	f.Add(`@import"0"[;`)
	f.Add(`@ChArset[;@import url(0);`)
	f.Add(`@import[;@import"0";`)
	f.Fuzz(func(t *testing.T, css string) {
		if len(css) > 32<<10 {
			return
		}
		stmts, rest := Imports(css)
		sheet := strings.TrimPrefix(css, "\uFEFF")
		if rest != "" && !strings.HasSuffix(sheet, rest) {
			t.Fatalf("rest %q is not a suffix of the sheet", rest)
		}
		prev := 0
		for i, im := range stmts {
			start, end := im.Range()
			if start < prev || end < start || end > len(sheet) {
				t.Fatalf("import %d range %d:%d sheet %d", i, start, end, len(sheet))
			}
			if !strings.Contains(strings.ToLower(sheet[start:end]), "@import") {
				t.Fatalf("import %d range %q", i, sheet[start:end])
			}
			prev = end
		}
		scanned, _, err := document.ScanCSSImports(css)
		if err != nil {
			t.Fatalf("ScanCSSImports: %v", err)
		}
		if strings.Contains(css, `\`) || strings.Contains(css, "/*") {
			return
		}
		got := make([]string, 0, len(stmts))
		for _, im := range stmts {
			if url := strings.TrimSpace(im.URL); url != "" {
				got = append(got, url)
			}
		}
		// nthtml rejects a bad prelude and stops. The loader may still have
		// recorded an earlier URL, so nthtml's list is the one that must
		// appear, in order, among the loader's URLs.
		i := 0
		for _, im := range scanned {
			for i < len(got) && got[i] != im.URL {
				i++
			}
			if i == len(got) {
				t.Fatalf("nthtml URL %q missing from %q\n%q", im.URL, got, css)
			}
			i++
		}
	})
}

// A relative url() is rewritten once. A second pass must leave the absolute
// result alone, and an unusable sheet URL must not touch the text.
func FuzzAbsolutize(f *testing.F) {
	f.Add(`a{background:url(arrow.png)}`)
	f.Add(`/* url(x.png) */ a{content:"url(y.png)"; background:url( "a b.png" )}`)
	f.Add(`a{background:url(data:image/png;base64,AA)} a{background:url(https://x.test/a.png)}`)
	f.Fuzz(func(t *testing.T, css string) {
		if len(css) > 32<<10 {
			return
		}
		const sheet = "https://cdn.test/css/t.css"
		once := Absolutize(css, sheet)
		if twice := Absolutize(once, sheet); once != twice {
			t.Fatalf("not idempotent\nonce %q\ntwice %q", once, twice)
		}
		if got := Absolutize(css, "not a url"); got != css {
			t.Fatalf("bad base rewrote %q to %q", css, got)
		}
	})
}
