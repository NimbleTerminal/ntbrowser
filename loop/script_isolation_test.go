// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrowser/profile"
)

// logsUntil returns the page's console.log lines up to the line end.
func logsUntil(t *testing.T, sink chanSink, end string) (lines, all []string) {
	t.Helper()
	deadline := time.After(patience)
	for {
		select {
		case <-deadline:
			t.Fatalf("never saw %q in:\n%s", end, strings.Join(all, "\n"))
		case m := <-sink:
			lm, ok := m.(LogMsg)
			if !ok {
				continue
			}
			all = append(all, "["+lm.Level+"] "+lm.Line)
			if lm.Level == "log" {
				lines = append(lines, lm.Line)
			}
			if lm.Line == end {
				return lines, all
			}
		}
	}
}

// A frame without an origin of its own may run its site's scripts, but reads
// nothing: not that site's data, and not data shared with that site only.
func TestOpaqueFrameCannotReadJSONModules(t *testing.T) {
	var embedder string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Access-Control-Allow-Origin", map[string]string{"/any.json": "*", "/embedder.json": embedder}[r.URL.Path])
		fmt.Fprint(w, `"other data"`)
	}))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `"own data"`)
	}))
	defer server.Close()
	embedder = server.URL
	p := externalProfile
	p.Frames = profile.FramesAny
	p.ScriptSources = profile.ScriptSourcesAny
	module := func(url string) string {
		return `<script type="module">import d from "` + url + `" with { type: "json" }; parent.postMessage(d, "*")</script>`
	}
	for _, tc := range []struct{ name, sandbox, url, want string }{
		{"own site", `sandbox="allow-scripts"`, "/private.json", "nothing"},
		{"shared with the embedder", `sandbox="allow-scripts"`, other.URL + "/embedder.json", "nothing"},
		{"shared with all", `sandbox="allow-scripts"`, other.URL + "/any.json", "other data"},
		{"frame with an origin", ``, "/private.json", "own data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, sink, f := scriptTestLoopSlice(t, p, server.URL, 5*time.Second)
			l.LoadPage(`<!doctype html><body><script>
				let got = "nothing";
				addEventListener("message", e => { if (e.data === "last") { console.log("got", got); console.log("END") } else got = e.data });
				</script><iframe `+tc.sandbox+` width=100 height=100 srcdoc='`+module(tc.url)+`<script type="module">parent.postMessage("last", "*")</script>'></iframe>`, server.URL+"/", f)
			lines, all := logsUntil(t, sink, "END")
			if lines[0] != "got "+tc.want {
				t.Errorf("%q, want %q:\n%s", lines[0], "got "+tc.want, strings.Join(all, "\n"))
			}
		})
	}
}

