// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"testing"
	"time"
)

// sounds takes what has been sent, all of which must be about sound.
func (r *videoRig) sounds(n int) (last VideoCommand) {
	r.Helper()
	if len(r.sent) != n {
		r.Fatalf("sent %+v, want %d", r.sent, n)
	}
	for _, c := range r.sent {
		if c.Kind != VideoSound || c.Start != r.start || c.Node != r.node("v") || c.Seq <= last.Seq {
			r.Fatalf("sent %+v", r.sent)
		}
		last = c
	}
	r.sent = nil
	return last
}

func TestVideoSoundCommands(t *testing.T) {
	r := newVideoRig(t, Config{})
	// Before there is a start nobody needs to know.
	r.eval(`v.muted = true; v.volume = 0.25; v.muted = false; v.volume = 1`)
	r.sounds(0)

	// Until the first start the attribute counts, unless script has said more.
	r = newVideoRig(t, Config{})
	r.eval(`v.volume = 0.25; v.setAttribute('muted', '')`)
	r.wantValue("v.muted", "true")
	r.eval(`v.muted = false; v.removeAttribute('muted'); v.setAttribute('muted', '')`)
	r.wantValue("v.muted", "false")

	r = newVideoRig(t, Config{})
	r.eval(`v.setAttribute('muted', ''); b.onclick = () => { play() }`)
	r.press("b")
	if len(r.sent) != 1 || r.sent[0].Kind != VideoPlay || !r.sent[0].Muted || r.sent[0].Volume != 1 {
		t.Fatalf("the attribute: %+v", r.sent)
	}
	play := r.sent[0].Seq
	r.sent = nil
	// The attribute is what the element begins with. It says no more later.
	r.eval(`v.removeAttribute('muted')`)
	r.wantValue("v.muted", "true")
	r.sounds(0)

	// While the start is under way.
	r.eval(`v.muted = false`)
	if c := r.sounds(1); c.Muted || c.Volume != 1 || c.Seq <= play {
		t.Fatalf("%+v", c)
	}
	r.eval(`v.muted = false; v.volume = 1`)
	r.sounds(0)

	// States that do not know of it yet still count: the picture is there.
	r.eval(`follow(v)`)
	r.state(VideoState{Seq: play, Phase: VideoPlaying, Width: 640, Height: 360, Duration: time.Minute})
	r.want("loadstart loadedmetadata canplay play playing ok")

	// While it plays.
	r.eval(`v.addEventListener('volumechange', () => log.push('volumechange')); v.volume = 0.5`)
	if c := r.sounds(1); c.Muted || c.Volume != 0.5 {
		t.Fatalf("%+v", c)
	}
	r.eval(`v.muted = true`)
	if c := r.sounds(1); !c.Muted || c.Volume != 0.5 {
		t.Fatalf("%+v", c)
	}
	r.want("volumechange")
	r.eval(`v.muted = true; v.volume = 0.5; try { v.volume = 2 } catch (e) { log.push(e.name) }`)
	r.sounds(0)
	r.want("IndexSizeError")

	// And not once it is over; the next start says it anew.
	r.state(VideoState{Phase: VideoStopped})
	r.eval(`v.muted = false; v.muted = true`)
	r.sounds(0)
	r.press("b")
	if len(r.sent) != 1 || !r.sent[0].Muted || r.sent[0].Volume != 0.5 {
		t.Fatalf("the next start: %+v", r.sent)
	}
}

func TestVideoUnmute(t *testing.T) {
	r := newVideoRig(t, Config{})
	r.playing()
	r.eval(`v.addEventListener('volumechange', () => log.push('volumechange ' + v.muted + ' ' + v.volume)); v.muted = true`)
	r.sounds(1)
	r.want("volumechange true 1")

	playing := VideoState{Phase: VideoPlaying, Width: 640, Height: 360, Duration: time.Minute, Unmute: 3}
	r.state(playing)
	if c := r.sounds(1); c.Muted || c.Volume != 1 {
		t.Fatalf("%+v", c)
	}
	r.want("volumechange false 1")

	// Once is enough for each time.
	r.eval(`v.muted = true`)
	r.sounds(1)
	r.want("volumechange true 1")
	r.state(playing)
	r.sounds(0)
	r.want("")
	r.wantValue("v.muted", "true")

	// A volume that can be heard is kept.
	r.eval(`v.volume = 0.3`)
	r.want("volumechange true 0.3")
	r.sent = nil
	playing.Unmute = 4
	r.state(playing)
	if c := r.sounds(1); c.Muted || c.Volume != 0.3 {
		t.Fatalf("%+v", c)
	}
	r.want("volumechange false 0.3")

	// One that cannot is not, and it is one event for both.
	r.eval(`v.volume = 0; v.muted = true`)
	r.want("volumechange true 0")
	r.sent = nil
	playing.Unmute = 5
	r.state(playing)
	if c := r.sounds(1); c.Muted || c.Volume != 1 {
		t.Fatalf("%+v", c)
	}
	r.want("volumechange false 1")

	// Nothing to undo.
	playing.Unmute = 6
	r.state(playing)
	r.sounds(0)
	r.want("")

	// The page has asked for something since, so the state is out of date; the
	// reader's press is not.
	r.eval(`v.muted = true; v.pause()`)
	r.turn()
	r.sent = nil
	playing.Unmute = 7
	r.eval(`log = []`)
	r.state(playing)
	if c := r.sounds(1); c.Muted {
		t.Fatalf("%+v", c)
	}
	r.want("volumechange false 1")
	r.wantValue("v.paused", "true")
}

// A page may answer the reader's press by muting again, for ever. That costs it
// a command and an event each turn, and nobody else theirs.
func TestVideoMutedAgain(t *testing.T) {
	t.Run("mutes again", func(t *testing.T) {
		r := newVideoRig(t, Config{})
		r.playing()
		r.eval(`v.addEventListener('volumechange', () => { log.push(v.muted); v.muted = true }); v.muted = true`)
		r.want("true")
		r.sent = nil
		r.state(VideoState{Phase: VideoPlaying, Unmute: 1})
		if c := r.sounds(2); !c.Muted { // undone, and muted again
			t.Fatalf("%+v", c)
		}
		r.want("false true")
		r.sounds(0)
	})
	t.Run("switches for ever", func(t *testing.T) {
		r := newVideoRig(t, Config{})
		r.playing()
		r.eval(`let keys = 0; document.addEventListener('keydown', () => keys++);
v.addEventListener('volumechange', () => { v.muted = !v.muted }); v.muted = true`)
		r.sounds(1)
		for turn := range 100 {
			fn := r.h.later
			r.h.later = nil
			if fn == nil {
				t.Fatal("nothing more to do")
			}
			fn()
			// Between two turns the loop does what else is due.
			if _, err := r.s.Dispatch(Event{Type: "keydown", Target: r.node("b")}); err != nil {
				t.Fatal(err)
			}
			if c := r.sounds(1); c.Muted != (turn%2 == 1) {
				t.Fatalf("turn %d: %+v", turn, c)
			}
		}
		r.wantValue("keys + ' ' + v.muted", "100 true")
	})
}
