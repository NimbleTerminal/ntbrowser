// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"fmt"
	"html"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// focusOn presses a key until what has the focus is called label.
func (r *liveRig) focusOn(k tea.KeyPressMsg, label string) {
	r.t.Helper()
	r.until("focus on "+label, func() bool {
		if r.m.focus.Source != "" && r.m.label() == label {
			return true
		}
		if r.m.frameInputReady() {
			r.key(k)
			r.idle(40 * time.Millisecond)
		}
		return r.m.focus.Source != "" && r.m.label() == label
	})
}

// press presses a key as a reader does: again, if the page or an iframe was
// being repainted and nothing came of it.
func (r *liveRig) press(k tea.KeyPressMsg, what string, done func() bool) {
	r.t.Helper()
	again := time.Time{}
	r.until(k.String()+": "+what, func() bool {
		if !done() && r.m.frameInputReady() && time.Now().After(again) {
			r.key(k)
			again = time.Now().Add(300 * time.Millisecond)
		}
		return done()
	})
}

// pressLog presses a key until the console has a line, and takes it away.
func (r *liveRig) pressLog(k tea.KeyPressMsg, line string) {
	r.t.Helper()
	is := func(l string) bool { return strings.TrimPrefix(l, "iframe: ") == line }
	r.press(k, line, func() bool { return slices.ContainsFunc(r.logs, is) })
	r.idle(50 * time.Millisecond)
	r.logs = slices.DeleteFunc(r.logs, is)
}

func TestFrameKeysInApp(t *testing.T) {
	t.Parallel()
	for _, glynx := range []bool{false, true} {
		t.Run(fmt.Sprintf("glynx=%v", glynx), func(t *testing.T) {
			t.Parallel()
			// Both documents have an element b, and the ids that the tree makes up
			// for the others are the same as well.
			inner := `<button id=b aria-label="Press&#27;[31m me">x</button><button aria-label=Field>y</button><input type=password id=t aria-label=Secret value=hunter2>
<div style="height:3000px">long</div><script>
document.getElementById('b').onclick = () => console.log('inner click');
document.querySelectorAll('button')[1].onclick = () => document.getElementById('t').focus();
addEventListener('scroll', () => console.log('inner scroll'));
addEventListener('keydown', e => console.log('inner key ' + e.key));</script>`
			page := `<button id=b>Top</button><button>Second</button><iframe id=f title="In here" style="width:400px;height:180px" srcdoc="` + html.EscapeString(inner) + `"></iframe>
<div style="height:3000px">long</div><script>addEventListener('click', e => console.log('outer click'))</script>`
			site := newVideoSite(t)
			site.page("/", page)
			r := liveApp(t, liveProfile(), site.URL+"/", glynx)
			next := keyTab
			if glynx {
				next = keyDown
			}
			r.focusOn(next, "In here")
			if r.m.embeddedFocus || r.m.focus.InFrame || r.m.ring != "f" {
				t.Fatalf("Tab went in: %+v", r.m.focus)
			}
			at := r.origin()
			same := func(what string) {
				t.Helper()
				if r.origin() != at || r.m.ring != "f" || r.m.mode != modeBrowse || !r.m.embeddedFocus {
					t.Errorf("after %s: at %v, ring %q, mode %v, in the iframe %v", what, r.origin(), r.m.ring, r.m.mode, r.m.embeddedFocus)
				}
			}
			r.press(keyEnter, "the way in", func() bool { return r.m.embeddedFocus && r.m.focus.InFrame })
			same("Enter")
			r.idle(50 * time.Millisecond)
			if slices.Contains(r.logs, "iframe: inner key Enter") {
				t.Error("the way in was a key for the iframe's document")
			}

			r.press(keyTab, "focus inside", func() bool { return r.m.focus.Control.Kind == "button" })
			same("Tab")
			if text := r.m.status.text; !strings.HasPrefix(text, "focus: Press") || strings.ContainsRune(text, 0x1b) {
				t.Errorf("status %q", text)
			}
			for _, k := range []tea.KeyPressMsg{keyEnter, keySpace} {
				r.pressLog(k, "inner click")
				same(k.String())
			}
			if slices.Contains(r.logs, "iframe: inner key  ") || !slices.Contains(r.logs, "iframe: inner key Tab") {
				t.Errorf("console %q", r.logs)
			}
			for _, k := range []tea.KeyPressMsg{keyDown, keyUp} {
				r.pressLog(k, "inner scroll")
				same(k.String())
			}

			r.focusOn(keyTab, "Field")
			r.press(keyEnter, "the field's focus", func() bool { return r.m.focus.Control.Label == "Secret" })
			same("focus by script")
			for _, k := range []tea.KeyPressMsg{keyEnter, keySpace} {
				r.pressLog(k, "inner key "+map[bool]string{true: "Enter", false: " "}[k == keyEnter])
				same(k.String() + " on a field")
			}
			if r.m.focus.Control.Value != "" {
				t.Error("the field's value left the iframe")
			}
			if slices.ContainsFunc(r.logs, func(l string) bool { return strings.HasSuffix(l, "outer click") }) {
				t.Error("a key reached the page")
			}

			r.key(keyEsc)
			r.until("the way out", func() bool { return !r.m.embeddedFocus && !r.m.focus.InFrame })
			if r.m.focus.Source != "f" || r.m.hIndex != 0 {
				t.Errorf("%+v", r.m.focus)
			}
			r.press(keyPgDn, "the page scrolls again", func() bool { return r.origin() != at })
		})
	}
}

// Tab past the end of an iframe gives its keys back to the page.
func TestFrameKeysReturnToThePage(t *testing.T) {
	t.Parallel()
	site := newVideoSite(t)
	site.page("/", framed("f", "/in")+`<button>After</button><div style="height:3000px">long</div>`)
	site.page("/in", `<button>Inside</button><div style="height:3000px">long</div>`)
	r := liveApp(t, liveProfile(), site.URL+"/", true)
	r.focusOn(keyDown, "iframe")
	r.press(keyEnter, "the way in", func() bool { return r.m.embeddedFocus })
	r.focusOn(keyTab, "Inside")
	r.focusOn(keyTab, "After")
	if r.m.embeddedFocus || r.m.focus.InFrame {
		t.Errorf("the iframe has the keys: %+v", r.m.focus)
	}
	r.press(keyUp, "focus on what is before", func() bool { return r.m.focus.Source == "f" && !r.m.focus.InFrame })
}
