// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrowser/profile"
)

// leakFiles all hold the same private word, WATERMARK, each in its own way.
// A new kind of file that a page can load belongs here.
var leakFiles = map[string][2]string{
	"/word.txt":  {"text/javascript", `WATERMARK`},
	"/words.txt": {"text/javascript", "ok = 1;\nWATERMARK and more"},
	"/value.js":  {"text/javascript", `throw { token: "WATERMARK", toString() { return this.token } }`},
	"/module.js": {"text/javascript", `export const token = "WATERMARK"; export default { token }`},
	"/data.json": {"application/json", `{ "token": "WATERMARK" }`},
	"/page.html": {"text/html", `<!doctype html><title>WATERMARK</title><p id="WATERMARK">WATERMARK</p>`},
	"/style.css": {"text/css", `.WATERMARK { color: red }`},
	"/image.svg": {"image/svg+xml", `<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><title>WATERMARK</title></svg>`},
	"/moved":     {"", "/word.txt?WATERMARK"},
	"/not-here":  {"text/plain", `WATERMARK`},
}

// leakPage tries to load one file in every way it can, and looks for the
// private word in everything it is handed: events, values, rejections and the
// elements themselves. A new way to load something belongs in tags, in calls
// or in a module of its own; a new event in events.
const leakPage = `<!doctype html><body><script>
	const word = "WATER" + "MARK", say = line => (parent === window ? console.log(line) : parent.postMessage(line, "*"));
	const saw = (where, value) => {
		const seen = new Set([window, document]);
		const look = (v, path, depth) => {
			if (typeof v === "string" && v.includes(word)) return say("READ " + path);
			if (v === null || typeof v !== "object" && typeof v !== "function" || depth > 4 || seen.has(v)) return;
			if (depth > 0 && "nodeType" in v) return; // the elements have their own turn
			seen.add(v);
			if (v instanceof Error) try { look(String(v), path, depth) } catch (e) {}
			for (let o = v; o && o !== Object.prototype && o !== Function.prototype; o = Object.getPrototypeOf(o))
				for (const k of Object.getOwnPropertyNames(o)) try { look(v[k], path + "." + k, depth + 1) } catch (e) {}
		};
		look(value, where, 0);
	};
	saw("self-check", { nested: [word] });

	const events = ("abort beforetoggle blur cancel canplay canplaythrough change click close cuechange durationchange emptied ended error focus " +
		"hashchange input invalid languagechange load loadeddata loadedmetadata loadend loadstart message messageerror offline online pagehide pageshow " +
		"pause play playing popstate progress ratechange readystatechange rejectionhandled reset resize scroll securitypolicyviolation seeked seeking " +
		"select slotchange stalled storage submit suspend timeout timeupdate toggle unhandledrejection volumechange waiting").split(" ");
	// Capturing on the document sees the events of every element in it.
	const listen = (target, name, types) => types.forEach(type => {
		target.addEventListener(type, e => saw(name + " event " + type, e), true);
		if (target === window) window["on" + type] = (...args) => saw("window.on" + type, args);
	});
	listen(window, "window", events);
	listen(document, "document", events);

	const file = "FILE", waits = [];
	const tags = "script script:module img iframe link:stylesheet link:preload link:modulepreload video audio source track embed object input:image".split(" ");
	const elements = tags.map(tag => {
		const [name, kind] = tag.split(":"), el = document.createElement(name);
		if (kind) el.setAttribute(name === "link" ? "rel" : "type", kind);
		el.setAttribute(name === "link" ? "href" : name === "object" ? "data" : "src", file);
		document.body.append(el);
		return [tag, el];
	});
	const calls = {
		fetch: async () => { const r = await fetch(file); saw("fetch response", r); saw("fetch text", await r.text()) },
		image: () => { const i = new Image(); listen(i, "new Image", ["load", "error"]); i.src = file; elements.push(["new Image", i]) },
		"import()": async () => saw("import()", await import(file)),
	};
	for (const [name, call] of Object.entries(calls)) waits.push((async () => call())().catch(e => saw(name + " rejection", e)));

	addEventListener("load", async () => {
		await Promise.all(waits);
		await new Promise(r => setTimeout(r, 50));
		for (const [name, el] of elements) {
			await new Promise(r => setTimeout(r)); // a frame's script gets 50 ms at a time
			saw(name + " element", el);
			try { saw(name + " document", el.contentDocument.documentElement.outerHTML) } catch (e) {}
			try { saw(name + " rules", [...el.sheet.cssRules].map(r => r.cssText)) } catch (e) {}
		}
		saw("page markup", document.documentElement.outerHTML);
		try { saw("performance entries", performance.getEntries()) } catch (e) {}
		say("END");
	});
	</script>
	<script src="FILE"></script>
	<script type="module" src="FILE"></script>
	<script type="module">import * as all from "FILE"; saw("import", all)</script>
	<script type="module">import d from "FILE" with { type: "json" }; saw("import as JSON", d)</script>
</body>`

