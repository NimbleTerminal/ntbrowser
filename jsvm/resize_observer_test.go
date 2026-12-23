// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"fmt"
	"image"
	"runtime"
	"strings"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrowser/dom"
)

// resizeSandbox lays elements out from sizes, by id, as the loop's last frame
// would: only attached elements that the tree was asked to measure have one.
func resizeSandbox(t *testing.T, src string, sizes map[string]image.Point) (*Sandbox, *dom.Tree) {
	t.Helper()
	tree, err := dom.Parse(strings.NewReader(src), dom.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Slice: 5 * time.Second, ClientRect: func(id dom.NodeID) (image.Rectangle, bool) {
		tree.Serialize() // a frame notes what is to be measured
		for _, measured := range tree.MeasurementIDs() {
			if measured == id {
				name, _ := tree.Node(id).Attr("id")
				return image.Rectangle{Max: sizes[name]}.Add(image.Pt(7, 9)), true
			}
		}
		return image.Rectangle{}, false
	}}
	s := New(cfg, tree, &nopHost{})
	t.Cleanup(s.Close)
	imageEval(t, s, `globalThis.log = []; globalThis.$ = id => document.getElementById(id);
		globalThis.ro = new ResizeObserver((entries, self) => log.push(entries.map(e => e.target.id + "=" + e.contentRect.width + "x" + e.contentRect.height).join("+") + (self === ro ? "" : "?")));
		globalThis.fails = f => { try { f(); return "ok" } catch (e) { return e.name } };`)
	return s, tree
}

func deliver(t *testing.T, s *Sandbox) string {
	t.Helper()
	if err := s.DeliverResizes(); err != nil {
		t.Fatal(err)
	}
	got := evalString(t, s, `log.join()`)
	imageEval(t, s, `log.length = 0`)
	return got
}

func TestResizeObserver(t *testing.T) {
	sizes := map[string]image.Point{"a": {100, 50}, "b": {}}
	s, _ := resizeSandbox(t, `<p id=a>x</p><p id=b>y</p>`, sizes)
	imageEval(t, s, `ro.observe($("a")); ro.observe($("a")); ro.observe($("b"), { box: "border-box" })`)
	if got := evalString(t, s, `log.length`); got != "0" {
		t.Fatal("reported before a layout")
	}
	for i, step := range []struct {
		a, b image.Point
		want string
	}{
		{image.Pt(100, 50), image.Point{}, "a=100x50"}, // an empty box has nothing to report
		{image.Pt(100, 50), image.Point{}, ""},
		{image.Pt(120, 50), image.Pt(5, 6), "a=120x50+b=5x6"},
		{image.Pt(120, 50), image.Point{}, "b=0x0"},
	} {
		sizes["a"], sizes["b"] = step.a, step.b
		if got := deliver(t, s); got != step.want {
			t.Fatalf("step %d: %q, want %q", i, got, step.want)
		}
	}
	sizes["a"] = image.Pt(1, 1)
	sizes["a"] = image.Pt(30, 40) // two changes before a frame are one
	imageEval(t, s, `new ResizeObserver(es => { const e = es[0]; log.push(JSON.stringify([e.contentRect, e.borderBoxSize, e.contentBoxSize, Array.isArray(e.borderBoxSize), e instanceof ResizeObserverEntry])) }).observe($("a"))`)
	want := `a=30x40,[{"x":0,"y":0,"width":30,"height":40,"top":0,"right":30,"bottom":40,"left":0},[{"inlineSize":30,"blockSize":40}],[{"inlineSize":30,"blockSize":40}],true,true]`
	if got := deliver(t, s); got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	for src, want := range map[string]string{
		`fails(() => new ResizeObserver())`:                          "TypeError",
		`fails(() => ro.observe({}))`:                                "TypeError",
		`fails(() => ro.observe($("a").firstChild))`:                 "TypeError",
		`fails(() => ResizeObserver.prototype.disconnect.call({}))`:  "TypeError",
		`fails(() => { ro.unobserve(document.createElement("i")) })`: "ok",
		`Object.prototype.toString.call(ro)`:                         "[object ResizeObserver]",
	} {
		if got := evalString(t, s, src); got != want {
			t.Errorf("%s = %q, want %q", src, got, want)
		}
	}
}

func TestResizeObserverLimits(t *testing.T) {
	s, _ := resizeSandbox(t, `<p id=a>x</p>`, nil)
	got := evalString(t, s, `(() => { const all = []; for (let i = 0; i < 64; i++) { const o = new ResizeObserver(() => {}); o.observe($("a")); all.push(o) }
		const one = fails(() => new ResizeObserver(() => {}).observe($("a")));
		all[5].disconnect(); const again = fails(() => ro.observe($("a")));
		all.forEach(o => o.disconnect()); ro.disconnect();
		const kids = []; for (let i = 0; i < 129; i++) { const p = document.createElement("p"); document.body.appendChild(p); kids.push(p) }
		kids.slice(0, 128).forEach(p => ro.observe(p));
		return [one, again, fails(() => ro.observe(kids[128])), fails(() => ro.observe(kids[0]))].join() })()`)
	if got != "QuotaExceededError,ok,QuotaExceededError,ok" {
		t.Fatal(got)
	}
}

