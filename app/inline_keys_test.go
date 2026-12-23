// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"fmt"
	"image"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nimbleterminal.dev/ntbrowser/hls"
	"nimbleterminal.dev/ntbrowser/loop"
	"nimbleterminal.dev/ntbrowser/profile"
)

var (
	keyEsc   = tea.KeyPressMsg{Code: tea.KeyEscape}
	keyEnter = tea.KeyPressMsg{Code: tea.KeyEnter}
	keySpace = tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	keyTab   = tea.KeyPressMsg{Code: tea.KeyTab}
	keyDown  = tea.KeyPressMsg{Code: tea.KeyDown}
	keyUp    = tea.KeyPressMsg{Code: tea.KeyUp}
	keyPgDn  = tea.KeyPressMsg{Code: tea.KeyPgDown}
	keyPgUp  = tea.KeyPressMsg{Code: tea.KeyPgUp}
	keyEnd   = tea.KeyPressMsg{Code: tea.KeyEnd}
	keyLeft  = tea.KeyPressMsg{Code: tea.KeyLeft}
	keyRight = tea.KeyPressMsg{Code: tea.KeyRight}
)

// aroundVideo is what the page of keysRig has beside its video.
const aroundVideo = `<button id=b style="display:block;height:40px;margin:0">x</button>`

// keysRig plays the stream of a site, live or recorded, in its box.
func keysRig(t *testing.T, glynx, live bool) *liveRig {
	t.Helper()
	site := newVideoSite(t)
	if !live {
		recorded := recordedSite(12)
		site.live.Live, site.live.Window, site.live.Count, site.live.Target, site.live.Length = false, 0, 12, recorded.Target, recorded.Length
	}
	site.page("/", aroundVideo+element("/live.m3u8", `document.getElementById('b').onclick = () => console.log('b clicked');
v.addEventListener('playing', () => addEventListener('click', () => console.log('page clicked')), {once: true})`)+`<p style="height:4000px">x`)
	r := liveApp(t, liveProfile(), site.URL+"/", glynx)
	r.d.room = 50 << 10
	r.click("v")
	r.log("plays")
	r.playing()
	r.until("the stream's state", func() bool { return r.m.player.state.Phase == hls.Playing })
	if p := r.m.player; !p.inline() || !p.keys {
		t.Fatalf("%+v", p)
	}
	return r
}

func liveApp(t *testing.T, p profile.Profile, start string, glynx bool) *liveRig {
	t.Helper()
	r := live(t, p, start)
	r.m.glynx = glynx
	return r
}

func (r *liveRig) origin() image.Point { return r.m.viewer.PaintViewport().Origin }

