// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"errors"
	"strings"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrowser/dom"
)

func compileStaticGraph(t *testing.T, s *Sandbox, entry string, files map[string]string) {
	t.Helper()
	var visit func(url string)
	visit = func(u string) {
		if _, _, ok, fail := s.HasModule(u); ok || fail != nil {
			return
		}
		src, exists := files[u]
		if !exists {
			t.Fatalf("missing test module %s", u)
		}
		reqs, err := s.CompileModule(u, u, src)
		if err != nil {
			t.Fatalf("CompileModule(%s): %v", u, err)
		}
		for _, spec := range reqs {
			depURL, err := s.ResolveModuleSpecifier(spec, u)
			if err != nil {
				t.Fatalf("ResolveModuleSpecifier(%q from %s): %v", spec, u, err)
			}
			visit(depURL)
			if err := s.BindModuleImport(u, spec, depURL); err != nil {
				t.Fatal(err)
			}
		}
	}
	visit(entry)
}

func TestModuleExportsSharedDependencyAndMeta(t *testing.T) {
	tree, _ := dom.Parse(strings.NewReader(`<body><p id="out"></p></body>`), dom.Limits{})
	s := New(Config{Location: "https://example.test/app/index.html"}, tree, &nopHost{})
	defer s.Close()

	files := map[string]string{
		"https://example.test/app/shared.mjs": `
			globalThis.sharedRuns = (globalThis.sharedRuns || 0) + 1;
			export let count = 10;
			export function bump() { count += 5; }
			export default class Counter { tag() { return "counter"; } }
			export const metaURL = import.meta.url;
			export const resolvedChild = import.meta.resolve("./leaf.mjs");
		`,
		"https://example.test/app/reexport.mjs": `
			export { count as liveCount, bump } from "./shared.mjs";
			export * as sharedNS from "./shared.mjs";
			export * from "./leaf.mjs";
		`,
		"https://example.test/app/leaf.mjs": `
			import Counter, { bump } from "./shared.mjs";
			bump();
			export const leafVal = new Counter().tag();
		`,
		"https://example.test/app/main.mjs": `
			import * as ns from "./reexport.mjs";
			import { count, bump, metaURL, resolvedChild } from "./shared.mjs";
			const topThis = this;
			const curScript = document.currentScript;
			const secretLocal = "isolated";
			bump();
			document.getElementById("out").textContent = [
				globalThis.sharedRuns,
				count,
				ns.liveCount,
				ns.sharedNS.count,
				ns.leafVal,
				metaURL,
				resolvedChild,
				import.meta.url,
				String(topThis),
				String(curScript),
				typeof window.secretLocal,
				Object.prototype.toString.call(ns),
			].join("|");
		`,
	}

	const entry = "https://example.test/app/main.mjs"
	compileStaticGraph(t, s, entry, files)
	var evalErr error
	s.EvaluateModule(entry, func(err error) { evalErr = err })
	if evalErr != nil {
		t.Fatalf("EvaluateModule: %v", evalErr)
	}
	got := dom.TextContent(tree.ByID("out"))
	want := "1|20|20|20|counter|https://example.test/app/shared.mjs|https://example.test/app/leaf.mjs|https://example.test/app/main.mjs|undefined|null|undefined|[object Module]"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestModuleCycleHoistedFunctionsAndTDZ(t *testing.T) {
	tree, _ := dom.Parse(strings.NewReader(`<body></body>`), dom.Limits{})
	s := New(Config{Location: "https://example.test/"}, tree, &nopHost{})
	defer s.Close()

	files := map[string]string{
		"https://example.test/a.mjs": `
			import { readFromB, bReady } from "./b.mjs";
			export function fromA() { return "A-fn"; }
			export let aVal = "A-init";
			globalThis.cycleResult = [readFromB(), bReady, aVal].join("|");
		`,
		"https://example.test/b.mjs": `
			import { fromA, aVal } from "./a.mjs";
			let tdzCaught = false;
			try { void aVal; } catch (e) { tdzCaught = e instanceof ReferenceError; }
			export const bReady = fromA() + ":tdz=" + tdzCaught;
			export function readFromB() { return "B-sees-" + aVal; }
		`,
	}
	const entry = "https://example.test/a.mjs"
	compileStaticGraph(t, s, entry, files)
	var err error
	s.EvaluateModule(entry, func(e error) { err = e })
	if err != nil {
		t.Fatalf("cycle evaluation failed: %v", err)
	}
	if got := s.vm.Get("cycleResult").String(); got != "B-sees-A-init|A-fn:tdz=true|A-init" {
		t.Fatalf("got %q", got)
	}
}

func TestModuleErrorsLinkRuntimeStickyAndUnsupported(t *testing.T) {
	tree, _ := dom.Parse(strings.NewReader(`<body></body>`), dom.Limits{})
	s := New(Config{Location: "https://example.test/"}, tree, &nopHost{})
	defer s.Close()

	// 1. Missing export fails at Link() with SyntaxError.
	compileStaticGraph(t, s, "https://example.test/bad-link.mjs", map[string]string{
		"https://example.test/dep.mjs":      `export const present = 1;`,
		"https://example.test/bad-link.mjs": `import { missing } from "./dep.mjs";`,
	})
	var linkErr error
	s.EvaluateModule("https://example.test/bad-link.mjs", func(e error) { linkErr = e })
	if linkErr == nil || !strings.Contains(linkErr.Error(), "SyntaxError") || !strings.Contains(linkErr.Error(), "missing") {
		t.Fatalf("expected missing-export SyntaxError, got %v", linkErr)
	}

	// 2. Runtime exception in a dependency is sticky for subsequent importers, while unrelated modules survive.
	compileStaticGraph(t, s, "https://example.test/first.mjs", map[string]string{
		"https://example.test/boom.mjs":  `globalThis.boomTries = (globalThis.boomTries || 0) + 1; throw new Error("kaboom");`,
		"https://example.test/first.mjs": `import "./boom.mjs";`,
	})
	var firstErr error
	s.EvaluateModule("https://example.test/first.mjs", func(e error) { firstErr = e })
	if firstErr == nil || !strings.Contains(firstErr.Error(), "kaboom") {
		t.Fatalf("expected kaboom, got %v", firstErr)
	}

	compileStaticGraph(t, s, "https://example.test/second.mjs", map[string]string{
		"https://example.test/second.mjs": `import "./boom.mjs"; globalThis.shouldNotRun = true;`,
	})
	var secondErr error
	s.EvaluateModule("https://example.test/second.mjs", func(e error) { secondErr = e })
	if secondErr == nil || !strings.Contains(secondErr.Error(), "kaboom") {
		t.Fatalf("expected cached kaboom on second importer, got %v", secondErr)
	}
	if s.vm.Get("boomTries").ToInteger() != 1 || !sobekIsUndefined(s, "shouldNotRun") {
		t.Fatalf("failed module re-evaluated or dependent ran: tries=%d", s.vm.Get("boomTries").ToInteger())
	}

	// 3. Unsupported destructuring export panics inside Sobek are recovered as ErrUnsupportedSyntax.
	_, unsupportedErr := s.CompileModule("https://example.test/keyed.mjs", "https://example.test/keyed.mjs", `const o = {a: 1}; export const { a: renamed } = o;`)
	if !errors.Is(unsupportedErr, ErrUnsupportedSyntax) {
		t.Fatalf("expected ErrUnsupportedSyntax, got %v", unsupportedErr)
	}
	if s.Disabled() {
		t.Fatal("unsupported syntax must not strike or disable sandbox")
	}
}

func sobekIsUndefined(s *Sandbox, global string) bool {
	v := s.vm.Get(global)
	return v == nil || v.String() == "undefined"
}

func TestImportMapResolutionAndLocking(t *testing.T) {
	tree, _ := dom.Parse(strings.NewReader(`<body></body>`), dom.Limits{})
	s := New(Config{Location: "https://example.test/dir/page.html"}, tree, &nopHost{})
	defer s.Close()

	err := s.AddImportMap(`{
		"imports": {
			"lit": "/vendor/lit/index.mjs",
			"lit/": "/vendor/lit/",
			"blocked": null
		},
		"scopes": {
			"/legacy/": {
				"lit": "/vendor/lit-v1/index.mjs"
			}
		}
	}`, "https://example.test/dir/page.html")
	if err != nil {
		t.Fatalf("AddImportMap: %v", err)
	}

	got, err := s.ResolveModuleSpecifier("lit", "https://example.test/dir/app.mjs")
	if err != nil || got != "https://example.test/vendor/lit/index.mjs" {
		t.Fatalf("bare specifier: got %q, err %v", got, err)
	}
	got, err = s.ResolveModuleSpecifier("lit/decorators.mjs", "https://example.test/dir/app.mjs")
	if err != nil || got != "https://example.test/vendor/lit/decorators.mjs" {
		t.Fatalf("prefix specifier: got %q, err %v", got, err)
	}
	got, err = s.ResolveModuleSpecifier("lit", "https://example.test/legacy/widget.mjs")
	if err != nil || got != "https://example.test/vendor/lit-v1/index.mjs" {
		t.Fatalf("scoped specifier: got %q, err %v", got, err)
	}
	if _, err := s.ResolveModuleSpecifier("blocked", "https://example.test/dir/app.mjs"); err == nil {
		t.Fatal("null import-map target must fail")
	}
	if _, err := s.ResolveModuleSpecifier("lit/../../secret.mjs", "https://example.test/dir/app.mjs"); err == nil {
		t.Fatal("prefix backtrack escape must fail")
	}
	if _, err := s.ResolveModuleSpecifier("unmapped-bare", "https://example.test/dir/app.mjs"); err == nil {
		t.Fatal("unmapped bare specifier must fail")
	}
	// Once resolution has occurred, later import maps are rejected.
	if err := s.AddImportMap(`{"imports":{"late":"/late.mjs"}}`, "https://example.test/dir/page.html"); err == nil {
		t.Fatal("late import map after module resolution must be rejected")
	}
}

func TestDynamicImportErrorsCarryNoReflectedGoValues(t *testing.T) {
	tree, _ := dom.Parse(strings.NewReader(`<body></body>`), dom.Limits{})
	s := New(Config{Location: "https://example.test/"}, tree, &nopHost{})
	defer s.Close()

	var req DynamicImportRequest
	s.cfg.ImportModule = func(r DynamicImportRequest) { req = r }

	if err := s.Eval("https://example.test/boot.js", `
		globalThis.checks = [];
		import("bare-unmapped").catch(e => {
			checks.push("bare:" + (e instanceof TypeError) + ":" + (e.value === undefined) + ":" + Object.keys(e).join(","));
		});
		import("./denied.mjs").catch(e => {
			checks.push("net:" + (e instanceof TypeError) + ":" + (e.value === undefined) + ":" + Object.keys(e).join(","));
		});
	`); err != nil {
		t.Fatal(err)
	}
	if req.ID == 0 || req.URL != "https://example.test/denied.mjs" {
		t.Fatalf("unexpected request: %+v", req)
	}
	if err := s.CompleteDynamicImport(req.ID, req.URL, errors.New("policy denied")); err != nil {
		t.Fatal(err)
	}
	if err := s.Eval("https://example.test/check.js", `globalThis.joined = checks.join("|")`); err != nil {
		t.Fatal(err)
	}
	if got := s.vm.Get("joined").String(); got != "bare:true:true:|net:true:true:" {
		t.Fatalf("dynamic import errors leaked Go values or wrong type: %q", got)
	}
}

func TestModuleWatchdogStrikesRunawayModule(t *testing.T) {
	tree, _ := dom.Parse(strings.NewReader(`<body></body>`), dom.Limits{})
	s := New(Config{Location: "https://example.test/", Slice: 15 * time.Millisecond, Strikes: 1}, tree, &nopHost{})
	defer s.Close()

	if _, err := s.CompileModule("https://example.test/spin.mjs", "https://example.test/spin.mjs", `export const x = 1; for (;;) {}`); err != nil {
		t.Fatal(err)
	}
	var evalErr error
	s.EvaluateModule("https://example.test/spin.mjs", func(e error) { evalErr = e })
	if evalErr == nil || !s.Disabled() {
		t.Fatalf("runaway module escaped watchdog: err=%v disabled=%v", evalErr, s.Disabled())
	}
}
