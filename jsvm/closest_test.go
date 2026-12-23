// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import "testing"

func TestClosest(t *testing.T) {
	s, _, _ := formSandbox(t, `<section class=outer id=a><div class="mid x" id=b><p id=c><b id=d>t</b></p></div></section>`)
	defer s.Close()
	for src, want := range map[string]string{
		`$("d").closest("b").id`:             "d", // itself
		`$("d").closest(".x").id`:            "b",
		`$("d").closest("section, .mid").id`: "b", // the nearest, whatever the list's order
		`$("d").closest("section > div").id`: "b",
		`$("d").closest("article")`:          "null",
		`fails(() => $("d").closest("b["))`:  "SyntaxError",
		`fails(() => $("d").closest())`:      "TypeError",
		`(() => { const o = document.createElement("div"), i = document.createElement("i"); o.id = "o"; o.appendChild(i); return i.closest("div").id })()`: "o",
	} {
		if got := evalString(t, s, helpers+src+`)()`); got != want {
			t.Errorf("%s = %q, want %q", src, got, want)
		}
	}
}

func TestContains(t *testing.T) {
	s, _, _ := formSandbox(t, `<div id=a><p id=b>text</p></div><div id=c></div>`)
	defer s.Close()
	for src, want := range map[string]string{
		`$("a").contains($("a"))`:                        "true",
		`$("a").contains($("b"))`:                        "true",
		`$("a").contains($("b").firstChild)`:             "true",
		`$("b").contains($("a"))`:                        "false",
		`$("a").contains($("c"))`:                        "false",
		`$("a").contains(null)`:                          "false",
		`$("a").contains(undefined)`:                     "false",
		`document.contains($("b"))`:                      "true",
		`document.contains(document)`:                    "true",
		`document.contains(document.createElement("p"))`: "false",
		`fails(() => $("a").contains({}))`:               "TypeError",
		`fails(() => $("a").contains("b"))`:              "TypeError",
	} {
		if got := evalString(t, s, helpers+src+`)()`); got != want {
			t.Errorf("%s = %q, want %q", src, got, want)
		}
	}
}

// helpers opens an arrow function whose value is the expression after it.
const helpers = `(($ = id => document.getElementById(id), fails = f => { try { f(); return "ok" } catch (e) { return e.name } }) => `