func TestInlineKeys(t *testing.T) {
	t.Parallel()
	for _, glynx := range []bool{false, true} {
		for _, onAir := range []bool{false, true} {
			t.Run(fmt.Sprintf("glynx=%v live=%v", glynx, onAir), func(t *testing.T) {
				t.Parallel()
				r := keysRig(t, glynx, onAir)
				p, where := r.m.player, r.m.hIndex
				kept := func(what string) {
					t.Helper()
					if r.m.player != p || !p.keys || !p.inline() || r.m.hIndex != where || r.m.mode != modeBrowse {
						t.Fatalf("after %s: %+v", what, r.m.player)
					}
				}
				r.key(keySpace)
				kept("space")
				if p.playing {
					t.Error("space does not pause")
				}
				r.log("pause")
				if help := statusLines(r.m); !strings.Contains(help, "Space resume") {
					t.Errorf("paused: %q", help)
				}
				if onAir {
					r.key(keyEnd)
					if !p.playing {
						t.Error("End does not go to the live edge")
					}
				} else {
					r.key(keySpace)
				}
				kept("space or end")
				if !p.playing {
					t.Error("not resumed")
				}

				r.key(keyRight)
				kept("right")
				if !onAir {
					r.until("a seek", func() bool { return p.state.Position >= seekStep })
					r.key(keyLeft)
					r.until("a seek back", func() bool { return p.state.Position < seekStep })
				}
				kept("left")

				at := r.origin()
				r.key(keyPgDn)
				kept("pgdn")
				if r.origin().Y <= at.Y {
					t.Error("PgDn does not scroll the page")
				}
				r.key(keyPgUp)
				if r.origin() != at {
					t.Error("PgUp does not scroll back")
				}
				if !glynx {
					r.key(keyDown)
					kept("down")
					if r.origin().Y <= at.Y {
						t.Error("Down does not scroll the page")
					}
					r.key(keyUp)
					kept("up")
				}

				r.key(keyEnter)
				if r.m.player != p || p.inline() || !r.m.overlay() || p.sized != image.Pt(800, 440) {
					t.Fatalf("Enter does not fill the window: %+v", p)
				}
				r.key(keySpace)
				r.key(keySpace)
				r.key(keyEnter)
				kept("Enter twice")
				if p.sized != image.Pt(320, 180) {
					t.Errorf("frames of %v, back in the box", p.sized)
				}

				next := keyTab
				if glynx {
					next = keyDown
				}
				r.key(next)
				if r.m.player != p || p.keys {
					t.Fatalf("the video keeps the keys: %+v", p)
				}
				r.until("the page's focus on its button", func() bool {
					if r.idle(30 * time.Millisecond); r.m.focus.Control.Label == "x" {
						return true
					}
					r.key(next)
					return false
				})
				r.key(keyEnter)
				r.log("b clicked")
				if !p.playing || !p.inline() || r.m.player != p {
					t.Error("the video does not play on")
				}
				r.key(keyEsc)
				if r.m.player != nil {
					t.Error("Esc does not stop the video")
				}
				if r.m.hIndex != where {
					t.Error("Esc left the page")
				}
			})
		}
	}
}

// Focus on the video itself, reached through the page, gives it the keys.
func TestEnterOnTheVideoGivesItTheKeys(t *testing.T) {
	t.Parallel()
	for _, k := range []tea.KeyPressMsg{keyEnter, keySpace} {
		r := keysRig(t, true, true)
		p := r.m.player
		r.until("focus elsewhere", func() bool {
			if r.m.focus.Video == p.element.Target {
				r.key(keyTab)
				r.idle(30 * time.Millisecond)
			}
			return r.m.focus.Video != p.element.Target
		})
		r.until("focus on the video", func() bool {
			if r.m.focus.Video != p.element.Target {
				r.key(keyTab)
				r.idle(30 * time.Millisecond)
			}
			return r.m.focus.Video == p.element.Target
		})
		if p.keys {
			t.Fatal("it had the keys all the time")
		}
		r.key(k)
		if !p.keys || p.playing != (k == keyEnter) || !p.inline() {
			t.Errorf("%s: %+v", k, p)
		}
	}
}

func TestInlineEsc(t *testing.T) {
	t.Parallel()
	for _, keys := range []bool{true, false} {
		t.Run(fmt.Sprintf("video has the keys=%v", keys), func(t *testing.T) {
			t.Parallel()
			r := keysRig(t, true, true)
			p := r.m.player
			stays := func(what string) {
				t.Helper()
				if r.m.player != p || !p.inline() {
					t.Fatalf("Esc did not close only %s", what)
				}
			}
			p.keys = keys
			r.m.askNavigation("https://other.test/", "Open other?")
			r.key(keyEsc)
			if r.m.pendingNav != "" {
				t.Error("the question is open")
			}
			stays("the question")
			r.key(tea.KeyPressMsg{Code: '/', Text: "/"})
			if !r.m.viewer.SearchInputActive() {
				t.Fatal("no search")
			}
			r.key(keySpace)
			r.key(keyEsc)
			if r.m.viewer.SearchInputActive() || !p.playing {
				t.Error("search does not have the keys")
			}
			stays("the search")
			r.update(textFocus("b", "Field", true))
			if r.m.mode != modeEdit {
				t.Fatal("no editor")
			}
			r.key(keySpace)
			r.key(keyEsc)
			if r.m.mode != modeBrowse || !p.playing {
				t.Error("the editor does not have the keys")
			}
			stays("the editor")
			r.m.embeddedFocus, p.keys = true, keys
			if keys {
				r.key(keyEnter)
				r.key(keyEsc)
				stays("the whole window")
			}
			r.key(keyEsc)
			if r.m.player != nil || !r.m.embeddedFocus {
				t.Fatalf("the video goes before the iframe's focus: %v %v", r.m.player, r.m.embeddedFocus)
			}
			r.key(keyEsc)
			if r.m.embeddedFocus {
				t.Error("still in the iframe")
			}
		})
	}
}

