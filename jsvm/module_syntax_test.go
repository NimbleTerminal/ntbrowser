// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"errors"
	"strings"
	"testing"

	"nimbleterminal.dev/ntbrowser/dom"
)

// TestEvalSupportsDynamicImportFromClassicScript covers the SvelteKit bootstrap
// shape: a classic inline script that uses dynamic import() calls while static
// import/export statements in classic scripts remain SyntaxErrors.
func TestEvalSupportsDynamicImportFromClassicScript(t *testing.T) {
	s, tree, _ := formSandbox(t, `<script id="boot"></script>`)
	defer s.Close()
	s.cfg.Location = "https://example.test/app/index.html"
	var requests []DynamicImportRequest
	s.cfg.ImportModule = func(req DynamicImportRequest) {
		requests = append(requests, req)
	}

	src := "\n\t\t\t\t{\n\t\t\t\t\tconst element = document.currentScript;\n\t\t\t\t\tPromise.all([\n\t\t\t\t\t\timport(\"./_app/immutable/entry/start.js\"),\n\t\t\t\t\t\timport (\"./_app/immutable/entry/app.js\")\n\t\t\t\t\t]).then(([kit, app]) => { globalThis.started = kit.start(app.name, element.id); });\n\t\t\t\t}\n"
	if err := s.EvalScript("https://example.test/app/index.html#inline-0", src, tree.ByID("boot").ID()); err != nil {
		t.Fatalf("dynamic import in classic script failed: %v", err)
	}
	if len(requests) != 2 ||
		requests[0].URL != "https://example.test/app/_app/immutable/entry/start.js" ||
		requests[1].URL != "https://example.test/app/_app/immutable/entry/app.js" {
		t.Fatalf("unexpected dynamic import requests: %+v", requests)
	}
	if _, err := s.CompileModule(requests[0].URL, requests[0].URL, `const modCur = document.currentScript; export function start(name, bootID) { return [name, bootID, String(modCur)].join(":"); }`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CompileModule(requests[1].URL, requests[1].URL, `export const name = "kit-ok";`); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteDynamicImport(requests[0].ID, requests[0].URL, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteDynamicImport(requests[1].ID, requests[1].URL, nil); err != nil {
		t.Fatal(err)
	}
	if got := s.vm.Get("started").String(); got != "kit-ok:boot:null" {
		t.Fatalf("got %q, want kit-ok:boot:null", got)
	}

	// Genuine syntax errors, including static import/export or import.meta in
	// classic scripts, keep their SyntaxError reports.
	for _, bad := range []string{"var import;", "import;", "foo(", "var enum;", "abc.import = 1; (", "import x from './a.js'", "export const x = 1", "import.meta.url", "import"} {
		err := s.Eval("https://example.test/#inline-1", bad)
		if err == nil || !strings.Contains(err.Error(), "SyntaxError") {
			t.Fatalf("%q: want a plain SyntaxError, got %v", bad, err)
		}
	}
	// An identifier that merely starts with "import" is ordinary code.
	if err := s.Eval("https://example.test/#inline-2", "var imports = 1; imports(2)"); err == nil || !strings.Contains(err.Error(), "TypeError") {
		t.Fatalf("identifier prefix misclassified: %v", err)
	}
}

// A parser failure for a language feature Goja has not implemented is an
// unsupported-syntax error, distinct from a syntax error in the page's code.
func TestUnsupportedSyntaxIsClassified(t *testing.T) {
	tree, _ := dom.Parse(strings.NewReader("<body></body>"), dom.Limits{})
	s := New(Config{}, tree, &nopHost{})
	t.Cleanup(s.Close)
	err := s.Eval("gen.js", "async function* g(){ yield 1 }")
	if !errors.Is(err, ErrUnsupportedSyntax) || !strings.Contains(err.Error(), "Async generators") {
		t.Fatalf("async generator: %v", err)
	}
	if err := s.Eval("bad.js", "function (){"); err == nil || errors.Is(err, ErrUnsupportedSyntax) {
		t.Fatalf("a real syntax error must stay an error: %v", err)
	}
}

// A page may declare a top-level function named like a global event handler
// (hn.js has `function onclick`): the declaration shadows the accessor
// instead of throwing.
func TestGlobalFunctionMayShadowHandlerAccessor(t *testing.T) {
	tree, _ := dom.Parse(strings.NewReader("<body></body>"), dom.Limits{})
	s := New(Config{}, tree, &nopHost{})
	t.Cleanup(s.Close)
	if err := s.Eval("hn.js", "function onclick(e){ return 1 } function onload(){}"); err != nil {
		t.Fatalf("global function declaration: %v", err)
	}
	if err := s.Eval("check.js", "if (typeof onclick !== 'function' || onclick() !== 1) throw new Error('shadow lost')"); err != nil {
		t.Fatal(err)
	}
}

// getElementsByClassName matches every listed class on descendants only.
func TestGetElementsByClassName(t *testing.T) {
	tree, _ := dom.Parse(strings.NewReader(`<body class="a"><div class="a b" id="x"><span class="b a c" id="y"></span></div><p class="a" id="z"></p></body>`), dom.Limits{})
	s := New(Config{}, tree, &nopHost{})
	t.Cleanup(s.Close)
	if err := s.Eval("cls.js", `
		const ids = l => Array.from(l).map(e => e.id).join(',');
		globalThis.out = [ids(document.getElementsByClassName('a')), ids(document.getElementsByClassName('a b')), ids(document.getElementById('x').getElementsByClassName('a')), document.getElementsByClassName('').length, document.getElementsByClassName('a').length].join('|')`); err != nil {
		t.Fatal(err)
	}
	if got := s.vm.Get("out").String(); got != ",x,y,z|x,y|y|0|4" { // the body carries class a too
		t.Fatalf("got %s", got)
	}
}
