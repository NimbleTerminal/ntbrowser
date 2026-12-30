// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/loop"
	"nimbleterminal.dev/ntbrowser/profile"
)

var (
	keyMute    = tea.KeyPressMsg{Code: 'm', Text: "m"}
	keyQuieter = tea.KeyPressMsg{Code: '-', Text: "-"}
	keyLouder  = tea.KeyPressMsg{Code: '=', Text: "="}
	keyPlus    = tea.KeyPressMsg{Code: '=', Mod: tea.ModShift, Text: "+"}
)

const logVolume = `v.addEventListener('volumechange', () => console.log('volume ' + v.muted + ' ' + v.volume));`

// heard waits until the speaker plays at a volume.
func (r *liveRig) heard(want float64) {
	r.t.Helper()
	r.until(fmt.Sprintf("gain %.3f, it is %.3f", want, r.stub.gain()), func() bool { return math.Abs(r.stub.gain()-want) < 0.001 })
}

// line is the status line.
func (r *liveRig) line() string {
	line, _, _ := strings.Cut(ansi.Strip(statusLines(r.m)), "\n")
	return strings.TrimSpace(line)
}

func TestSoundKeys(t *testing.T) {
	t.Parallel()
	site := newVideoSite(t)
	site.page("/", element("/live.m3u8", ""))
	r := liveSound(t, liveProfile(), site.URL+"/")
	r.click("v")
	r.playing()
	p := r.m.player
	type page struct {
		muted  bool
		volume float64
	}
	for _, reader := range []bool{false, true} {
		for _, was := range []page{{false, 1}, {true, 1}, {false, 0}, {true, 0}, {true, 0.5}} {
			for _, k := range []tea.KeyPressMsg{keyMute, keyQuieter, keyLouder, keyPlus} {
				r.m.volume = volume{muted: reader, percent: 50}
				p.pageMuted, p.pageVolume = was.muted, was.volume
				silent := reader || was.muted || was.volume == 0
				r.key(k)
				got := fmt.Sprintf("%v %v: %s gives %+v, page %v %v", reader, was, k, r.m.volume, p.pageMuted, p.pageVolume)
				on := func() {
					volume := was.volume
					if volume == 0 {
						volume = 1
					}
					if r.m.volume.muted || p.pageMuted || p.pageVolume != volume || r.m.gain() <= 0 {
						t.Error("still silent: " + got)
					}
				}
				percent := 50
				switch {
				case k == keyQuieter:
					percent = 40
					if r.m.volume.muted != reader || p.pageMuted != was.muted || p.pageVolume != was.volume {
						t.Error(got)
					}
				case k != keyMute:
					percent = 60
					on()
				case silent:
					on()
				default:
					if !r.m.volume.muted || r.m.gain() != 0 {
						t.Error("not muted: " + got)
					}
				}
				if r.m.volume.percent != percent {
					t.Error(got)
				}
			}
		}
	}

	r.m.volume, p.pageMuted, p.pageVolume = volume{percent: 100}, false, 1
	steps := func(k tea.KeyPressMsg, want ...int) {
		t.Helper()
		for _, percent := range want {
			if r.key(k); r.m.volume.percent != percent {
				t.Fatalf("%s: %d %%, want %d", k, r.m.volume.percent, percent)
			}
		}
	}
	steps(keyQuieter, 90, 80, 70, 60, 50, 40, 30, 20, 10, 10)
	r.heard(0.001)
	steps(keyLouder, 20, 30, 40, 50, 60, 70, 80, 90, 100, 100)
	r.heard(1)
}

func TestSoundKeysInEveryPlace(t *testing.T) {
	t.Parallel()
	const script = logVolume + `v.muted = true;`
	// Waited for before the click, which would take it for its own effect.
	const mutedItself = "volume true 1"
	places := map[string]func(t *testing.T) *liveRig{
		"in a page": func(t *testing.T) *liveRig {
			site := newVideoSite(t)
			site.page("/", element("/live.m3u8", script))
			r := liveSound(t, liveProfile(), site.URL+"/")
			r.log(mutedItself)
			r.click("v")
			return r
		},
		"in an iframe of another origin": func(t *testing.T) *liveRig {
			site, other := newVideoSite(t), newVideoSite(t)
			other.page("/embed", element("/live.m3u8", script))
			site.page("/", framed("f", other.URL+"/embed"))
			r := liveSound(t, liveProfile(), site.URL+"/")
			r.log(mutedItself)
			r.click("f")
			return r
		},
		"enlarged": func(t *testing.T) *liveRig {
			site := newVideoSite(t)
			site.page("/", element("/live.m3u8", script))
			r := liveSound(t, liveProfile(), site.URL+"/")
			r.log(mutedItself)
			r.click("v")
			r.playing()
			r.key(keyEnter)
			if r.m.player.inline() {
				t.Fatal("not enlarged")
			}
			return r
		},
		"a link's": func(t *testing.T) *liveRig {
			site := newVideoSite(t)
			site.page("/", "<p>page")
			r := liveSound(t, liveProfile(), site.URL+"/")
			r.start(r.m.navigate(site.URL+"/live.m3u8", pushNew, reachAny, byReader))
			return r
		},
	}
	for name, open := range places {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := open(t)
			r.playing()
			r.until("the stream", func() bool { return strings.HasPrefix(r.line(), "● LIVE") })
			if r.m.player.element != nil { // the page has muted it
				r.heard(0)
				r.key(keyMute)
				r.log("volume false 1")
			}
			r.heard(1)
			r.key(keyQuieter)
			r.key(keyQuieter)
			r.heard(0.512)
			r.key(keyMute)
			r.heard(0)
			r.key(keyPlus)
			r.heard(0.729)
			if strings.Contains(strings.Join(r.logs, "\n"), "volume") {
				t.Errorf("the page heard of the reader's own: %q", r.logs)
			}
		})
	}
}