// The page learns that another site's script failed, not what it holds. The
// console, which only the reader sees, keeps the details.
func TestErrorsOfOtherSitesScriptsAreMuted(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		if strings.HasPrefix(r.URL.Path, "/shared") {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		}
		switch strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/shared"), "/") {
		case "name.js", "name.mjs":
			fmt.Fprint(w, `secret_abc`)
		case "syntax.js":
			fmt.Fprint(w, "ok = 1;\n secret_abc secret_def")
		case "importer.mjs":
			fmt.Fprint(w, `import "/value.js"`)
		case "late.mjs":
			fmt.Fprint(w, `await new Promise(r => setTimeout(r, 5)); throw { secret: "secret_abc" }`)
		case "value.js":
			fmt.Fprint(w, `throw { secret: "secret_abc" }`)
		case "eval.js":
			fmt.Fprint(w, `eval("throw 'secret_abc'")`)
		case "listener.js":
			fmt.Fprint(w, `document.addEventListener("DOMContentLoaded", () => { throw "secret_abc" })`)
		case "timer.js":
			fmt.Fprint(w, `setTimeout(() => { throw "secret_abc" })`)
		}
	}))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path+"?secret_abc", http.StatusFound)
	}))
	defer server.Close()
	p := externalProfile
	p.ScriptSources = profile.ScriptSourcesAny
	p.DynamicCode = profile.DynamicOn
	external := func(url string) string { return `<script src="` + url + `"></script>` }
	const muted = "Script error. | |0|0|null"
	for _, tc := range []struct{ name, body, want string }{
		{"exception", external(other.URL + "/name.js"), muted},
		{"syntax", external(other.URL + "/syntax.js"), muted},
		{"thrown value", external(other.URL + "/value.js"), muted},
		{"eval", external(other.URL + "/eval.js"), muted},
		{"listener", external(other.URL + "/listener.js"), muted},
		{"timer", external(other.URL + "/timer.js"), muted},
		{"module", `<script type="module" src="` + other.URL + `/name.mjs"></script>`, muted},
		{"imported", `<script type="module">import "` + other.URL + `/name.mjs"</script>`, muted},
		{"thrown value, module", `<script type="module" src="` + other.URL + `/value.js"></script>`, muted},
		{"thrown value, imported", `<script type="module">import "` + other.URL + `/value.js"</script>`, muted},
		{"thrown value, imported twice", `<script type="module">import "` + other.URL + `/value.js"</script><script type="module">import "` + other.URL + `/value.js"</script>`, muted},
		{"thrown value, imported by a shared module", `<script type="module" src="` + other.URL + `/shared/importer.mjs"></script>`, muted},
		{"thrown value, after a wait", `<script type="module">import "` + other.URL + `/late.mjs"</script>`, muted},
		{"inserted", `<script>const s = document.createElement("script"); s.src = "` + other.URL + `/name.js"; document.body.append(s)</script>`, muted},
		{"redirected there", external("/name.js"), muted},
		{"shared with all", external(other.URL + "/shared/name.js"), "ReferenceError: secret_abc is not defined | " + other.URL + "/shared/name.js|1|1|{}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, sink, f := scriptTestLoopSlice(t, p, server.URL, 5*time.Second)
			l.LoadPage(`<!doctype html><body><script>
				addEventListener("error", e => console.log([e.message + " ", " " + e.filename, e.lineno, e.colno, JSON.stringify(e.error)].join("|")));
				addEventListener("load", () => setTimeout(() => console.log("END"), 50));
				</script>`+tc.body, server.URL+"/", f)
			lines, all := logsUntil(t, sink, "END")
			if len(lines) != 2 || lines[0] != tc.want {
				t.Errorf("page saw %q, want %q", lines, tc.want)
			}
			if errs := strings.Join(errorLines(all), "\n"); !strings.Contains(errs, "secret_") && !strings.Contains(errs, other.URL) {
				t.Errorf("the console lost the details: %q", all)
			}
		})
	}
}

// A thrown value that isn't an Error leaves no stack; one from the page's own
// module still reaches it, also when another site's script is on the page.
func TestPageSeesWhatItsOwnModulesThrow(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
	}))
	defer other.Close()
	p := externalProfile
	p.ScriptSources = profile.ScriptSourcesAny
	for _, module := range []string{`throw "mine"`, `await null; throw "mine"`} {
		l, sink, f := scriptTestLoopSlice(t, p, "http://page.test", 5*time.Second)
		l.LoadPage(`<!doctype html><body><script>
			addEventListener("error", e => console.log(e.message, e.error));
			addEventListener("load", () => setTimeout(() => console.log("END"), 50));
			</script><script src="`+other.URL+`/a.js"></script><script type="module">`+module+`</script>`, "http://page.test/", f)
		if lines, all := logsUntil(t, sink, "END"); lines[0] != "mine mine" {
			t.Errorf("%s: the page saw %q:\n%s", module, lines[0], strings.Join(all, "\n"))
		}
	}
}

// The page keeps no reference to the element, only the listeners on it.
func TestRemovedParserScriptStillFiresLoad(t *testing.T) {
	for _, attr := range []string{``, `type="module"`} {
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			<-release
			w.Header().Set("Content-Type", "text/javascript")
			fmt.Fprint(w, `console.log("ran")`)
		}))
		l, sink, f := scriptTestLoop(t, externalProfile, server.URL)
		l.LoadPage(`<!doctype html><body><script>
			(() => { const x = document.getElementById("x"); x.addEventListener("load", () => console.log("listener")); x.onload = () => console.log("property"); x.remove() })();
			addEventListener("load", () => console.log("END")); console.log("removed");
			</script><script id="x" `+attr+` src="/a.js"></script>`, server.URL+"/", f)
		logsUntil(t, sink, "removed")
		for range 5 {
			runtime.GC()
			time.Sleep(10 * time.Millisecond)
		}
		close(release)
		lines, _ := logsUntil(t, sink, "END")
		if got := strings.Join(lines, " "); got != "ran listener property END" {
			t.Errorf("%s: %q", attr, got)
		}
		server.Close()
	}
}

