// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	tea "charm.land/bubbletea/v2"

	"nimbleterminal.dev/ntbrowser/loop"
)

// embedPage behaves as an embedded player for an event does: it counts down,
// loads itself again when the event begins, tries to play at once, and shows a
// button when the browser says no. Its framework is busy for a while at load.
const embedPage = `<!doctype html><style>body{margin:0}#app{position:relative;width:100%;height:100vh;background:#123}
button{position:absolute;left:0;top:0;width:100%;height:100%}video{width:100%;height:100%}</style><div id=app></div><script>
const stage = '{STAGE}', app = document.getElementById('app');
for (const end = Date.now() + 60; Date.now() < end;);
console.log('stage ' + stage);
setInterval(async () => {
	const now = await (await fetch('/stage')).text();
	if (now !== stage) location.reload();
}, 100);
if (stage !== 'live') app.textContent = 'Starts soon';
else {
	const v = document.createElement('video');
	if (!v.canPlayType('application/vnd.apple.mpegurl')) console.log('no HLS');
	v.src = '/live.m3u8';
	v.playsInline = v.muted = true;
	app.append(v);
	v.addEventListener('playing', () => console.log('playing ' + [!v.paused, v.readyState >= 3, innerWidth > innerHeight].join()));
	const start = async () => {
		try { await v.play(); app.querySelector('button')?.remove(); console.log('started') }
		catch (e) {
			if (e.name !== 'NotAllowedError' || app.querySelector('button')) return console.log(e.name);
			const b = document.createElement('button');
			b.textContent = 'Play';
			b.addEventListener('click', e => { if (e.target.closest('#app')) start() });
			app.append(b);
			console.log('button');
		}
	};
	start();
}
</script>`

// embedSite serves the page and, from another origin, the player. It returns the
// stage of the event.
func embedSite(site, other *videoSite) *atomic.Value {
	stage := new(atomic.Value)
	stage.Store("countdown")
	other.mux.HandleFunc("/stage", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(stage.Load().(string))) })
	other.mux.HandleFunc("/embed", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(strings.Replace(embedPage, "{STAGE}", stage.Load().(string), 1)))
	})
	site.page("/", `<h1>New Year's Eve</h1><iframe id=f title="Ball drop" src="`+other.URL+`/embed" style="width:100%; aspect-ratio:16/9; border:0"></iframe><p>after`)
	return stage
}

func TestEmbedJourney(t *testing.T) {
	t.Parallel()
	site, other := newVideoSite(t), newVideoSite(t)
	stage := embedSite(site, other)
	r := live(t, liveProfile(), site.URL+"/")

	r.log("stage countdown")
	r.until("a second look at the stage", func() bool { return other.count("/stage") > 1 })
	stage.Store("live")
	r.log("stage live")
	r.log("button")
	if n := other.count("/embed"); n != 2 || r.m.player != nil || other.count("/live.m3u8") != 0 {
		t.Fatalf("%d loads of the iframe, %d of the video before the click", n, other.count("/live.m3u8"))
	}
	r.click("f")
	r.log("playing true,true,true")
	r.log("started")
	if r.m.player == nil || r.m.current.String() != site.URL+"/" || len(r.m.history) != 1 {
		t.Errorf("player %v, at %v", r.m.player != nil, r.m.current)
	}
	r.key(tea.KeyPressMsg{Code: tea.KeyEscape})
	r.click("f") // the video itself: its default action
	r.log("playing true,true,true")
	if slices.Contains(r.logs, "iframe: no HLS") || other.count("/embed") != 2 {
		t.Errorf("console %q, %d loads", r.logs, other.count("/embed"))
	}
}

// The same, without a mouse. The reader waits inside the iframe, which loads
// itself again when the event begins.
func TestEmbedJourneyByKeyboard(t *testing.T) {
	t.Parallel()
	for _, glynx := range []bool{false, true} {
		t.Run(fmt.Sprintf("glynx=%v", glynx), func(t *testing.T) {
			t.Parallel()
			site, other := newVideoSite(t), newVideoSite(t)
			stage := embedSite(site, other)
			r := liveApp(t, liveProfile(), site.URL+"/", glynx)
			r.log("stage countdown")
			next := keyTab
			if glynx {
				next = keyDown
			}
			r.focusOn(next, "Ball drop")
			r.press(keyEnter, "the way in", func() bool { return r.m.embeddedFocus })
			stage.Store("live")
			r.log("stage live")
			r.log("button")
			r.focusOn(keyTab, "Play")
			starts := func() bool { return r.m.player != nil || r.m.loadingVideo != nil }
			r.press(keyEnter, "a start", starts)
			r.log("playing true,true,true")
			r.log("started")
			p := r.m.player
			if !p.inline() || !p.keys || other.count("/embed") != 2 || len(r.m.history) != 1 {
				t.Fatalf("%+v, %d loads", p, other.count("/embed"))
			}
			r.key(keySpace)
			if p.playing {
				t.Error("Space does not pause")
			}
			r.key(keyEsc) // the video ends, the reader is still in the iframe
			if r.m.player != nil || !r.m.embeddedFocus {
				t.Fatal("Esc")
			}
			r.press(keyTab, "focus on the video", func() bool { return r.m.focus.Video != (loop.VideoTarget{}) })
			r.press(keyEnter, "a start", starts)
			r.log("playing true,true,true")
			r.key(keyTab) // from the video to its document
			if r.m.player.keys || !r.m.embeddedFocus {
				t.Error("Tab does not give the keys back")
			}
		})
	}
}
