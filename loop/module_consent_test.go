// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"nimbleterminal.dev/ntbrowser/profile"
)

// A page that may run any site's scripts runs another site's module only if
// that site lets the page read it, however the page asks for it.
func TestModuleFromAnotherOriginNeedsCORS(t *testing.T) {
	const site = "http://page.test"
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if rest, ok := strings.CutPrefix(path, "/all"); ok {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			path = rest
		} else if rest, ok := strings.CutPrefix(path, "/page"); ok {
			w.Header().Set("Access-Control-Allow-Origin", site)
			path = rest
		}
		w.Header().Set("Content-Type", "text/javascript")
		switch path {
		case "/m.mjs":
			fmt.Fprint(w, `console.log("ran"); export default "data"`)
		case "/importer.mjs": // consents itself, but what it imports doesn't
			fmt.Fprint(w, `import "/m.mjs"; console.log("ran")`)
		case "/data.json":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `"data"`)
		}
	}))
	defer other.Close()
	p := externalProfile
	p.ScriptSources = profile.ScriptSourcesAny
	p.DynamicCode = profile.DynamicOn
	for _, tc := range []struct{ name, body, granted, refused string }{
		{"src", `<script type="module" id="m" src="FILE"></script>`, "ran load END", "error END"},
		{"async src", `<script type="module" async id="m" src="FILE"></script>`, "ran load END", "error END"},
		{"inserted", `<script>{ const s = document.createElement("script"); s.id = "m"; s.type = "module"; s.src = "FILE"; document.body.append(s) }</script>`, "ran load END", "error END"},
		{"import", `<script type="module">import d from "FILE"; console.log(d)</script>`, "ran data END", "END"},
		{"export from", `<script type="module">export * from "FILE"</script>`, "ran END", "END"},
		{"import()", `<script>import("FILE").then(m => console.log(m.default), e => console.log(e.name))</script>`, "ran data END", "TypeError END"},
		{"JSON", `<script type="module">import d from "JSON" with { type: "json" }; console.log(d)</script>`, "data END", "END"},
	} {
		for consent, granted := range map[string]bool{"": false, "/page": true, "/all": true} {
			t.Run(tc.name+consent, func(t *testing.T) {
				l, sink, f := scriptTestLoop(t, p, site)
				body := strings.NewReplacer("FILE", other.URL+consent+"/m.mjs", "JSON", other.URL+consent+"/data.json").Replace(tc.body)
				l.LoadPage(`<!doctype html><body><script>for (const type of ["load", "error"]) document.addEventListener(type, e => e.target.id === "m" && console.log(type), true)</script>`+watchEnd+body, site+"/", f)
				want := tc.refused
				if granted {
					want = tc.granted
				}
				lines, all := logsUntil(t, sink, "END")
				if got := strings.Join(lines, " "); got != want {
					t.Errorf("%q, want %q:\n%s", got, want, strings.Join(all, "\n"))
				}
				if !granted && !strings.Contains(strings.Join(all, "\n"), "CORS consent") {
					t.Errorf("the console doesn't say why:\n%s", strings.Join(all, "\n"))
				}
			})
		}
	}
	t.Run("imported by a module with consent", func(t *testing.T) {
		l, sink, f := scriptTestLoop(t, p, site)
		l.LoadPage(`<!doctype html><body>`+watchEnd+`<script type="module" src="`+other.URL+`/all/importer.mjs"></script>`, site+"/", f)
		if lines, all := logsUntil(t, sink, "END"); len(lines) != 1 {
			t.Errorf("a module ran without consent:\n%s", strings.Join(all, "\n"))
		}
	})
}

// Why a module could not be fetched may tell of another site: whether an
// address exists, or where it leads. Page script learns only that it failed,
// and the console says the rest. What is wrong with code that did arrive is
// the page's to know.
func TestFailedImportSaysNoMoreThanThat(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		switch r.URL.Path {
		case "/moved.mjs":
			http.Redirect(w, r, "http://third.test/secret", http.StatusFound)
		case "/importer.mjs":
			fmt.Fprint(w, `import "/gone.mjs"`)
		case "/broken.mjs":
			fmt.Fprint(w, `let = = 3`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	for _, tc := range []struct{ path, page, console string }{
		{"/moved.mjs", "failed to fetch", "third.test/secret"},
		{"/gone.mjs", "failed to fetch", "404"},
		{"/importer.mjs", "failed to fetch", "404"},
		{"/broken.mjs", "Unexpected token", ""},
	} {
		l, sink, f := scriptTestLoop(t, externalProfile, server.URL)
		// Twice: the second time the failure is remembered.
		l.LoadPage(`<!doctype html><body><script>(async () => {
			for (const i of [1, 2]) await import("`+tc.path+`").catch(e => console.log(e.message));
			console.log("END") })()</script>`, server.URL+"/", f)
		lines, all := logsUntil(t, sink, "END")
		want := tc.page
		if want == "failed to fetch" {
			want += " " + server.URL + tc.path
		}
		if len(lines) != 3 || !strings.Contains(lines[0], want) || lines[1] != lines[0] {
			t.Errorf("%s: the page saw %q, want %q twice", tc.path, lines, want)
		}
		if want != tc.page && lines[0] != want {
			t.Errorf("%s: the page saw %q, want only %q", tc.path, lines[0], want)
		}
		if !strings.Contains(strings.Join(all, "\n"), tc.console) {
			t.Errorf("%s: the console doesn't say %q:\n%s", tc.path, tc.console, strings.Join(all, "\n"))
		}
	}
}