// A module that waits at top level holds up the ones after it, and the page's
// load event, only until it settles.
func TestSuspendedModuleKeepsPageOrder(t *testing.T) {
	const wait = `await new Promise(r => setTimeout(r, 10)); `
	files := map[string]string{
		"/ok.mjs":   wait + `console.log("waited")`,
		"/late.mjs": wait + `throw new TypeError("late")`,
	}
	const watch = `<script>
		document.addEventListener("load", e => console.log("load", e.target.id), true);
		addEventListener("error", e => { console.log(e.message, e.filename.replace(location.origin, ""), e.lineno); if (window.quiet) e.preventDefault() });
		document.addEventListener("DOMContentLoaded", () => console.log("DCL"));
		addEventListener("load", () => console.log("END"));</script>`
	const next = `<script type="module">console.log("next")</script>`
	for _, tc := range []struct {
		name, body string
		want       []string
		errors     int
	}{
		{"fulfilled", `<script type="module" id="m" src="/ok.mjs"></script>` + next, []string{"waited", "load m", "next", "DCL", "END"}, 0},
		{"rejected", `<script type="module" id="m" src="/late.mjs"></script>` + next, []string{"TypeError: late /late.mjs 1", "load m", "next", "DCL", "END"}, 1},
		{"handled", `<script>quiet = true</script><script type="module" id="m" src="/late.mjs"></script>` + next, []string{"TypeError: late /late.mjs 1", "load m", "next", "DCL", "END"}, 0},
		{"imported", `<script>quiet = true</script><script type="module">import "./late.mjs"; console.log("must not run")</script>` + next, []string{"TypeError: late /late.mjs 1", "next", "DCL", "END"}, 0},
		{"dynamic import", `<script type="module">await import("./ok.mjs"); console.log("imported")</script>` + next, []string{"waited", "imported", "next", "DCL", "END"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := pageLogs(t, `<!doctype html><body>`+watch+tc.body, files)
			wantLogs(t, logs, tc.want...)
			if errs := errorLines(logs); len(errs) != tc.errors {
				t.Errorf("errors %q, want %d", errs, tc.errors)
			}
		})
	}
	t.Run("inserted", func(t *testing.T) {
		logs := pageLogs(t, `<!doctype html><body>`+watch+`<script>const s = document.createElement("script"); s.type = "module"; s.id = "m"; s.src = "/ok.mjs"; document.body.append(s)</script>`, files)
		wantLogs(t, logs, "DCL", "waited", "load m", "END")
	})
}

func TestRunawayListenerStrikesWhateverFailed(t *testing.T) {
	p := testProfile
	p.DynamicCode = profile.DynamicOn
	inserted := func(text string) string {
		return `<script>{ const s = document.createElement("script"); s.text = "` + text + `"; document.body.append(s) }</script>`
	}
	for name, body := range map[string]string{
		"script":          `<script>throw 1</script>`,
		"inserted":        inserted("throw 1"),
		"inserted syntax": inserted("let = = 3"),
		"module":          `<script type="module">await new Promise(r => setTimeout(r, 5)); throw 1</script>`,
	} {
		for kind, listener := range map[string]string{"loop": `for (;;);`, "overflow": `(function f() { f() })()`} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				l, sink, f := scriptTestLoopSlice(t, p, "http://page.test", 100*time.Millisecond)
				l.LoadPage(`<!doctype html><body><script>addEventListener("error", () => { console.log("listener"); `+listener+` })</script>`+strings.Repeat(body, 4), "http://page.test/", f)
				listeners := 0
				deadline := time.After(patience)
				for {
					select {
					case <-deadline:
						t.Fatalf("scripting was never disabled after %d listener runs", listeners)
					case m := <-sink:
						lm, _ := m.(LogMsg)
						if lm.Line == "listener" {
							listeners++
						}
						if strings.HasPrefix(lm.Line, "scripting disabled") {
							if listeners != 3 {
								t.Errorf("disabled after %d listener runs, want 3", listeners)
							}
							return
						}
					}
				}
			})
		}
	}
}

// One URL may answer a script import and a JSON import differently.
func TestScriptErrorLeavesJSONModuleOfSameURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Accept"), "json") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `"data"`)
			return
		}
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, `throw new Error("script fails")`)
	}))
	defer server.Close()
	const data = `import d from "/x" with { type: "json" }; console.log(d);`
	for range 12 { // the mix-up depended on map order
		l, sink, f := scriptTestLoop(t, externalProfile, server.URL)
		l.LoadPage(`<!doctype html><body>`+watchEnd+`<script type="module">`+data+`</script><script type="module" src="/x"></script><script type="module">`+data+` "second"</script>`, server.URL+"/", f)
		if lines, all := logsUntil(t, sink, "END"); strings.Join(lines, " ") != "data data END" {
			t.Fatalf("%q", all)
		}
	}
}
