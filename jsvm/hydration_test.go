// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"strings"
	"testing"
)

func TestHydrationMarkersAndAttributes(t *testing.T) {
	s, tree, _ := formSandbox(t, `<main id=root data-theme="old"><!--$--><span>hello</span><!--/$--></main>`)
	defer s.Close()
	eventEval(t, s, `
		function check(ok) { if(!ok) throw Error("hydration DOM") }
		const root = document.getElementById("root");
		const marker = root.firstChild, span = marker.nextSibling;
		check(marker.nodeType === 8 && marker.nodeName === "#comment" && marker.data === "$");
		check(span.nodeName === "SPAN" && span.previousSibling === marker && span.nextSibling.data === "/$");
		check(root.children.length === 1 && root.textContent === "hello");
		check(root.innerHTML.includes("<!--$-->"));
		let attrs = root.attributes, theme = attrs.getNamedItem("data-theme");
		root.setAttribute("data-theme","new");
		check(attrs === root.attributes && attrs[1] === theme && theme.value === "new");
		check(root.removeAttributeNode(theme) === theme && theme.ownerElement === null);
		root.setAttribute("data-theme","again");
		check(attrs[1] !== theme);
		try { root.removeAttributeNode(theme); throw Error("accepted stale attr") } catch(e){check(e.name==="NotFoundError")}
		while(attrs.length) root.removeAttributeNode(attrs[0]);
		check(!root.hasAttribute("id"));
	`)
	if strings.Contains(tree.Serialize(), "<!--") {
		t.Fatal("renderer received comment markers")
	}
}

func TestNamedElementsAndComputedRootStyle(t *testing.T) {
	s, _, _ := formSandbox(t, `<main><input name="target"></main>`)
	defer s.Close()
	s.cfg.RootStyleProperty = func(tag, key string) string {
		if tag == "body" && key == "font-size" {
			return "20px"
		}
		return ""
	}
	eventEval(t, s, `
		const named = document.getElementsByName("target");
		const input = named[0];
		if (!(named instanceof NodeList) || named.item(0) !== input) throw Error("name list");
		input.removeAttribute("name");
		if (named.length || named.item(0) !== null) throw Error("stale list");
		const style = getComputedStyle(document.body);
		if (style.fontSize !== "20px" || style.getPropertyValue("font-size") !== "20px") throw Error("root style");
		if (getComputedStyle(input).getPropertyValue("font-size") !== "") throw Error("unavailable child style");
	`)
}

func TestOpenShadowRouteAnnouncer(t *testing.T) {
	s, tree, _ := formSandbox(t, `<main></main>`)
	defer s.Close()
	eventEval(t, s, `
		const host = document.createElement("route-announcer");
		const root = host.attachShadow({mode:"open"});
		const alert = document.createElement("div");
		alert.id = "status";
		root.appendChild(alert);
		document.body.appendChild(host);
		function check(v){if(!v)throw Error("shadow DOM")}
		check(root.host===host && root.mode==="open" && host.shadowRoot===root && root.nodeType===11);
		check(alert.getRootNode()===root && alert.getRootNode({composed:true})===document && alert.isConnected);
		check(root.querySelector("#status")===alert && document.querySelector("#status")===null && host.children.length===0);
		for (const op of [()=>root.appendChild(host), ()=>host.appendChild(root), ()=>host.attachShadow({mode:"open"})]) {
			let failed=false; try{op()}catch{failed=true} check(failed);
		}
		host.remove();
		check(!alert.isConnected && alert.getRootNode({composed:true})===host);
		document.body.appendChild(host);
		alert.textContent="private announcement";
	`)
	if strings.Contains(tree.Serialize(), "private announcement") {
		t.Fatal("shadow content leaked into the light DOM")
	}
}

func TestSuspenseTemplateDataset(t *testing.T) {
	s, _, _ := formSandbox(t, `<main><!--$!--><template data-dgst="BAILOUT_TO_CLIENT_SIDE_RENDERING"></template><!--/$--></main>`)
	defer s.Close()
	eventEval(t, s, `
        const t = document.querySelector("main").firstChild.nextSibling;
        const data = t.dataset;
        function check(ok) { if (!ok) throw Error("dataset"); }
        check(data === t.dataset && data.dgst === "BAILOUT_TO_CLIENT_SIDE_RENDERING");
        data.someKey = 42;
        check(t.getAttribute("data-some-key") === "42" && Object.keys(data).includes("someKey"));
        t.setAttribute("data-some-key", "changed");
        check(data.someKey === "changed" && data["some-key"] === undefined);
        delete data.someKey;
        check(!t.hasAttribute("data-some-key"));
        let error;
        try {data["some-key"] = "bad"} catch(e) {error = e.name}
        check(error === "SyntaxError");
    `)
}

func TestFormRendersSVGAfterHTMLResponse(t *testing.T) {
	s, tree, _ := formSandbox(t, "<main id=notice></main>")
	defer s.Close()
	if err := s.vm.Set("response", s.responseObject(FetchResponse{Status: 404, Body: "<!doctype html>page missing"}, "POST")); err != nil {
		t.Fatal(err)
	}
	eventEval(t, s, `
		const ns = "http://www.w3.org/2000/svg";
		const notice = document.getElementById("notice");
		let errorName;
		response.json().catch(error => {
			errorName = error.name;
			const svg = document.createElementNS(ns, "svg");
			const path = document.createElementNS(ns, "path");
			svg.setAttribute("viewBox", "0 0 20 20");
			path.setAttribute("d", "M0 0L20 20");
			svg.appendChild(path);
			notice.appendChild(svg);
		});
	`)
	eventEval(t, s, `
		assert(errorName === "SyntaxError", "HTML rejected as JSON");
		const icon = notice.firstChild;
		assert(icon.namespaceURI === ns && icon.tagName === "svg");
		assert(icon.firstChild.localName === "path");
		assert(notice.namespaceURI === "http://www.w3.org/1999/xhtml");
		const gradient = document.createElementNS(ns, "linearGradient");
		assert(gradient.nodeName === "linearGradient");
	`)
	if markup := tree.Serialize(); !strings.Contains(markup, `viewBox="0 0 20 20"`) || !strings.Contains(markup, `d="M0 0L20 20"`) {
		t.Fatalf("missing SVG feedback: %s", markup)
	}
}
