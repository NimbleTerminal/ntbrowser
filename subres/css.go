// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

// Package subres loads a page's subresources (stylesheets, images, CSS
// backgrounds) for ntbrowser. This file holds the CSS text tools: a rule
// counter backed by nthtml, the @import scanner and the url() absolutizer.
// The latter two share a tokenizer for comments, strings and parentheses.
package subres

import (
	"net/url"
	"strings"

	"nimbleterminal.dev/nthtml/document"
)

// Import is one leading @import statement of a stylesheet.
type Import struct {
	URL         string // as written, unresolved
	Media       string // condition after the URL, trimmed; "" when none
	Unsupported bool   // layer()/layer/supports() present: fail closed (decision 17)
	start, end  int    // byte range of the statement in the sheet, end exclusive (after ';')
}

// Range reports the statement's byte range in the sheet it was scanned from.
func (im Import) Range() (start, end int) { return im.start, im.end }

type scanner struct {
	s string
	i int
}

func isCSSSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }

// skipTrivia advances over whitespace and comments.
func (sc *scanner) skipTrivia() {
	for sc.i < len(sc.s) {
		switch {
		case isCSSSpace(sc.s[sc.i]):
			sc.i++
		case strings.HasPrefix(sc.s[sc.i:], "/*"):
			end := strings.Index(sc.s[sc.i+2:], "*/")
			if end < 0 {
				sc.i = len(sc.s)
				return
			}
			sc.i += 2 + end + 2
		default:
			return
		}
	}
}

// skipString advances past a quoted string starting at sc.i (a quote char).
func (sc *scanner) skipString() {
	q := sc.s[sc.i]
	sc.i++
	for sc.i < len(sc.s) {
		c := sc.s[sc.i]
		if c == '\\' && sc.i+1 < len(sc.s) {
			sc.i += 2
			continue
		}
		sc.i++
		if c == q {
			return // like nthtml's scanner, a string runs to its closing quote, newlines included
		}
	}
}

// next returns the index of the next top-level occurrence of one of the
// stop bytes, skipping comments, strings and parenthesised groups, or -1.
func (sc *scanner) next(stops string) int {
	depth := 0
	for sc.i < len(sc.s) {
		c := sc.s[sc.i]
		switch {
		case c == '"' || c == '\'':
			sc.skipString()
			continue
		case strings.HasPrefix(sc.s[sc.i:], "/*"):
			sc.skipTrivia()
			continue
		case c == '(' || c == '[':
			depth++
		case c == ')' || c == ']':
			if depth > 0 {
				depth--
			}
		case depth == 0 && strings.IndexByte(stops, c) >= 0:
			return sc.i
		}
		sc.i++
	}
	return -1
}

// CountRules uses nthtml's bounded parser, including nesting, layers and
// @supports. A parser limit failure exceeds every supported loader rule budget,
// so the sheet is rejected before it can fail a whole frame during rendering.
func CountRules(css string) int {
	n, err := document.CSSRuleCount(css)
	if err != nil {
		return document.MaxLimits.Rules + 1
	}
	return n
}

// Imports returns the sheet's leading @import statements (after an optional
// BOM, @charset and @layer statements) and the text from the first other
// construct on.
func Imports(css string) (stmts []Import, rest string) {
	s := strings.TrimPrefix(css, "\uFEFF")
	sc := &scanner{s: s}
	restStart := 0
	for {
		sc.skipTrivia()
		if sc.i >= len(s) {
			return stmts, ""
		}
		start := sc.i
		if s[start] != '@' {
			break
		}
		idx := sc.next("{;")
		if idx < 0 || s[idx] == '{' {
			break
		}
		stmt := strings.TrimSpace(s[start:idx])
		lower := strings.ToLower(stmt)
		switch {
		case strings.HasPrefix(lower, "@charset"), strings.HasPrefix(lower, "@layer"):
			sc.i = idx + 1
			restStart = sc.i
			continue
		case strings.HasPrefix(lower, "@import"):
			im := parseImport(strings.TrimSpace(stmt[len("@import"):]))
			im.start, im.end = start, idx+1
			stmts = append(stmts, im)
			sc.i = idx + 1
			restStart = sc.i
			continue
		}
		break
	}
	// rest begins at the first non-import construct, trivia trimmed
	sc2 := &scanner{s: s, i: restStart}
	sc2.skipTrivia()
	return stmts, s[sc2.i:]
}