func TestInlineKeysAfterAClickInAnIframe(t *testing.T) {
	t.Parallel()
	for _, glynx := range []bool{false, true} {
		t.Run(fmt.Sprintf("glynx=%v", glynx), func(t *testing.T) {
			t.Parallel()
			site := newVideoSite(t)
			site.page("/", framed("f", "/embed")+`<button>x</button><p style="height:4000px">x`)
			site.page("/embed", element("/live.m3u8", `addEventListener('scroll', () => console.log('inner scroll'))`)+`<p style="height:4000px">x`)
			r := liveApp(t, liveProfile(), site.URL+"/", glynx)
			r.click("f")
			r.playing()
			r.until("the iframe's focus", func() bool { return r.m.embeddedFocus })
			keys := []tea.KeyPressMsg{keyPgDn, keyPgUp}
			if !glynx {
				keys = append(keys, keyDown, keyUp)
			}
			for _, k := range keys {
				at := r.origin()
				r.key(k)
				if r.origin() == at || !r.m.player.keys {
					t.Errorf("%s does not scroll the page", k)
				}
			}
			at := r.origin()
			r.update(tea.MouseWheelMsg{X: 5, Y: 4, Button: tea.MouseWheelDown})
			if r.origin() == at {
				t.Error("the wheel over the video does not scroll the page")
			}
			r.update(tea.MouseWheelMsg{X: 5, Y: 4, Button: tea.MouseWheelUp})
			r.idle(50 * time.Millisecond)
			if strings.Contains(strings.Join(r.logs, "\n"), "inner scroll") {
				t.Fatal("the iframe scrolled")
			}
			next := keyTab
			if glynx {
				next = keyDown
			}
			r.until("the page to be ready", r.m.frameInputReady)
			r.key(next)
			if r.m.player.keys {
				t.Fatal("the video keeps the keys")
			}
			r.until("the page's focus", func() bool { return r.m.focus.Control.Label == "x" })
			at = r.origin()
			r.m.embeddedFocus = true
			r.until("the iframe to scroll", func() bool {
				r.key(keyDown)
				r.idle(20 * time.Millisecond)
				return strings.Contains(strings.Join(r.logs, "\n"), "inner scroll")
			})
			if r.origin() != at {
				t.Error("the page scrolled as well")
			}
		})
	}
}

func TestInlineMouse(t *testing.T) {
	t.Parallel()
	r := keysRig(t, true, true)
	p := r.m.player
	at := p.visible.Min.Add(p.visible.Size().Div(2))
	press := func(at image.Point) { r.update(tea.MouseClickMsg{X: at.X, Y: at.Y, Button: tea.MouseLeft}) }
	release := func(at image.Point) { r.update(tea.MouseReleaseMsg{X: at.X, Y: at.Y, Button: tea.MouseLeft}) }
	click := func(at image.Point) { press(at); release(at) }
	p.keys = false
	click(at)
	if p.playing || !p.keys {
		t.Errorf("a click does not pause: %+v", p)
	}
	click(at)
	if !p.playing {
		t.Error("a click does not resume")
	}
	press(at)
	release(image.Pt(at.X, p.visible.Max.Y+2))
	press(image.Pt(at.X, p.visible.Max.Y+2))
	release(at)
	if !p.playing {
		t.Error("half a click pauses")
	}
	r.idle(100 * time.Millisecond)
	if strings.Contains(strings.Join(r.logs, "\n"), "page clicked") {
		t.Error("a click on the video reached the page")
	}
	r.click("b")
	r.log("b clicked")
	if r.m.player != p || !p.playing || p.keys {
		t.Errorf("a click beside the video: %+v", p)
	}
	click(at)
	r.key(keyEnter)
	if p.inline() {
		t.Fatal("not enlarged")
	}
	click(image.Pt(1, 1))
	if !p.playing {
		t.Error("a click on the enlarged video does not resume it")
	}
}