func TestSoundKeysBelongToWhoHasTheKeyboard(t *testing.T) {
	t.Parallel()
	site := newVideoSite(t)
	site.page("/", element("/live.m3u8", `addEventListener('keydown', e => console.log('key ' + e.key))`)+`<input id=i aria-label=Name><p style="height:3000px">-m=`)
	r := liveSound(t, liveProfile(), site.URL+"/")
	r.click("v")
	r.playing()
	p := r.m.player
	keys := []tea.KeyPressMsg{keyMute, keyQuieter, keyLouder}
	for _, k := range keys {
		r.key(k)
	}
	r.idle(100 * time.Millisecond)
	if strings.Contains(strings.Join(r.logs, "\n"), "key ") {
		t.Errorf("the page got them: %q", r.logs)
	}
	was := volume{percent: 100}
	if r.m.volume != was { // off, quieter, louder and on
		t.Fatalf("%+v", r.m.volume)
	}
	p.keys = false // as after a click beside the video
	for _, k := range keys {
		r.pressLog(k, "key "+k.Text)
	}
	r.key(tea.KeyPressMsg{Code: '/', Text: "/"})
	for _, k := range keys {
		r.key(k)
	}
	if got := r.line(); !strings.HasPrefix(got, "/m-=") {
		t.Errorf("the search has %q", got)
	}
	r.key(keyEsc)
	r.update(textFocus("i", "Name", true))
	for _, k := range keys {
		r.key(k)
	}
	if got := r.line(); !strings.Contains(got, "m-=") {
		t.Errorf("the field has %q", got)
	}
	if r.m.volume != was || r.m.player != p {
		t.Errorf("they changed the volume: %+v", r.m.volume)
	}
}

func TestSoundStays(t *testing.T) {
	t.Parallel()
	site := newVideoSite(t)
	page := func(more string) string {
		return element("/live.m3u8", logVolume+`v.addEventListener('playing', () => console.log('says ' + v.muted + ' ' + v.volume));`) + `<p style="height:4000px">` + more
	}
	site.page("/", page(""))
	site.page("/next", page("next"))
	r := liveSound(t, liveProfile(), site.URL+"/")
	play := func(want float64) {
		t.Helper()
		r.until("the page", func() bool { return r.m.player == nil && r.m.frameInputReady() })
		r.click("v")
		r.playing()
		r.log("says false 1")
		r.heard(want)
	}
	play(1)
	r.key(keyQuieter)
	r.key(keyQuieter)
	r.heard(0.512)

	r.key(keyPgDn) // out of sight
	r.until("the video to be out of sight", func() bool { return r.m.player.visible.Empty() })
	r.idle(100 * time.Millisecond)
	if g := r.stub.gain(); math.Abs(g-0.512) > 0.001 {
		t.Errorf("out of sight: gain %v", g)
	}
	r.key(keyPgUp)

	r.key(keyEsc)
	play(0.512)
	r.key(keyMute)
	r.heard(0)
	r.key(keyEsc)
	r.key(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	r.idle(300 * time.Millisecond)
	play(0)
	r.key(keyEsc)
	r.start(r.m.navigate(site.URL+"/next", pushNew, reachAny, byReader))
	r.until("the next page", func() bool { return r.m.current.Path == "/next" })
	play(0)
	if strings.Contains(strings.Join(r.logs, "\n"), "volume") {
		t.Errorf("a page heard of it: %q", r.logs)
	}
	r.key(keyLouder)
	r.heard(0.729)
}

// A page often starts its player muted and unmutes it with the press, before
// there is anything to hear.
func TestPageUnmutesWhileLoading(t *testing.T) {
	t.Parallel()
	const page = `v.muted = true; v.addEventListener('click', () => setTimeout(() => { v.muted = false; console.log('unmuted') }, 20));`
	full := func(t *testing.T, r *liveRig) {
		t.Helper()
		r.playing()
		if p := r.m.player; p.pageMuted || p.pageVolume != 1 {
			t.Errorf("%v %v", p.pageMuted, p.pageVolume)
		}
		r.heard(1)
		if strings.Contains(r.line(), "muted") {
			t.Errorf("%q", r.line())
		}
	}
	t.Run("while it asks", func(t *testing.T) {
		t.Parallel()
		site, other := newVideoSite(t), newVideoSite(t)
		site.page("/", element(other.URL+"/live.m3u8", page))
		p := liveProfile()
		p.Navigate = NavConfirm
		r := liveSound(t, p, site.URL+"/")
		r.click("v")
		r.log("unmuted")
		r.idle(50 * time.Millisecond)
		if r.m.pendingVideo == nil {
			t.Fatalf("no question: %q", r.line())
		}
		r.key(keyEnter)
		full(t, r)
	})
	for name, path := range map[string]string{"while it loads": "/live.m3u8", "before the first picture": "/s/"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site := newVideoSite(t)
			release := make(chan struct{})
			site.live.Answer = func(_ http.ResponseWriter, r *http.Request) bool {
				if strings.HasPrefix(r.URL.Path, path) {
					select {
					case <-release:
					case <-r.Context().Done():
					}
				}
				return false
			}
			site.page("/", element("/live.m3u8", page))
			r := liveSound(t, liveProfile(), site.URL+"/")
			r.click("v")
			r.log("unmuted")
			r.until("the stream "+name, func() bool { return (r.m.loadingVideo != nil) == (path == "/live.m3u8") })
			r.idle(50 * time.Millisecond)
			if r.m.player != nil && r.m.player.frames > 0 {
				t.Errorf("there is a picture: %+v", r.m.player)
			}
			close(release)
			full(t, r)
		})
	}
}