func parseImport(arg string) Import {
	var im Import
	var after string
	switch {
	case strings.HasPrefix(strings.ToLower(arg), "url("):
		end := urlTokenEnd(arg)
		if end < 0 {
			return Import{Unsupported: true}
		}
		im.URL = unquote(strings.TrimSpace(arg[4 : end-1]))
		after = arg[end:]
	case arg != "" && (arg[0] == '"' || arg[0] == '\''):
		end := strings.IndexByte(arg[1:], arg[0])
		if end < 0 {
			return Import{Unsupported: true}
		}
		im.URL = arg[1 : 1+end]
		after = arg[2+end:]
	default:
		return Import{Unsupported: true}
	}
	after = strings.TrimSpace(after)
	lower := strings.ToLower(after)
	if strings.HasPrefix(lower, "layer") || strings.Contains(lower, "supports(") {
		im.Unsupported = true
		return im
	}
	im.Media = after
	return im
}

// urlTokenEnd returns the index just after the closing ')' of a url() token
// at the start of s, or -1. A ')' inside quotes does not close the token.
func urlTokenEnd(s string) int {
	if len(s) < 4 || !strings.EqualFold(s[:4], "url(") {
		return -1
	}
	var quote byte
	depth := 1
	for i := 4; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '/' && i+1 < len(s) && s[i+1] == '*' {
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return -1
			}
			i += 2 + end + 1
			continue
		}
		if c == '\\' && i+1 < len(s) {
			i++
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}

// Absolutize rewrites every relative url() reference outside comments and
// strings against sheetURL, so nthtml's background keys (the url() text as
// written) are fetchable and unambiguous. data:, absolute and fragment
// references are left alone; an unparsable sheetURL returns css unchanged.
func Absolutize(css, sheetURL string) string {
	base, err := url.Parse(sheetURL)
	if err != nil || base.Scheme == "" {
		return css
	}
	var b strings.Builder
	sc := &scanner{s: css}
	last := 0
	for sc.i < len(css) {
		c := css[sc.i]
		switch {
		case c == '"' || c == '\'':
			sc.skipString()
			continue
		case strings.HasPrefix(css[sc.i:], "/*"):
			sc.skipTrivia()
			continue
		case len(css)-sc.i >= 4 && strings.EqualFold(css[sc.i:sc.i+4], "url("):
			open := sc.i + 4
			end := strings.IndexByte(css[open:], ')')
			if end < 0 {
				sc.i = len(css)
				continue
			}
			raw := strings.TrimSpace(css[open : open+end])
			ref := unquote(raw)
			if resolved, ok := resolveRef(base, ref); ok {
				b.WriteString(css[last:sc.i])
				b.WriteString(`url("`)
				b.WriteString(resolved)
				b.WriteString(`")`)
				last = open + end + 1
			}
			sc.i = open + end + 1
			continue
		}
		sc.i++
	}
	if last == 0 {
		return css
	}
	b.WriteString(css[last:])
	return b.String()
}

func resolveRef(base *url.URL, ref string) (string, bool) {
	if ref == "" || strings.HasPrefix(ref, "#") || strings.ContainsAny(ref, "\n\r\"'") {
		return "", false
	}
	if strings.HasPrefix(strings.ToLower(ref), "data:") {
		return "", false
	}
	u, err := url.Parse(ref)
	if err != nil || u.Scheme != "" {
		return "", false
	}
	return base.ResolveReference(u).String(), true
}