// leakReads returns where a page found the private word in a file. The page is
// at site, or in a sandboxed frame of it, which is a stranger to every site.
func leakReads(t *testing.T, site, file string, sandboxed bool) (reads []string) {
	t.Helper()
	p := externalProfile
	p.Frames, p.ScriptSources, p.DynamicCode = profile.FramesAny, profile.ScriptSourcesAny, profile.DynamicOn
	page := strings.ReplaceAll(leakPage, "FILE", file)
	if sandboxed {
		page = `<!doctype html><body><script>addEventListener("message", e => console.log(e.data))</script><iframe sandbox="allow-scripts" srcdoc="` + html.EscapeString(page) + `"></iframe></body>`
	}
	l, sink, f := scriptTestLoopSlice(t, p, site, 5*time.Second)
	l.LoadPage(page, site+"/", f)
	var all []string
	for deadline := time.After(patience); ; {
		select {
		case <-deadline:
			t.Fatalf("the page never finished:\n%s", strings.Join(all, "\n"))
		case m := <-sink:
			lm, ok := m.(LogMsg)
			if !ok {
				continue
			}
			all = append(all, lm.Level+": "+lm.Line)
			if where, ok := strings.CutPrefix(lm.Line, "READ "); ok && !slices.Contains(reads, where) {
				reads = append(reads, where)
			}
			if lm.Line == "END" {
				if len(reads) == 0 || !strings.HasPrefix(reads[0], "self-check") {
					t.Fatalf("the page can't find the word even in its own object:\n%s", strings.Join(all, "\n"))
				}
				return reads[1:]
			}
		}
	}
}

// TestPageCannotReadWhatItMayOnlyUse loads private files in every way a page
// can, and fails if any of their content reaches the page. A page may run a
// script, or show an image or a frame, that it isn't allowed to read. The
// console may quote the content: only the reader sees it.
func TestPageCannotReadWhatItMayOnlyUse(t *testing.T) {
	// serve returns a site with the files; consent is their
	// Access-Control-Allow-Origin, where SITE is the site itself.
	serve := func(t *testing.T, consent string) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if consent != "" {
				w.Header().Set("Access-Control-Allow-Origin", strings.Replace(consent, "SITE", "http://"+r.Host, 1))
			}
			file, ok := leakFiles[r.URL.Path]
			if ok && file[0] == "" {
				http.Redirect(w, r, file[1], http.StatusFound)
				return
			}
			w.Header().Set("Content-Type", file[0])
			if !ok || r.URL.Path == "/not-here" {
				w.WriteHeader(http.StatusNotFound)
			}
			fmt.Fprint(w, file[1])
		}))
		t.Cleanup(server.Close)
		return server.URL
	}
	for _, tc := range []struct {
		name, consent string
		sandboxed     bool
	}{
		{"another site's file", "", false},
		{"another site's file shared with a third site", "http://third.test", false},
		{"its own site's file in a sandboxed frame", "", true},
		{"its own site's file in a sandboxed frame, shared with that site", "SITE", true},
	} {
		for path := range leakFiles {
			t.Run(tc.name+path, func(t *testing.T) {
				files := serve(t, tc.consent)
				site := "http://page.test"
				if tc.sandboxed {
					site = files
				}
				if reads := leakReads(t, site, files+path, tc.sandboxed); len(reads) != 0 {
					t.Errorf("a page may use %s here but not read it (AGENTS.md, \"What a page may learn\"), and it read the content in:\n\t%s", path, strings.Join(reads, "\n\t"))
				}
			})
		}
	}
	// The same page does find the word where it may read it.
	for path, want := range map[string][]string{"/data.json": {"fetch text", "import as JSON.token"}, "/module.js": {"import.token", "import().token"}} {
		t.Run("its own site's file"+path, func(t *testing.T) {
			site := serve(t, "")
			reads := leakReads(t, site, site+path, false)
			for _, where := range want {
				if !slices.Contains(reads, where) {
					t.Errorf("read in %q, want %q among them", reads, where)
				}
			}
		})
	}
}