func TestUnmuteReachesTheElement(t *testing.T) {
	t.Parallel()
	t.Run("and it can mute again", func(t *testing.T) {
		t.Parallel()
		site := newVideoSite(t)
		site.page("/", element("/live.m3u8", logVolume+`v.muted = true; v.volume = 0; let n = 0;
v.addEventListener('volumechange', () => { if (!v.muted && ++n === 1) setTimeout(() => { v.muted = true }, 50) })`))
		r := liveSound(t, liveProfile(), site.URL+"/")
		r.log("volume true 0") // before the click, which would take it for its own effect
		r.click("v")
		r.playing()
		for range 2 {
			r.until("the page's mute", func() bool { return strings.HasSuffix(r.line(), "muted by the page · m for sound") })
			r.heard(0)
			r.key(keyMute)
			if r.m.gain() != 1 || strings.Contains(r.line(), "muted") {
				t.Fatalf("not at once: gain %v, %q", r.m.gain(), r.line())
			}
			r.log("volume false 1")
		}
		r.idle(200 * time.Millisecond)
		r.heard(1)
	})
	const mutedVideo = `<video id=v muted style="width:320px;height:180px" src="/live.m3u8"></video><button id=b>x</button>`
	check := func(t *testing.T, r *liveRig) {
		t.Helper()
		r.until("the page's mute", func() bool { return strings.HasSuffix(r.line(), "muted by the page · m for sound") })
		r.heard(0)
		r.key(keyMute)
		r.heard(1)
		r.idle(100 * time.Millisecond)
		if r.m.gain() != 1 || strings.Contains(r.line(), "muted") {
			t.Errorf("gain %v, %q", r.m.gain(), r.line())
		}
	}
	t.Run("scripts off", func(t *testing.T) {
		t.Parallel()
		site := newVideoSite(t)
		site.page("/", mutedVideo)
		p := liveProfile()
		p.Scripts = profile.ScriptsOff
		p.ScriptSources = ""
		r := liveSound(t, p, site.URL+"/")
		r.click("v")
		r.playing()
		check(t, r)
	})
	t.Run("scripts stopped while it plays", func(t *testing.T) {
		t.Parallel()
		site := newVideoSite(t)
		site.page("/", mutedVideo+`<script>document.getElementById('b').onclick = () => { console.log('stuck'); for (;;); }</script>`)
		r := liveSound(t, liveProfile(), site.URL+"/", func(c *loop.Config) { c.Script = jsvm.Config{Slice: 50 * time.Millisecond, Strikes: 1} })
		r.click("v")
		r.playing()
		r.click("b")
		r.log("stuck")
		r.idle(300 * time.Millisecond)
		r.m.player.keys = true
		r.m.clearStatus()
		check(t, r)
	})
}

func TestGain(t *testing.T) {
	r := streamModel(t, "https://page.test")
	for _, c := range []struct {
		own       volume
		pageMuted bool
		page      float64
		want      float64
	}{
		{volume{percent: 100}, false, 1, 1},
		{volume{percent: 100}, false, 0.25, 0.25},
		{volume{percent: 50}, false, 1, 0.125},
		{volume{percent: 50}, false, 0.5, 0.0625},
		{volume{percent: 10}, false, 1, 0.001},
		{volume{percent: 100, muted: true}, false, 1, 0},
		{volume{percent: 100}, true, 1, 0},
		{volume{percent: 100}, false, 0, 0},
		{volume{percent: 100}, false, 7, 1},
	} {
		r.m.volume, r.m.player = c.own, &player{pageMuted: c.pageMuted, pageVolume: c.page}
		if got := r.m.gain(); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%+v: %v", c, got)
		}
	}
	r.m.player = nil
}
