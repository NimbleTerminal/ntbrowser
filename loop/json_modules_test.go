// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"nimbleterminal.dev/ntbrowser/profile"
)

const watchEnd = `<script>window.addEventListener("load", () => setTimeout(() => console.log("END"), 50))</script>`

func TestJSONModules(t *testing.T) {
	files := map[string]string{
		"/data.json":   `{"name":"alpha","__proto__":1}`,
		"/bad.json":    `{"name":`,
		"/app.mjs":     `export const name = "script"`,
		"/shared.mjs":  `import data from "./data.json" with { type: "json" }; data.seen = true; export { data }`,
		"/plain.mjs":   `import data from "./data.json"; console.log("must not run")`,
		"/json.mjs":    `import data from "./data.json" with { type: "json" }; console.log(data.name)`,
		"/through.mjs": `export { default as data } from "./data.json" with { type: "json" }`,
	}
	const data = `import data from "./data.json" with { type: "json" }; `
	for _, tc := range []struct {
		name, body string
		want       []string
		errors     string // part of the one error, if any
	}{
		{"value", `<script type="module">` + data + `console.log(data.name, Object.keys(data).length)</script>`, []string{"alpha 2", "END"}, ""},
		{"external importer", `<script type="module" src="/json.mjs"></script>`, []string{"alpha", "END"}, ""},
		{"reexport", `<script type="module">import { data } from "./through.mjs"; console.log(data.name)</script>`, []string{"alpha", "END"}, ""},
		{"one object for all", `<script type="module">import { data as first } from "./shared.mjs"; ` + data + `console.log(data === first, data.seen)</script>`, []string{"true true", "END"}, ""},
		{"page's JSON.parse is not used", `<script>JSON.parse = () => ({ name: "page" })</script><script type="module">` + data + `console.log(data.name)</script>`, []string{"alpha", "END"}, ""},
		{"invalid", `<script type="module">import data from "./bad.json" with { type: "json" }; console.log("must not run")</script>`, []string{"END"}, "not valid JSON"},
		{"script imported as json", `<script type="module">import data from "./app.mjs" with { type: "json" }; console.log("must not run")</script>`, []string{"END"}, "is not JSON"},
		{"json imported as script", `<script type="module" src="/plain.mjs"></script>`, []string{"END"}, "is not JavaScript"},
		{"named import", `<script type="module">import { name } from "./data.json" with { type: "json" }; console.log("must not run")</script>`, []string{"END"}, "name"},
		{"one URL, both types", `<script type="module" src="/plain.mjs"></script><script type="module" src="/json.mjs"></script>`, []string{"alpha", "END"}, "is not JavaScript"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := pageLogs(t, `<!doctype html><body>`+watchEnd+tc.body, files)
			wantLogs(t, logs, tc.want...)
			errs := strings.Join(errorLines(logs), "\n")
			if (errs != "") != (tc.errors != "") || !strings.Contains(errs, tc.errors) {
				t.Errorf("errors %q, want one with %q", errs, tc.errors)
			}
		})
	}
}

// A page that may run any site's scripts still cannot read any site's data.
func TestJSONModuleFromAnotherOriginNeedsCORS(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/shared.json" {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		}
		_, _ = w.Write([]byte(`"data"`))
	}))
	defer other.Close()
	p := externalProfile
	p.ScriptSources = profile.ScriptSourcesAny
	for path, want := range map[string]string{"/shared.json": "read data", "/private.json": "END"} {
		l, sink, f := scriptTestLoop(t, p, "http://page.test")
		l.LoadPage(`<!doctype html><body>`+watchEnd+`<script type="module">import data from "`+other.URL+path+`" with { type: "json" }; console.log("read", data)</script>`, "http://page.test/", f)
		got := waitFor(t, sink, func(m tea.Msg) bool {
			lm, ok := m.(LogMsg)
			return ok && (lm.Line == "END" || strings.HasPrefix(lm.Line, "read "))
		}).(LogMsg)
		if got.Line != want {
			t.Errorf("%s: %q, want %q", path, got.Line, want)
		}
	}
}
