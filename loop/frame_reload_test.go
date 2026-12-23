// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"nimbleterminal.dev/ntbrowser/dom"
	"nimbleterminal.dev/ntbrowser/profile"
)

// frameSite serves an iframe's documents and counts the requests for each
// address. /moved redirects to /child.
type frameSite struct {
	*httptest.Server
	sync.Mutex
	hits  map[string]int
	child string
}

func newFrameSite(t *testing.T, child string) *frameSite {
	s := &frameSite{hits: map[string]int{}, child: child}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.Lock()
		s.hits[r.URL.RequestURI()]++
		n := s.hits["/child"]
		s.Unlock()
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, "/child", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, "<script>const n = %d;</script>%s", n, s.child)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *frameSite) count(address string) int {
	s.Lock()
	defer s.Unlock()
	return s.hits[address]
}

func reloadProfile(nav profile.ScriptNavigation) profile.Profile {
	p := externalProfile
	p.Frames = profile.FramesOrigin
	p.Navigate = profile.NavFree
	p.ScriptNavigation = nav
	return p
}

func TestFrameReloadsItself(t *testing.T) {
	for _, nav := range []profile.ScriptNavigation{profile.ScriptNavConfirm, profile.ScriptNavOrigin} {
		for _, src := range []string{"/child", "/moved"} {
			t.Run(string(nav)+src, func(t *testing.T) {
				site := newFrameSite(t, `<script>
parent.postMessage('document ' + n + ' at ' + innerWidth + 'x' + innerHeight, '*');
if (n === 1) { const t = setInterval(() => { if (innerHeight === 200) { clearInterval(t); location.reload() } }, 10) }
</script>`)
				l, sink, f := scriptTestLoop(t, reloadProfile(nav), site.URL)
				l.LoadPage(`<style>body{margin:0}</style><iframe id=f style="width:100%;height:200px" src="`+src+`"></iframe><script>
const f = document.getElementById('f'), before = f.outerHTML; let changes = 0;
new MutationObserver(() => changes++).observe(f, {attributes: true});
new MutationObserver(() => changes++).observe(document.body, {childList: true, subtree: true, attributes: true});
addEventListener('message', e => {
 console.log(e.data);
 if (e.data.startsWith('document 2')) setTimeout(() => console.log('changes ' + changes + ' ' + (f.outerHTML === before)), 50);
});</script>`, site.URL+"/", f)
				waitLog(t, sink, "document 2 at 400x200")
				waitLog(t, sink, "changes 0 true")
				if n := site.count("/child"); n != 2 {
					t.Errorf("the child was fetched %d times", n)
				}
				if n := site.count("/moved"); n > 1 {
					t.Errorf("the address before the redirect was fetched %d times", n)
				}
				if n := site.count("/"); n != 0 {
					t.Errorf("the page was fetched into the iframe")
				}
			})
		}
	}
}

// A message that is on its way when the document goes is not for the next one.
func TestFrameReloadDropsMessages(t *testing.T) {
	site := newFrameSite(t, `<script>addEventListener('message', e => parent.postMessage('heard by ' + n, '*')); parent.postMessage('document ' + n, '*')</script>`)
	l, sink, f := scriptTestLoop(t, reloadProfile(profile.ScriptNavConfirm), site.URL)
	l.LoadPage(`<iframe id=f src="/child"></iframe><script>addEventListener('message', e => console.log(e.data))</script>`, site.URL+"/", f)
	waitLog(t, sink, "document 1")
	failed := make(chan error, 1)
	l.post(func() {
		_ = l.page.Sandbox.Eval("send.js", `document.getElementById('f').contentWindow.postMessage('for the first', '*')`)
		for _, frame := range l.page.frames {
			failed <- l.reloadFrame(l.page, frame, site.URL+"/child")
		}
	})
	if err := <-failed; err != nil {
		t.Fatal(err)
	}
	waitLog(t, sink, "document 2")
	l.post(func() {
		_ = l.page.Sandbox.Eval("send.js", `document.getElementById('f').contentWindow.postMessage('for the second', '*')`)
	})
	waitLog(t, sink, "heard by 2")
	noMessage(t, sink, 100*time.Millisecond, isLogWith("heard by"))
}

func isLogWith(text string) func(tea.Msg) bool {
	return func(m tea.Msg) bool { log, ok := m.(LogMsg); return ok && strings.Contains(log.Line, text) }
}

