// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// pageLogs loads html beside files (path to body, typed by extension; .txt is
// text/plain) and returns every log up to and including the line "END", which
// the page logs last. Lines above console.log's level start with it: "[error] …".
func pageLogs(t *testing.T, html string, files map[string]string) []string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, ".json"):
			w.Header().Set("Content-Type", "application/json")
		case strings.HasSuffix(r.URL.Path, ".txt"):
			w.Header().Set("Content-Type", "text/plain")
		default:
			w.Header().Set("Content-Type", "text/javascript")
		}
		fmt.Fprint(w, body)
	}))
	defer server.Close()
	p := externalProfile
	p.FrameBudgetMillis = patientFrames
	l, sink, f := scriptTestLoopSlice(t, p, server.URL, 5*time.Second)
	l.LoadPage(html, server.URL+"/", f)
	var lines []string
	deadline := time.After(patience)
	for {
		select {
		case <-deadline:
			t.Fatalf("the page never logged END:\n%s", strings.Join(lines, "\n"))
		case m := <-sink:
			lm, ok := m.(LogMsg)
			if !ok {
				continue
			}
			line := strings.ReplaceAll(lm.Line, server.URL, "")
			if lm.Level != "log" {
				line = "[" + lm.Level + "] " + line
			}
			lines = append(lines, line)
			if lm.Line == "END" {
				return lines
			}
		}
	}
}

// wantLogs compares what the page logged with console.log, in order.
func wantLogs(t *testing.T, got []string, want ...string) {
	t.Helper()
	var page []string
	for _, line := range got {
		if !strings.HasPrefix(line, "[") {
			page = append(page, line)
		}
	}
	if strings.Join(page, "\n") != strings.Join(want, "\n") {
		t.Errorf("page logged:\n  %s\nwant:\n  %s\nall:\n  %s", strings.Join(page, "\n  "), strings.Join(want, "\n  "), strings.Join(got, "\n  "))
	}
}

const watchScripts = `<script>
	for (const type of ["load", "error"]) document.addEventListener(type, e =>
		console.log(type, e.target.id, e.bubbles, e.isTrusted, document.currentScript), true);
	document.addEventListener("DOMContentLoaded", () => console.log("DCL"));
	window.addEventListener("load", () => console.log("END"));
</script>`

func TestParserScriptsFireLoadAndError(t *testing.T) {
	files := map[string]string{
		"/a.js":     `console.log("a runs")`,
		"/throw.js": `throw new Error("page bug")`,
		"/b.txt":    `console.log("must not run")`,
	}
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"load before the next script", `<script id="a" src="/a.js"></script><script>console.log("inline")</script>`,
			[]string{"a runs", "load a false true null", "inline", "DCL", "END"}},
		{"missing", `<script id="x" src="/missing.js"></script><script id="a" src="/a.js"></script>`,
			[]string{"error x false true null", "a runs", "load a false true null", "DCL", "END"}},
		{"refused type", `<script id="x" src="/b.txt"></script>`,
			[]string{"error x false true null", "DCL", "END"}},
		{"empty src", `<script id="x" src=""></script><script id="a" src="/a.js"></script>`,
			[]string{"error x false true null", "a runs", "load a false true null", "DCL", "END"}},
		{"a script that throws was loaded", `<script id="x" src="/throw.js"></script>`,
			[]string{"load x false true null", "DCL", "END"}},
		{"properties", `<script>const a = document.getElementById("a"); a.onload = () => console.log("onload")</script><script id="a" src="/a.js"></script>`,
			[]string{"a runs", "load a false true null", "onload", "DCL", "END"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantLogs(t, pageLogs(t, `<!doctype html><body>`+watchScripts+tc.body, files), tc.want...)
		})
	}
}

// An error listener often swaps in a copy from elsewhere.
func TestParserScriptErrorListenerInsertsFallback(t *testing.T) {
	logs := pageLogs(t, `<!doctype html><body>`+watchScripts+`<script>
		document.getElementById("x").addEventListener("error", e => {
			const s = document.createElement("script");
			s.id = "copy"; s.src = "/a.js";
			e.target.remove();
			document.body.appendChild(s);
		});
	</script><script id="x" src="/missing.js"></script>`, map[string]string{"/a.js": `console.log("a runs")`})
	got := strings.Join(logs, "\n")
	for _, want := range []string{"error x false true null", "a runs", "load copy false true null"} {
		if strings.Count(got, want) != 1 {
			t.Errorf("%q not seen once in:\n%s", want, got)
		}
	}
}

// With inline scripts only, an external one is refused like a missing file.
func TestParserScriptRefusedByProfileFiresError(t *testing.T) {
	l, sink, f := scriptTestLoop(t, testProfile, "http://page.test")
	l.LoadPage(`<!doctype html><body>`+watchScripts+`<script id="x" src="/a.js"></script>`, "http://page.test/", f)
	waitLog(t, sink, "error x false true null")
	waitLog(t, sink, "END")
}

// A module that cannot load is reported alike whoever put it in the page.
func TestModuleLoadFailureIsLogged(t *testing.T) {
	files := map[string]string{"/bad.mjs": `let = = 3`, "/dep.mjs": `import "./missing.mjs"`}
	for _, src := range []string{"/bad.mjs", "/dep.mjs", "/missing.mjs"} {
		for how, body := range map[string]string{
			"parsed":   `<script type="module" id="m" src="` + src + `"></script>`,
			"inserted": `<script>const s = document.createElement("script"); s.type = "module"; s.id = "m"; s.src = "` + src + `"; document.body.append(s)</script>`,
		} {
			logs := strings.Join(pageLogs(t, `<!doctype html><body>`+watchScripts+body, files), "\n")
			if strings.Count(logs, "error m false true null") != 1 || strings.Count(logs, "[error] ") != 1 {
				t.Errorf("%s %s: want one error event and one error in the console:\n%s", how, src, logs)
			}
		}
	}
}