func TestResizeObserverFreesPlaces(t *testing.T) {
	for name, free := range map[string]string{
		"unobserve":  `kids.forEach(p => ro.unobserve(p))`,
		"disconnect": `ro.disconnect()`,
		"remove":     `kids.forEach(p => p.remove())`, // script still holds them
	} {
		t.Run(name, func(t *testing.T) {
			s, tree := resizeSandbox(t, `<p id=a>x</p>`, nil)
			imageEval(t, s, `globalThis.make = n => Array.from({ length: n }, () => document.body.appendChild(document.createElement("p")));
				globalThis.kids = make(128); kids.forEach(p => ro.observe(p));`)
			imageEval(t, s, free)
			deliver(t, s)
			imageEval(t, s, `globalThis.more = make(128); globalThis.second = new ResizeObserver(() => {}); more.forEach(p => second.observe(p));
				globalThis.asked = make(100); asked.forEach(p => p.getBoundingClientRect());`)
			tree.Serialize()
			if got := len(tree.MeasurementIDs()); got != 228 {
				t.Fatalf("%d elements are measured, want 128 observed and 100 asked for", got)
			}
		})
	}
}

func TestResizeObserverSharesElements(t *testing.T) {
	sizes := map[string]image.Point{"a": {10, 10}, "b": {20, 20}}
	s, tree := resizeSandbox(t, `<p id=a>x</p><p id=b>y</p>`, sizes)
	imageEval(t, s, `globalThis.two = new ResizeObserver(es => log.push("two:" + es[0].contentRect.width));
		ro.observe($("a")); two.observe($("a")); $("b").getBoundingClientRect(); ro.observe($("b"));`)
	if got := deliver(t, s); got != "a=10x10+b=20x20,two:10" {
		t.Fatal(got)
	}
	imageEval(t, s, `ro.unobserve($("a")); ro.unobserve($("b"))`)
	sizes["a"], sizes["b"] = image.Pt(11, 10), image.Pt(21, 20)
	if got := deliver(t, s); got != "two:11" {
		t.Fatal(got)
	}
	tree.Serialize()
	if got := len(tree.MeasurementIDs()); got != 2 {
		t.Fatalf("%d elements measured, want the observed one and the one script asked about", got)
	}
}

func TestResizeObserverReattach(t *testing.T) {
	s, tree := resizeSandbox(t, `<div id=home><p id=a>x</p></div>`, map[string]image.Point{"a": {10, 10}})
	imageEval(t, s, `globalThis.kept = $("a"); kept.mark = 1; ro.observe(kept)`)
	if got := deliver(t, s); got != "a=10x10" {
		t.Fatal(got)
	}
	imageEval(t, s, `kept.remove()`)
	for i, want := range []string{"a=0x0", ""} {
		if got := deliver(t, s); got != want {
			t.Fatalf("removed, frame %d: %q", i, got)
		}
	}
	imageEval(t, s, `$("home").appendChild(kept)`)
	if got := deliver(t, s) + deliver(t, s); got != "a=10x10" {
		t.Fatal(got)
	}
	// An element that script dropped after its removal is not kept for the observer.
	before := tree.Live()
	imageEval(t, s, `kept.remove(); kept = null`)
	deliver(t, s)
	for range 20 {
		runtime.GC()
		imageEval(t, s, ``)
		if tree.Live() < before {
			deliver(t, s)
			return
		}
	}
	t.Fatal("the observer kept a dropped element")
}

// The target a page gets back is the very object it observed.
func TestResizeObserverKeepsTheTarget(t *testing.T) {
	s, _ := resizeSandbox(t, `<p id=a>x</p>`, map[string]image.Point{"a": {10, 10}})
	imageEval(t, s, `(() => { const names = new WeakMap(); names.set($("a"), "mine"); new ResizeObserver(es => log.push(names.get(es[0].target))).observe($("a")) })()`)
	runtime.GC()
	runtime.GC()
	if got := deliver(t, s); got != "mine" {
		t.Fatal(got)
	}
}

func TestResizeObserverCallbacks(t *testing.T) {
	sizes := map[string]image.Point{"a": {10, 10}}
	s, _ := resizeSandbox(t, `<p id=a>x</p>`, sizes)
	imageEval(t, s, `globalThis.late = new ResizeObserver(() => log.push("late"));
		new ResizeObserver(() => { log.push("first"); late.disconnect(); throw new Error("mine") }).observe($("a"));
		late.observe($("a")); ro.observe($("a"));`)
	if got := deliver(t, s); got != "first,a=10x10" { // a throw does not stop the others, a disconnect does
		t.Fatal(got)
	}
	imageEval(t, s, `ro.disconnect(); new ResizeObserver(() => { for (;;) {} }).observe($("a"))`)
	sizes["a"] = image.Pt(11, 10)
	if err := s.DeliverResizes(); err == nil || !strings.Contains(err.Error(), "strike") {
		t.Fatal(fmt.Sprint("an endless callback: ", err))
	}
}
