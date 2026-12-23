// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"strings"
	"testing"
)

func TestFormData(t *testing.T) {
	s, _, _ := formSandbox(t, `<form id=f>
		<input name=text value=one><input name=off value=no disabled><input value=unnamed>
		<input type=checkbox name=box checked><input type=checkbox name=box2>
		<select name=pick><option>x</option><option selected value=yy>y</option></select>
		<textarea name=area>a
b</textarea><button name=go value=1>Go</button></form><input name=outside value=in form=f>`)
	defer s.Close()
	for src, want := range map[string]string{
		`(() => { const d = new FormData(); d.append("a", 1); d.append("b", "2"); d.append("a", "3"); return [d.get("a"), d.getAll("a"), d.get("none"), d.has("b"), d.has("c")].join("|") })()`: "1|1,3||true|false",
		`(() => { const d = new FormData(); d.append("a", 1); d.append("b", 2); d.append("a", 3); d.set("a", 4); d.set("c", 5); return [...d].map(p => p.join("=")).join() })()`:                "a=4,b=2,c=5",
		`(() => { const d = new FormData(); d.append("a", 1); d.append("b", 2); d.append("a", 3); d.delete("a"); return [...d.keys()] + ";" + [...d.values()] })()`:                             "b;2",
		`(() => { const d = new FormData(), out = []; d.append("k", "v"); d.forEach(function (v, k, o) { out.push(v, k, o === d, this.x) }, { x: 9 }); return out.join() })()`:                  "v,k,true,9",
		`JSON.stringify([...new FormData($("f")).entries()])`:                                   `[["text","one"],["box","on"],["pick","yy"],["area","a\r\nb"],["outside","in"]]`,
		`Object.prototype.toString.call(new FormData()) + (new FormData() instanceof FormData)`: "[object FormData]true",
		`fails(() => new FormData($("f").firstElementChild))`:                                   "TypeError",
		`fails(() => new FormData({}))`:                                                         "TypeError",
		`fails(() => FormData.prototype.get.call({}, "a"))`:                                     "TypeError",
		`(() => { const d = new FormData(); for (let i = 0; i < 4096; i++) d.append("k", ""); return fails(() => d.append("k", "")) + [...d].length })()`:                                       "QuotaExceededError4096",
		`(() => { const d = new FormData(), big = "x".repeat(1 << 20); d.append("", big.slice(2)); return fails(() => d.append("a", "")) + fails(() => d.set("", big)) + d.get("").length })()`: "QuotaExceededErrorQuotaExceededError1048574",
	} {
		if got := evalString(t, s, helpers+src+`)()`); got != want {
			t.Errorf("%s\n got %q\nwant %q", src, got, want)
		}
	}
}

type fetchCounter struct {
	nopHost
	fetches int
}

func (h *fetchCounter) Fetch(r FetchRequest, done func(FetchResponse, error)) error {
	h.fetches++
	return nil
}

func TestFetchRefusesFormData(t *testing.T) {
	s, tree, _ := formSandbox(t, `<p>x</p>`)
	s.Close()
	h := &fetchCounter{}
	s = New(Config{}, tree, h)
	defer s.Close()
	imageEval(t, s, `globalThis.got = ""; fetch("/x", { method: "POST", body: new FormData() }).catch(e => { got = e.name + ": " + e.message })`)
	if got := evalString(t, s, `got`); !strings.HasPrefix(got, "TypeError: ") || !strings.Contains(got, "FormData") {
		t.Fatalf("%q", got)
	}
	if h.fetches != 0 {
		t.Fatal("the request was sent")
	}
	imageEval(t, s, `fetch("/x", { method: "POST", body: "a=1" })`)
	if h.fetches != 1 {
		t.Fatal("a string body no longer works")
	}
}