func TestInlineLines(t *testing.T) {
	t.Parallel()
	r := keysRig(t, true, true)
	p := r.m.player
	lines := func(status, help string) {
		t.Helper()
		got := strings.SplitN(statusLines(r.m), "\n", 2)
		if !strings.Contains(ansi.Strip(got[0]), status) || !strings.Contains(ansi.Strip(got[1]), help) {
			t.Errorf("%q, want %q and %q", got, status, help)
		}
	}
	lines("● LIVE", "Space pause · Enter whole window · Esc stop · Tab page · ^C quit")
	r.m.scriptPermissions = []loop.ScriptPermissionMsg{{ID: 1, Source: "https://a.test/", Destination: "https://b.test"}}
	lines("Script request", "Alt+O")
	r.m.scriptPermissions = nil
	r.m.askNavigation("https://other.test/", "Open other?")
	lines("Open other?", "")
	if strings.Contains(statusLines(r.m), "Space pause") {
		t.Error("the video's keys beside a question")
	}
	r.key(keyEsc)
	r.m.pendingVideo = p.element
	lines("Play video from", "Enter play")
	r.m.pendingVideo = nil
	r.update(tea.KeyPressMsg{Code: 'l', Mod: tea.ModCtrl})
	lines("Go: ", "Enter open")
	r.key(keyEsc)
	r.key(tea.KeyPressMsg{Code: '/', Text: "/"})
	r.key(tea.KeyPressMsg{Code: 'h', Text: "h"})
	lines("/h", "Enter find")
	r.key(keyEsc)
	r.update(textFocus("b", "Field", true))
	lines("Field", "editing")
	r.key(keyEsc)
	r.m.focus.Control = loop.ControlInfo{Kind: "select", Label: "Pick", Options: []string{"one"}}
	r.m.mode = modeChoose
	lines("Pick", "choose")
	r.key(keyEsc)

	p.keys = true
	lines("● LIVE", "Space pause")
	r.key(keyTab)
	r.until("a focus message", func() bool { return r.m.status.kind == statusFocus })
	lines("focus: ", "Esc stop video")
	if help := strings.TrimRight(ansi.Strip(strings.SplitN(statusLines(r.m), "\n", 2)[1]), " "); !strings.HasSuffix(help, "Esc stop video") || ansi.StringWidth(help) > r.m.cols {
		t.Errorf("%q", help)
	}
	r.m.clearStatus()
	lines("● LIVE", "Esc stop video")
}

func TestWholeWindowLines(t *testing.T) {
	t.Parallel()
	site := newVideoSite(t)
	site.page("/", "<p>page")
	r := live(t, liveProfile(), site.URL+"/")
	r.start(r.m.navigate(site.URL+"/live.m3u8", pushNew, reachAny, byReader))
	r.playing()
	p := r.m.player
	if p.inline() || !strings.Contains(statusLines(r.m), "Space pause · End live edge · Esc back · ^C quit") {
		t.Fatalf("%q", statusLines(r.m))
	}
	for _, k := range []tea.KeyPressMsg{keyEnter, keyTab, keyDown, keyPgDn} {
		r.key(k)
		if r.m.player != p || p.inline() || !r.m.overlay() {
			t.Fatalf("%s: %+v", k, p)
		}
	}
	r.key(keyEsc)
	if r.m.player != nil {
		t.Error("Esc does not close it")
	}
}

func TestSearchBesideAVideo(t *testing.T) {
	t.Parallel()
	r := inBoxRig(t, "", `<p style="height:900px">x</p><p id=n>needle</p><p style="height:900px">`, "")
	at := r.origin()
	r.key(tea.KeyPressMsg{Code: '/', Text: "/"})
	for _, c := range "needle" {
		r.key(tea.KeyPressMsg{Code: c, Text: string(c)})
	}
	r.key(keyEnter)
	r.until("the match", func() bool { return r.origin().Y > at.Y })
	if p := r.m.player; p == nil || p.where != inBox || p.enlarged {
		t.Errorf("%+v", p)
	}
}
