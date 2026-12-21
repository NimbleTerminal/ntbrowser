// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

func TestModuleDeferredAndAsyncOrderingAndNoModuleSkipped(t *testing.T) {
	slowRelease := make(chan struct{})
	var noModuleHits atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		switch r.URL.Path {
		case "/legacy.js":
			noModuleHits.Add(1)
			fmt.Fprint(w, `window.order.push("nomodule-external")`)
		case "/slow-dep.mjs":
			select {
			case <-slowRelease:
			case <-r.Context().Done():
				return
			}
			fmt.Fprint(w, `export const tag = "mod1";`)
		case "/mod1.mjs":
			fmt.Fprint(w, `import { tag } from "./slow-dep.mjs"; window.order.push(tag + ":" + document.readyState);`)
		case "/mod2.mjs":
			fmt.Fprint(w, `window.order.push("mod2:" + document.readyState);`)
		case "/async.mjs":
			fmt.Fprint(w, `console.log("ASYNC:" + window.order.join(","));`)
		case "/classic2.js":
			fmt.Fprint(w, `window.order.push("classic2:" + document.readyState);`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	l, sink, f := scriptTestLoop(t, externalProfile, server.URL)
	html := `<!doctype html><body>
		<script>
			window.order = ["classic1:" + document.readyState];
			window.addEventListener("DOMContentLoaded", () => console.log("DCL:" + window.order.join(",")));
		</script>
		<script nomodule>window.order.push("nomodule-inline");</script>
		<script nomodule src="/legacy.js"></script>
		<script type="module" src="/mod1.mjs"></script>
		<script type="module" src="/async.mjs" async></script>
		<script type="module" src="/mod2.mjs"></script>
		<script type="module">window.order.push("mod3:" + document.readyState);</script>
		<script src="/classic2.js"></script>
	</body>`
	l.LoadPage(html, server.URL+"/index.html", f)

	// async.mjs must not wait for slow-dep.mjs, and classic1+classic2 must have
	// run before deferred modules while slow-dep.mjs is still held.
	asyncLine := waitPrefix(t, sink, "ASYNC:")
	if !strings.Contains(asyncLine, "classic1:loading") {
		t.Fatalf("unexpected async log: %s", asyncLine)
	}
	close(slowRelease)

	dclLine := waitPrefix(t, sink, "DCL:")
	want := "DCL:classic1:loading,classic2:loading,mod1:interactive,mod2:interactive,mod3:interactive"
	if dclLine != want {
		t.Fatalf("got  %q\nwant %q", dclLine, want)
	}
	if noModuleHits.Load() != 0 {
		t.Fatalf("nomodule external script was fetched %d times", noModuleHits.Load())
	}
}

func waitPrefix(t *testing.T, sink chanSink, prefix string) string {
	t.Helper()
	var found string
	waitFor(t, sink, func(m tea.Msg) bool {
		if lm, ok := m.(LogMsg); ok {
			if lm.Level == "error" {
				t.Fatalf("unexpected page error while waiting for %q: %s", prefix, lm.Line)
			}
			if strings.HasPrefix(lm.Line, prefix) {
				found = lm.Line
				return true
			}
		}
		return false
	})
	return found
}

func TestModuleSharedDependencyFetchedAndEvaluatedOnce(t *testing.T) {
	var sharedFetches atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		switch r.URL.Path {
		case "/shared.mjs":
			sharedFetches.Add(1)
			fmt.Fprint(w, `
				globalThis.sharedEval = (globalThis.sharedEval || 0) + 1;
				export let counter = 0;
				export function inc() { return ++counter; }
				export const url = import.meta.url;
			`)
		case "/left.mjs":
			fmt.Fprint(w, `import { inc } from "./shared.mjs"; export const left = inc();`)
		case "/right.mjs":
			fmt.Fprint(w, `import { inc } from "./shared.mjs"; export const right = inc();`)
		case "/entry.mjs":
			fmt.Fprint(w, `
				import { left } from "./left.mjs";
				import { right } from "./right.mjs";
				import { counter, url } from "./shared.mjs";
				console.log("FIRST:" + [globalThis.sharedEval, left, right, counter, url].join("|"));
			`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	l, sink, f := scriptTestLoop(t, externalProfile, server.URL)
	html := `<!doctype html><body>
		<script type="importmap">{"imports":{"@shared":"./shared.mjs"}}</script>
		<script type="module" src="entry.mjs"></script>
		<script type="module">
			import { inc, counter } from "@shared";
			console.log("SECOND:" + [globalThis.sharedEval, inc(), counter].join("|"));
		</script>
	</body>`
	l.LoadPage(html, server.URL+"/index.html", f)

	first := waitPrefix(t, sink, "FIRST:")
	wantFirst := "FIRST:1|1|2|2|" + server.URL + "/shared.mjs"
	if first != wantFirst {
		t.Fatalf("got %q, want %q", first, wantFirst)
	}
	second := waitPrefix(t, sink, "SECOND:")
	if second != "SECOND:1|3|3" {
		t.Fatalf("got %q, want SECOND:1|3|3", second)
	}
	if got := sharedFetches.Load(); got != 1 {
		t.Fatalf("shared.mjs fetched %d times, want 1", got)
	}
}

func TestModuleCycleOverHTTP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		switch r.URL.Path {
		case "/even.mjs":
			fmt.Fprint(w, `
				import { odd } from "./odd.mjs";
				export function even(n) { return n === 0 || odd(n - 1); }
				console.log("CYCLE:" + even(6) + ":" + odd(5));
			`)
		case "/odd.mjs":
			fmt.Fprint(w, `
				import { even } from "./even.mjs";
				export function odd(n) { return n !== 0 && even(n - 1); }
			`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	l, sink, f := scriptTestLoop(t, externalProfile, server.URL)
	l.LoadPage(`<script type="module" src="/even.mjs"></script>`, server.URL+"/", f)
	waitLog(t, sink, "CYCLE:true:true")
}

func TestModuleFailingImportReportsErrorAndPageSurvives(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		switch r.URL.Path {
		case "/broken.mjs":
			fmt.Fprint(w, `import { nope } from "./missing.mjs"; console.log("NEVER");`)
		case "/throws.mjs":
			fmt.Fprint(w, `throw new Error("module-boom");`)
		case "/healthy.mjs":
			fmt.Fprint(w, `document.getElementById("msg").textContent = "enhanced"; console.log("SURVIVED");`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	l, sink, f := scriptTestLoop(t, externalProfile, server.URL)
	html := `<!doctype html><body><p id="msg">fallback</p>
		<script type="module" src="/broken.mjs" onerror=""></script>
		<script type="module" src="/throws.mjs"></script>
		<script type="module" src="/healthy.mjs"></script>
	</body>`
	l.LoadPage(html, server.URL+"/", f)

	sawFetchErr, sawThrowErr, sawSurvived := false, false, false
	deadline := time.After(patience)
	for !(sawFetchErr && sawThrowErr && sawSurvived) {
		select {
		case <-deadline:
			t.Fatalf("timed out: fetchErr=%v throwErr=%v survived=%v", sawFetchErr, sawThrowErr, sawSurvived)
		case msg := <-sink:
			if lm, ok := msg.(LogMsg); ok {
				if lm.Line == "NEVER" {
					t.Fatal("broken module executed")
				}
				if lm.Level == "error" && strings.Contains(lm.Line, "status 404") {
					sawFetchErr = true
				}
				if lm.Level == "error" && strings.Contains(lm.Line, "module-boom") {
					sawThrowErr = true
				}
				if lm.Line == "SURVIVED" {
					sawSurvived = true
				}
			}
		}
	}
	waitFor(t, sink, func(m tea.Msg) bool {
		fr, ok := m.(FrameMsg)
		if !ok || fr.Result == nil {
			return false
		}
		txt, _ := fr.Result.TTY(t.Context(), 40)
		return strings.Contains(txt, "enhanced")
	})
}

func TestDynamicImportFromClassicAndModuleScripts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		switch r.URL.Path {
		case "/sub/boot.js":
			// Classic external script importing relative to /sub/boot.js -> /sub/feature.mjs.
			fmt.Fprint(w, `
				import("./feature.mjs").then(m => m.run("from-classic"));
			`)
		case "/sub/feature.mjs":
			fmt.Fprint(w, `
				export async function run(source) {
					const extra = await import("../shared/util.mjs");
					document.getElementById("out").textContent = source + ":" + extra.label;
					console.log("DYN:" + source + ":" + extra.label);
				}
			`)
		case "/shared/util.mjs":
			fmt.Fprint(w, `export const label = "util-ok";`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	l, sink, f := scriptTestLoop(t, externalProfile, server.URL)
	l.LoadPage(`<body><p id="out">none</p><script src="/sub/boot.js"></script></body>`, server.URL+"/index.html", f)
	waitLog(t, sink, "DYN:from-classic:util-ok")
}

func TestModulePolicyDenialsForCrossOriginAndDisallowedSpecifiers(t *testing.T) {
	var crossHits atomic.Int32
	crossOrigin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		crossHits.Add(1)
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, `export const leaked = true;`)
	}))
	defer crossOrigin.Close()

	originServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		switch r.URL.Path {
		case "/check.mjs":
			fmt.Fprintf(w, `
				const specs = [
					%q,
					"file:///etc/passwd",
					"data:text/javascript,export default 1",
					"javascript:export default 1",
					"bare-package"
				];
				const results = [];
				for (const sp of specs) {
					try {
						await import(sp);
						results.push("ALLOW:" + sp);
					} catch (e) {
						results.push("DENY:" + (e instanceof TypeError));
					}
				}
				console.log("POLICY:" + results.join(","));
			`, crossOrigin.URL+"/evil.mjs")
		default:
			http.NotFound(w, r)
		}
	}))
	defer originServer.Close()

	l, sink, f := scriptTestLoop(t, externalProfile, originServer.URL)
	html := fmt.Sprintf(`<!doctype html><body>
		<script type="module" src=%q></script>
		<script type="module" src="file:///etc/passwd"></script>
		<script type="module" src="data:text/javascript,globalThis.pwn=1"></script>
		<script type="module" src="/check.mjs"></script>
	</body>`, crossOrigin.URL+"/static-evil.mjs")
	l.LoadPage(html, originServer.URL+"/", f)

	deadline := time.After(patience)
	for {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for POLICY result")
		case msg := <-sink:
			if lm, ok := msg.(LogMsg); ok && strings.HasPrefix(lm.Line, "POLICY:") {
				want := "POLICY:DENY:true,DENY:true,DENY:true,DENY:true,DENY:true"
				if lm.Line != want {
					t.Fatalf("got %q, want %q", lm.Line, want)
				}
				if crossHits.Load() != 0 {
					t.Fatalf("cross-origin server received %d unauthorized hits", crossHits.Load())
				}
				return
			}
		}
	}
}
