// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"nimbleterminal.dev/ntmediabox"

	"nimbleterminal.dev/ntbrowser/hls"
	"nimbleterminal.dev/ntbrowser/profile"
	"nimbleterminal.dev/ntbrowser/sound"
)

func TestSoundStatus(t *testing.T) {
	r := streamModel(t, "https://page.test")
	m := r.m
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	const missing = "ntbrowser-sound is missing"
	has := ntmediabox.AudioState{Gen: 1, Channels: 2}
	for _, c := range []struct {
		name string
		set  func(p *player)
		want string
	}{
		{"nothing to say", func(*player) {}, "● LIVE · 720p"},
		{"not known yet", func(p *player) { p.sound = ntmediabox.AudioState{} }, "● LIVE · 720p"},
		{"volume", func(*player) { m.volume.percent = 70 }, "● LIVE · 720p · volume 70%"},
		{"muted", func(*player) { m.volume.muted = true }, "● LIVE · 720p · muted"},
		{"by the page", func(p *player) { p.pageMuted = true }, "● LIVE · 720p · muted by the page · m for sound"},
		{"page volume 0", func(p *player) { p.pageVolume = 0 }, "● LIVE · 720p · muted by the page · m for sound"},
		{"page volume", func(p *player) { p.pageVolume = 0.5 }, "● LIVE · 720p"},
		{"none in the stream", func(p *player) { p.sound = ntmediabox.AudioState{Gen: 1} }, "● LIVE · 720p · no sound in this stream"},
		{"not decoded", func(p *player) {
			p.sound = ntmediabox.AudioState{Gen: 1, Reason: "\x1b]0;x\x07this sound cannot be decoded"}
		}, "● LIVE · 720p · no sound: ]0;xthis sound cannot be decoded"},
		{"the gate", func(*player) { m.profile.Sound = profile.SoundOff }, "● LIVE · 720p · sound is off in this profile"},
		{"no helper", func(*player) { m.soundError = missing }, "● LIVE · 720p · no sound: " + missing},
		{"no device", func(*player) { m.speaker = sound.State{Phase: sound.Failed, Reason: "no\x1b[31m device\u0085"} }, "● LIVE · 720p · no sound: no[31m device"},
		{"a file", func(p *player) {
			p.stream, p.status = nil, ntmediabox.Status{State: ntmediabox.Playing, Position: 12 * time.Second, Duration: 220 * time.Second}
		}, "▶ 0:12 / 3:40 · no sound for files yet"},

		// If several apply.
		{"file and gate", func(p *player) {
			m.profile.Sound = profile.SoundOff
			p.stream, p.status = nil, ntmediabox.Status{State: ntmediabox.Playing, Position: 12 * time.Second, Duration: 220 * time.Second}
		}, "▶ 0:12 / 3:40 · sound is off in this profile"},
		{"helper before stream", func(p *player) { m.soundError, p.sound = missing, ntmediabox.AudioState{Gen: 1} }, "● LIVE · 720p · no sound: " + missing},
		{"device before stream", func(p *player) {
			m.speaker, p.sound = sound.State{Phase: sound.Failed, Reason: "no device"}, ntmediabox.AudioState{Gen: 1}
		}, "● LIVE · 720p · no sound: no device"},
		{"stream before mute", func(p *player) { m.volume.muted, p.sound = true, ntmediabox.AudioState{Gen: 1} }, "● LIVE · 720p · no sound in this stream"},
		{"muted by both", func(p *player) { m.volume, p.pageMuted = volume{muted: true, percent: 70}, true }, "● LIVE · 720p · muted"},
		{"page's mute before volume", func(p *player) { m.volume.percent, p.pageMuted = 70, true }, "● LIVE · 720p · muted by the page · m for sound"},
	} {
		m.profile.Sound, m.soundError, m.speaker, m.volume = profile.SoundOn, "", sound.State{Phase: sound.Playing}, volume{percent: 100}
		p := &player{stream: &stream{}, state: hls.State{Phase: hls.Playing, Live: true, Height: 720}, playing: true, pageVolume: 1, sound: has}
		m.player = p
		c.set(p)
		if got := m.playerStatus(); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}

	// In a narrow window the hint goes first. With the page at the keyboard it
	// would not be true.
	m.profile.Sound, m.soundError, m.speaker, m.volume = profile.SoundOn, "", sound.State{}, volume{percent: 100}
	p := &player{stream: &stream{}, state: hls.State{Phase: hls.Playing, Live: true, Height: 720}, playing: true, pageMuted: true, sound: has}
	m.player = p
	m.cols = 40
	if got := m.playerStatus(); got != "● LIVE · 720p · muted by the page" {
		t.Errorf("at 40 columns %q", got)
	}
	m.cols, p.where = 80, inBox
	if got := m.playerStatus(); got != "● LIVE · 720p · muted by the page" {
		t.Errorf("without the keyboard %q", got)
	}
	p.keys = true
	if got := m.playerStatus(); !strings.HasSuffix(got, "m for sound") {
		t.Errorf("with the keyboard %q", got)
	}
	m.player = nil
}

