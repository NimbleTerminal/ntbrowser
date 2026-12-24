// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"context"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/profile"
)

func TestVideoSoundQueue(t *testing.T) {
	a, b := VideoTarget{Navigation: 1, Node: 1}, VideoTarget{Navigation: 1, Node: 2}
	command := func(kind jsvm.VideoKind, of VideoTarget, start uint64, volume float64) VideoMsg {
		return VideoMsg{VideoCommand: jsvm.VideoCommand{Kind: kind, Node: of.Node, Start: start, Volume: volume}, Target: of}
	}
	fill := func(n int) (*videoQueue, time.Duration) {
		q := newVideoQueue()
		q.put(command(jsvm.VideoPlay, a, 1, 1))
		q.put(command(jsvm.VideoPlay, b, 1, 1))
		began := time.Now()
		for i := 1; i <= n; i++ {
			q.put(command(jsvm.VideoSound, a, 1, float64(i)/float64(n)))
			q.put(command(jsvm.VideoSound, b, 1, float64(i)/float64(2*n)))
		}
		return q, time.Since(began)
	}
	_, half := fill(50_000)
	q, all := fill(100_000)
	t.Logf("50,000 changes of two elements took %s, 100,000 took %s", half, all)
	if all > 3*half+10*time.Millisecond {
		t.Errorf("50,000 changes took %s, 100,000 took %s", half, all)
	}
	got := q.take()
	if len(got) != 4 || got[0].Kind != jsvm.VideoPlay || got[1].Kind != jsvm.VideoPlay ||
		got[2].Kind != jsvm.VideoSound || got[2].Target != a || got[2].Volume != 1 ||
		got[3].Kind != jsvm.VideoSound || got[3].Target != b || got[3].Volume != 0.5 {
		t.Fatalf("%+v", got)
	}
	// Those of an earlier start are of no use to anyone.
	q.put(command(jsvm.VideoSound, a, 1, 0.1))
	q.put(command(jsvm.VideoPlay, a, 2, 0.2))
	q.put(command(jsvm.VideoSound, a, 2, 0.3))
	if got := q.take(); len(got) != 2 || got[0].Kind != jsvm.VideoPlay || got[1].Volume != 0.3 {
		t.Fatalf("%+v", got)
	}
}

// The same from a script: the largest number it can make in one go.
func TestVideoSoundFromScript(t *testing.T) {
	l, sink := videoLoop(t, testProfile.WithVideo(), aVideo+`<script>`+logPlay+`
v.addEventListener('click', e => { e.preventDefault(); play('l') });
v.addEventListener('playing', () => { for (let i = 1; i <= 100000; i++) v.volume = i / 100000 })</script>`)
	press(t, l, "v")
	start := waitVideo(t, sink)
	began := time.Now()
	l.SetVideo(start.Target, playing(start))
	got := waitVideo(t, sink)
	for got.Volume != 1 {
		got = waitVideo(t, sink)
	}
	t.Logf("100,000 changes from a script took %s", time.Since(began))
	if got.Kind != jsvm.VideoSound || got.Muted || got.Start != start.Start {
		t.Errorf("%+v", got)
	}
	noMessage(t, sink, 50*time.Millisecond, isVideo)
}

func TestVideoSoundWithoutScripts(t *testing.T) {
	for name, c := range map[string]struct {
		attr  string
		muted bool
	}{"muted": {"muted ", true}, "not muted": {"", false}} {
		page := `<p><video ` + c.attr + `id=v width=200 height=100 src="clip.mp4"></video></p>`
		check := func(t *testing.T, got VideoMsg) {
			t.Helper()
			if got.Kind != jsvm.VideoPlay || got.Muted != c.muted || got.Volume != 1 {
				t.Errorf("%+v", got)
			}
		}
		t.Run(name+", scripts off", func(t *testing.T) {
			off := testProfile.WithVideo()
			off.Scripts = profile.ScriptsOff
			l, sink := videoLoop(t, off, page)
			press(t, l, "v")
			check(t, waitVideo(t, sink))
		})
		t.Run(name+", stopped", func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			sink := make(chanSink, 256)
			l := New(ctx, Config{Profile: testProfile.WithVideo(), Width: 400, MinFrame: time.Millisecond, Script: jsvm.Config{Slice: 20 * time.Millisecond, Strikes: 1}}, sink)
			go l.Run()
			l.LoadPage(page+`<script>for(;;);</script>`, "https://example.test/dir/page", nil)
			f := waitFor(t, sink, func(m tea.Msg) bool { f, ok := m.(FrameMsg); return ok && f.Err == nil && f.Result != nil }).(FrameMsg)
			if _, killed, _ := pageState(t, l); !killed {
				t.Fatal("the page still runs")
			}
			l.ClickAt(centre(boxOf(t, f.Result, "v")))
			got := waitVideo(t, sink)
			if check(t, got); got.Start != 0 {
				t.Errorf("a start of the page's: %+v", got)
			}
		})
	}
}

// A sandboxed document can set what it likes on its element. Nobody is told,
// and a press still starts nothing.
func TestSandboxedFrameSound(t *testing.T) {
	page := aVideo + `<script>` + logPlay + `
v.addEventListener('volumechange', () => console.log('volume ' + v.muted + ' ' + v.volume));
v.addEventListener('click', e => { e.preventDefault(); v.muted = true; v.volume = 0.5; play('l') });
v.muted = true; v.volume = 0.25</script>`
	l, sink := videoLoop(t, testProfile.WithVideo(), frameOf("f", `sandbox="allow-scripts"`, page))
	waitLog(t, sink, "iframe: volume true 0.25")
	onLoop(l, func() {
		d := inner(l, "f")
		if _, err := d.page.Sandbox.Dispatch(jsvm.Event{Type: "click", Target: d.page.Tree.ByID("v").ID(), Press: d.page.Sandbox.NewPress()}); err != nil {
			t.Error(err)
		}
	})
	waitLog(t, sink, "iframe: l: NotSupportedError")
	noMessage(t, sink, 100*time.Millisecond, isVideo)
}