func TestFrameReloadRefused(t *testing.T) {
	const reload = `<script>parent.postMessage('document ' + n, '*'); setTimeout(() => { try { %s } catch (e) { parent.postMessage('refused ' + e.name, '*') } }, 30)</script>`
	allowlist := reloadProfile(profile.ScriptNavConfirm)
	allowlist.Navigate = profile.NavAllowlist
	for name, c := range map[string]struct {
		p       profile.Profile
		frame   string // attributes
		inline  bool   // the document is in the page
		request string
	}{
		"another path":        {p: reloadProfile(profile.ScriptNavConfirm), request: `location.href = '/other'`},
		"another query":       {p: reloadProfile(profile.ScriptNavConfirm), request: `location.search = '?again'`},
		"opaque":              {p: reloadProfile(profile.ScriptNavConfirm), frame: `sandbox="allow-scripts"`, request: `location.reload()`},
		"navigate=allowlist":  {p: allowlist, request: `location.reload()`},
		"off":                 {p: reloadProfile(profile.ScriptNavOff), request: `location.reload()`},
		"srcdoc":              {p: reloadProfile(profile.ScriptNavConfirm), inline: true, request: `location.reload()`},
		"srcdoc under origin": {p: reloadProfile(profile.ScriptNavOrigin), inline: true, request: `location.reload()`},
	} {
		t.Run(name, func(t *testing.T) {
			child := fmt.Sprintf(reload, c.request)
			site := newFrameSite(t, child)
			l, sink, f := scriptTestLoop(t, c.p, site.URL)
			frame := `src="/child"`
			if c.inline {
				frame = `srcdoc="` + html.EscapeString("<script>const n = 1</script>"+child) + `"`
			}
			l.LoadPage(`<iframe id=f `+c.frame+` `+frame+`></iframe><script>addEventListener('message', e => console.log(e.data))</script>`, site.URL+"/", f)
			deadline := time.After(patience)
			for refused := false; !refused; {
				select {
				case m := <-sink:
					log, _ := m.(LogMsg)
					refused = log.Line == "refused SecurityError" || strings.Contains(log.Line, "iframe script navigation denied")
				case <-deadline:
					t.Fatal("the request was not refused")
				}
			}
			noMessage(t, sink, 100*time.Millisecond, isLogWith("document "))
			want := 1
			if c.inline {
				want = 0
			}
			if n := site.count("/child"); n != want || site.count("/") != 0 || site.count("/other") != 0 || site.count("/child?again") != 0 {
				t.Fatalf("requests: %v", site.hits)
			}
		})
	}

	// An iframe without an address of its own reports its page's.
	for _, src := range []string{``, `src=""`, `src="about:blank"`} {
		l, _, f := scriptTestLoop(t, reloadProfile(profile.ScriptNavOrigin), "https://example.test")
		l.LoadPage(`<iframe id=f `+src+`></iframe>`, "https://example.test/", f)
		waitChild(t, l)
		errs := make(chan error, 1)
		l.post(func() {
			for _, frame := range l.page.frames {
				errs <- l.reloadFrame(l.page, frame, "https://example.test/")
			}
		})
		if err := <-errs; err == nil {
			t.Fatalf("an iframe with %q loads its page into itself", src)
		}
	}
}

// waitChild waits until the page's iframe runs its document.
func waitChild(t *testing.T, l *Loop) {
	t.Helper()
	for deadline := time.Now().Add(patience); ; time.Sleep(5 * time.Millisecond) {
		ready := make(chan bool, 1)
		l.post(func() {
			ok := false
			if l.page != nil {
				dom.Walk(l.page.Tree.Root(), func(n *dom.Node) {
					f := l.page.frames[n.ID()]
					ok = ok || f != nil && f.child != nil && f.child.page != nil
				})
			}
			ready <- ok
		})
		if <-ready {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the iframe never loaded")
		}
	}
}

func TestFrameReloadIsRare(t *testing.T) {
	site := newFrameSite(t, `<p>child`)
	l, _, f := scriptTestLoop(t, reloadProfile(profile.ScriptNavConfirm), site.URL)
	l.LoadPage(`<iframe id=f src="/child"></iframe>`, site.URL+"/", f)
	reload := func() error {
		waitChild(t, l)
		errs := make(chan error, 1)
		l.post(func() {
			for _, frame := range l.page.frames {
				errs <- l.reloadFrame(l.page, frame, site.URL+"/child")
			}
		})
		return <-errs
	}
	if err := reload(); err != nil {
		t.Fatal(err)
	}
	if err := reload(); err == nil {
		t.Fatal("reloaded again at once")
	}
	defer func(d time.Duration) { frameReloadEvery = d }(frameReloadEvery)
	frameReloadEvery = 0
	n := 0
	for reload() == nil {
		if n++; n > maxFrameLoads {
			t.Fatal("no limit")
		}
	}
	loads := make(chan int, 1)
	l.post(func() { loads <- l.cfg.frameHub.loads })
	if got := <-loads; got != maxFrameLoads {
		t.Fatalf("stopped after %d loads", got)
	}
}

func TestTopPageReloadStillAsks(t *testing.T) {
	l, sink, f := scriptTestLoop(t, reloadProfile(profile.ScriptNavConfirm), "https://example.test")
	l.LoadPage(`<p>page<script>setTimeout(() => location.reload(), 20)</script>`, "https://example.test/", f)
	deadline := time.After(patience)
	for {
		select {
		case m := <-sink:
			if v, ok := m.(ScriptNavigateMsg); ok {
				if v.Mode != "reload" || v.Href != "https://example.test/" {
					t.Fatalf("%+v", v)
				}
				return // the app asks, as for any script navigation
			}
		case <-deadline:
			t.Fatal("the app was not asked")
		}
	}
}