// A stream's sound ends before its last picture, at a change of quality too.
// That is no news.
func TestSoundEndsWithTheStream(t *testing.T) {
	url := serve(t, recordedSite(2))
	r := soundModel(t, url)
	run(t, r.m, url+"/live.m3u8")
	r.hears(t, "open 1, sound 1")
	r.pump(t, func() bool {
		if s := statusLines(r.m); strings.Contains(s, "sound in this stream") {
			t.Fatalf("%q", s)
		}
		return r.m.player.state.Phase == hls.Ended
	})
	r.hears(t, "end 1")
	r.pump(t, func() bool { return len(r.msgs) == 0 })
	if got := r.m.playerStatus(); got != "■ 0:20 / 0:20 · 360p" {
		t.Errorf("%q", got)
	}

	// Until the next one is known, the line stays as it is.
	url = serve(t, recordedSite(12))
	r = soundModel(t, url)
	r.d.room, r.d.only, r.d.silent = 50<<10, 1, "this sound cannot be decoded"
	run(t, r.m, url+"/live.m3u8")
	r.pump(t, func() bool {
		return strings.HasSuffix(r.m.playerStatus(), "360p · no sound: this sound cannot be decoded")
	})
	press(r.m, tea.KeyPressMsg{Code: tea.KeyRight})
	r.pump(t, func() bool {
		if s := r.m.playerStatus(); strings.HasPrefix(s, "▶") && !strings.HasSuffix(s, "no sound: this sound cannot be decoded") {
			t.Fatalf("%q", s)
		}
		n, _ := r.d.streams()
		return n == 2 && strings.HasPrefix(r.m.playerStatus(), "▶ 0:10")
	})
}

