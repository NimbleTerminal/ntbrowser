// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrowser/dom"
)

const benchClassicParseEvalSrc = `
(() => {
  class Store {
    constructor(seed) {
      this.seed = seed;
      this.items = [];
    }
    add(id, label, tags) {
      this.items.push({ id, label: label + "-" + id, tags: [...tags], active: (id & 1) === 0 });
    }
    summary() {
      const active = this.items.filter((x) => x.active);
      const score = active.reduce((acc, item) => acc + item.id * item.tags.length, this.seed);
      const byId = Object.fromEntries(active.map(({ id, label }) => [id, label]));
      return { count: active.length, score, first: byId[2] || "" };
    }
  }
  const s = new Store(7);
  for (let i = 1; i <= 24; i++) {
    s.add(i, "panel", ["ui", i % 3 === 0 ? "featured" : "std"]);
  }
  const out = s.summary();
  if (out.count !== 12 || out.score <= 0 || out.first !== "panel-2") {
    throw new Error("unexpected summary");
  }
  globalThis.__benchLast = out.score;
})();
`

func BenchmarkSandbox(b *testing.B) {
	var docHTML strings.Builder
	docHTML.WriteString(`<!doctype html><html><head><title>Bench</title></head><body><main id="root">`)
	for i := range 12 {
		fmt.Fprintf(&docHTML, `<section class="card" data-index="%d"><h2>Section %d</h2><p class="body" hidden>Body %d</p></section>`, i, i, i)
	}
	docHTML.WriteString(`</main><div id="summary"></div><button id="go">Go</button><button id="toggle">Toggle</button></body></html>`)
	htmlStr := docHTML.String()

	b.Run("realm_init", func(b *testing.B) {
		tree, err := dom.Parse(strings.NewReader(htmlStr), dom.Limits{})
		if err != nil {
			b.Fatal(err)
		}
		cfg := Config{Location: "https://example.test/app/index.html"}
		host := &nopHost{}
		b.ReportAllocs()
		for b.Loop() {
			s := New(cfg, tree, host)
			s.Close()
		}
	})

	b.Run("classic_parse_eval", func(b *testing.B) {
		tree, err := dom.Parse(strings.NewReader(htmlStr), dom.Limits{})
		if err != nil {
			b.Fatal(err)
		}
		s := New(Config{Location: "https://example.test/app/index.html", Slice: 5 * time.Second}, tree, &nopHost{})
		defer s.Close()
		b.ReportAllocs()
		for b.Loop() {
			if err := s.Eval("https://example.test/app/bundle.js", benchClassicParseEvalSrc); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("pure_js_compute", func(b *testing.B) {
		tree, err := dom.Parse(strings.NewReader(htmlStr), dom.Limits{})
		if err != nil {
			b.Fatal(err)
		}
		s := New(Config{Location: "https://example.test/app/index.html", Slice: 5 * time.Second}, tree, &nopHost{})
		defer s.Close()
		setup := `
			let runs = 0;
			const cache = new Map();
			document.getElementById("go").addEventListener("click", () => {
				const seen = new Set();
				const rows = [];
				for (let i = 0; i < 32; i++) {
					const k = "k" + ((i * 7 + runs) & 31);
					seen.add(k);
					cache.set(k, i + runs);
					rows.push({ k, v: (i * 13) ^ runs });
				}
				rows.sort((a, b) => a.v - b.v);
				const encoded = JSON.stringify({ n: seen.size, top: rows[0], tail: rows[rows.length - 1] });
				const decoded = JSON.parse(encoded);
				const u = new URL("https://example.test/items?count=" + decoded.n + "&top=" + decoded.top.k);
				if (u.searchParams.get("count") !== String(seen.size)) {
					throw new Error("url mismatch");
				}
				Promise.resolve(decoded.n).then((n) => {
					runs += n > 0 ? 1 : 0;
				});
			});
		`
		if err := s.Eval("setup.js", setup); err != nil {
			b.Fatal(err)
		}
		btn := tree.ByID("go").ID()
		b.ReportAllocs()
		for b.Loop() {
			if _, err := s.Dispatch(Event{Type: "click", Target: btn}); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("dom_interaction", func(b *testing.B) {
		tree, err := dom.Parse(strings.NewReader(htmlStr), dom.Limits{})
		if err != nil {
			b.Fatal(err)
		}
		s := New(Config{Location: "https://example.test/app/index.html", Slice: 5 * time.Second}, tree, &nopHost{})
		defer s.Close()
		setup := `
			let mutations = 0;
			const root = document.getElementById("root");
			const summary = document.getElementById("summary");
			const mo = new MutationObserver((records) => { mutations += records.length; });
			mo.observe(root, { childList: true, attributes: true, subtree: true });

			let step = 0;
			document.getElementById("toggle").addEventListener("click", () => {
				step++;
				const cards = document.querySelectorAll("section.card");
				let openCount = 0;
				for (let i = 0; i < cards.length; i++) {
					const card = cards[i];
					const open = ((i + step) & 1) === 0;
					card.classList.toggle("is-open", open);
					card.dataset.open = open ? "1" : "0";
					const body = card.querySelector("p.body");
					if (open) {
						body.removeAttribute("hidden");
						openCount++;
					} else {
						body.setAttribute("hidden", "");
					}
				}
				const badge = document.createElement("span");
				badge.className = "badge";
				badge.textContent = "open:" + openCount;
				root.appendChild(badge);
				root.removeChild(badge);
				summary.innerHTML = "<strong>Open panels:</strong> <em>" + openCount + "</em>";
			});
		`
		if err := s.Eval("dom-setup.js", setup); err != nil {
			b.Fatal(err)
		}
		toggle := tree.ByID("toggle").ID()
		b.ReportAllocs()
		for b.Loop() {
			if _, err := s.Dispatch(Event{Type: "click", Target: toggle}); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkESM(b *testing.B) {
	const pageURL = "https://example.test/app/index.html"
	files := map[string]string{
		"https://example.test/app/shared.mjs": `
			export let ticks = 0;
			export function nextTick(delta) { ticks += delta; return ticks; }
			export function formatLabel(prefix, n) { return prefix + "#" + n; }
		`,
		"https://example.test/app/state.mjs": `
			import { nextTick } from "./shared.mjs";
			export default class PanelState {
				constructor(name) { this.name = name; this.count = nextTick(2); }
				label() { return this.name + ":" + this.count; }
			}
		`,
		"https://example.test/ui/panel.mjs": `
			import PanelState from "../app/state.mjs";
			import { formatLabel } from "../app/shared.mjs";
			export function renderPanel(id) {
				const st = new PanelState(formatLabel("p", id));
				return st.label();
			}
		`,
		"https://example.test/ui/toolbar.mjs": `
			export * as shared from "../app/shared.mjs";
			export { renderPanel as buildPanel } from "./panel.mjs";
		`,
		"https://example.test/app/entry.mjs": `
			import { buildPanel, shared } from "@ui/toolbar.mjs";
			const a = buildPanel(1);
			const b = buildPanel(2);
			if (!import.meta.url.endsWith("/entry.mjs") || shared.ticks !== 4 || a !== "p#1:2" || b !== "p#2:4") {
				throw new Error("bad module graph evaluation");
			}
			globalThis.__esmOut = b;
		`,
	}
	order := []string{
		"https://example.test/app/shared.mjs",
		"https://example.test/app/state.mjs",
		"https://example.test/ui/panel.mjs",
		"https://example.test/ui/toolbar.mjs",
		"https://example.test/app/entry.mjs",
	}

	const classicEquivalent = `
	(() => {
		let ticks = 0;
		function nextTick(delta) { ticks += delta; return ticks; }
		function formatLabel(prefix, n) { return prefix + "#" + n; }
		class PanelState {
			constructor(name) { this.name = name; this.count = nextTick(2); }
			label() { return this.name + ":" + this.count; }
		}
		function renderPanel(id) {
			const st = new PanelState(formatLabel("p", id));
			return st.label();
		}
		const a = renderPanel(1);
		const b = renderPanel(2);
		if (ticks !== 4 || a !== "p#1:2" || b !== "p#2:4") {
			throw new Error("bad classic evaluation");
		}
		globalThis.__esmOut = b;
	})();
	`

	b.Run("module_graph_5", func(b *testing.B) {
		tree, err := dom.Parse(strings.NewReader(`<body><div id="out"></div></body>`), dom.Limits{})
		if err != nil {
			b.Fatal(err)
		}
		newRealm := func() *Sandbox {
			s := New(Config{Location: pageURL, Slice: 5 * time.Second, HeapBudget: 1 << 30}, tree, &nopHost{})
			if err := s.AddImportMap(`{"imports":{"@ui/":"https://example.test/ui/"}}`, pageURL); err != nil {
				b.Fatal(err)
			}
			return s
		}
		s := newRealm()
		defer func() { s.Close() }()

		b.ReportAllocs()
		n := 0
		for b.Loop() {
			if n > 0 && n%64 == 0 {
				b.StopTimer()
				s.Close()
				s = newRealm()
				b.StartTimer()
			}
			n++
			clear(s.modules)
			clear(s.moduleURLs)
			clear(s.moduleEdges)

			reqsByURL := make(map[string][]string, len(order))
			for _, u := range order {
				reqs, err := s.CompileModule(u, u, files[u])
				if err != nil {
					b.Fatal(err)
				}
				reqsByURL[u] = reqs
			}
			for _, u := range order {
				for _, spec := range reqsByURL[u] {
					dep, err := s.ResolveModuleSpecifier(spec, u)
					if err != nil {
						b.Fatal(err)
					}
					if err := s.BindModuleImport(u, spec, dep); err != nil {
						b.Fatal(err)
					}
				}
			}
			var evalErr error
			done := false
			s.EvaluateModule("https://example.test/app/entry.mjs", func(err error) {
				done = true
				evalErr = err
			})
			if !done || evalErr != nil {
				b.Fatalf("done=%v err=%v", done, evalErr)
			}
		}
	})

	b.Run("classic_equivalent", func(b *testing.B) {
		tree, err := dom.Parse(strings.NewReader(`<body><div id="out"></div></body>`), dom.Limits{})
		if err != nil {
			b.Fatal(err)
		}
		s := New(Config{Location: pageURL, Slice: 5 * time.Second}, tree, &nopHost{})
		defer s.Close()
		b.ReportAllocs()
		for b.Loop() {
			if err := s.Eval("https://example.test/app/bundle.js", classicEquivalent); err != nil {
				b.Fatal(err)
			}
		}
	})
}