func TestSoundHelp(t *testing.T) {
	r := streamModel(t, "https://page.test")
	m := r.m
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	reset := func(live bool) *player {
		m.profile.Sound, m.soundError, m.speaker, m.volume = profile.SoundOn, "", sound.State{}, volume{percent: 100}
		m.player = &player{stream: &stream{}, state: hls.State{Phase: hls.Playing, Live: live, Height: 720}, playing: true, pageVolume: 1, keys: true}
		return m.player
	}
	want := func(what, whole, inPlace string) {
		t.Helper()
		m.player.where = wholeWindow
		if _, got := m.videoLines("", ""); got != whole {
			t.Errorf("%s: %q, want %q", what, got, whole)
		}
		m.player.where = inBox
		if _, got := m.videoLines("", ""); got != inPlace {
			t.Errorf("%s: %q, want %q", what, got, inPlace)
		}
	}
	reset(true)
	want("live", "Space pause · m mute · -/= volume · End live edge · Esc back · ^C quit", "Space pause · m/-/= sound · Enter whole window · Esc stop · Tab page · ^C quit")
	reset(false)
	want("a recording", "Space pause · m mute · -/= volume · ←→ seek · Esc back · ^C quit", "Space pause · m/-/= sound · ←→ seek · Enter whole window · Esc stop · Tab page · ^C quit")
	reset(true).pageMuted = true
	want("silent", "Space pause · m unmute · -/= volume · End live edge · Esc back · ^C quit", "Space pause · m/-/= sound · Enter whole window · Esc stop · Tab page · ^C quit")

	const oldWhole, oldInPlace = "Space pause · End live edge · Esc back · ^C quit", "Space pause · Enter whole window · Esc stop · Tab page · ^C quit"
	reset(true)
	m.profile.Sound = profile.SoundOff
	want("the gate", oldWhole, oldInPlace)
	reset(true)
	m.soundError = "ntbrowser-sound is missing"
	want("no helper", oldWhole, oldInPlace)
	reset(false).stream = nil
	want("a file", "Space pause · ←→ seek · Esc back · ^C quit", "Space pause · ←→ seek · Enter whole window · Esc stop · Tab page · ^C quit")
	m.player = nil

	if w := ansi.StringWidth("Space pause · m/-/= sound · Enter whole window · Esc stop · Tab page · ^C quit"); w > 79 {
		t.Errorf("%d columns", w)
	}
}

// Whether a stream of another origin has sound is that origin's business.
func TestSoundIsNotToldToThePage(t *testing.T) {
	t.Parallel()
	const spy = `
const seen = new Set();
for (const e of ['loadstart','progress','suspend','abort','error','emptied','stalled','loadedmetadata','loadeddata','canplay','canplaythrough','playing','waiting','seeking','seeked','ended','durationchange','timeupdate','play','pause','ratechange','resize','volumechange','addtrack','change','encrypted'])
 v.addEventListener(e, () => seen.add(e));
const props = () => { const out = []; for (let o = v; o; o = Object.getPrototypeOf(o)) for (const k of Object.getOwnPropertyNames(o)) { let x; try { x = v[k] } catch (e) { x = e.name } out.push(k + '=' + (typeof x === 'function' ? 'f' : String(x))) } return out.sort().join(' ') };
v.addEventListener('playing', () => setTimeout(() => console.log('REPORT ' + ['audioTracks', 'mozHasAudio', 'webkitAudioDecodedByteCount', 'captureStream'].map(k => k in v) + ' | ' + [...seen].sort() + ' | ' + props().replace(/127\.0\.0\.1:\d+/g, 'host')), 600), {once: true});`
	reports := map[string]string{}
	for name, set := range map[string]func(*soundStub){
		"sound":  func(*soundStub) {},
		"none":   func(d *soundStub) { d.none = true },
		"broken": func(d *soundStub) { d.silent = "this sound cannot be decoded" },
	} {
		site, other := newVideoSite(t), newVideoSite(t)
		site.page("/", element(other.URL+"/live.m3u8", spy))
		r := liveSound(t, liveProfile(), site.URL+"/")
		set(r.of)
		r.click("v")
		r.playing()
		r.until("what the page sees", func() bool {
			for _, l := range r.logs {
				if strings.HasPrefix(l, "REPORT ") {
					reports[name] = l
					return true
				}
			}
			return false
		})
		if known := r.m.player.sound; known.Gen == 0 || (known.Channels > 0) != (name == "sound") {
			t.Errorf("%s: the reader is told %+v", name, known)
		}
	}
	if !strings.HasPrefix(reports["sound"], "REPORT false,false,false,false | ") || !strings.Contains(reports["sound"], "volume=1") {
		t.Fatalf("%s", reports["sound"])
	}
	for _, name := range []string{"none", "broken"} {
		if reports[name] != reports["sound"] {
			t.Errorf("a stream with sound:\n%s\n%s:\n%s", reports["sound"], name, reports[name])
		}
	}
}
