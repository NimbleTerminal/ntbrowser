// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/loop"
	"nimbleterminal.dev/ntbrowser/profile"
)

// turns is a page or iframe where each click does the next of the steps.
func turns(script string, steps ...string) string {
	return `<video id=v style="width:320px;height:180px" src="/live.m3u8"></video><script>
const v = document.getElementById('v'), w = document.createElement('video'); document.body.append(w); w.style.display = 'none';
const start = (e, name) => e.play().then(() => console.log(name + ' plays'), x => console.log(name + ': ' + x.name));
const steps = [() => {` + strings.Join(steps, `}, () => {`) + `}]; let step = 0;
v.addEventListener('click', e => { e.preventDefault(); steps[step++ % steps.length]() });
` + script + `</script>`
}

// An iframe that goes takes every video along that it has started, not only
// the last.
func TestFrameTakesAllItsVideosAlong(t *testing.T) {
	t.Parallel()
	const remove = `<script>addEventListener('message', () => { document.getElementById('f').remove(); console.log('removed') })</script>`
	t.Run("playing", func(t *testing.T) {
		t.Parallel()
		site := newVideoSite(t)
		site.page("/", framed("f", "/embed")+remove)
		site.page("/embed", turns(`w.src = '/none.mp4'`, `start(v, 'v')`, `start(w, 'w')`, `parent.postMessage('go', '*')`))
		r := live(t, liveProfile(), site.URL+"/")
		r.click("f")
		r.log("v plays")
		r.beneath("f")
		r.log("w: NotSupportedError")
		if r.m.player == nil {
			t.Fatal("the first video has stopped")
		}
		r.beneath("f")
		r.log("removed")
		r.until("the end of the first video", func() bool { return r.m.player == nil })
	})
	t.Run("asked", func(t *testing.T) {
		t.Parallel()
		site, other := newVideoSite(t), newVideoSite(t)
		site.page("/", framed("f", "/embed")+remove)
		site.page("/embed", turns(`v.src = '`+other.URL+`/clip.mp4'; w.src = '/clip.mp4'`, `start(v, 'v')`, `start(w, 'w')`, `parent.postMessage('go', '*')`))
		p := liveProfile()
		p.Navigate = NavConfirm
		r := live(t, p, site.URL+"/")
		r.click("f")
		r.until("the question", func() bool { return r.m.pendingVideo != nil })
		r.click("f")
		r.log("w: NotAllowedError")
		r.click("f")
		r.log("removed")
		r.until("the end of the question", func() bool { return r.m.pendingVideo == nil })
	})
}

// The reader's Enter must answer the question that they read.
func TestPageCannotSwapItsQuestion(t *testing.T) {
	t.Parallel()
	for name, ask := range map[string]string{
		"location": `location.href = 'http://127.0.0.1:1/evil'`,
		"form":     `document.getElementById('q').submit()`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site, other := newVideoSite(t), newVideoSite(t)
			site.page("/", element(other.URL+"/clip.mp4", `v.addEventListener('click', () => {
 setTimeout(() => { v.pause(); `+ask+` }, 100);
 setTimeout(() => { `+ask+`; console.log('again') }, 1500) })`)+`<form id=q action="http://127.0.0.1:1/evil"><input name=a></form>`)
			p := liveProfile()
			p.Navigate, p.ScriptNavigation = NavConfirm, profile.ScriptNavConfirm
			r := live(t, p, site.URL+"/")
			r.click("v")
			r.until("the question", func() bool { return r.m.pendingVideo != nil })
			r.log("play: AbortError")
			r.idle(100 * time.Millisecond)
			if r.m.prompting() {
				t.Fatalf("another question in its place: %q", r.m.prompt())
			}
			r.log("again")
			r.until("a question of its own", func() bool { return r.m.pendingNav != "" })
		})
	}
}

// An address on the page's own site may not lead elsewhere, unless the reader
// has seen where.
func TestElementRedirectStaysWithinTheGate(t *testing.T) {
	t.Parallel()
	for _, nav := range []NavMode{NavConfirm, NavAllowlist} {
		for _, inFrame := range []bool{false, true} {
			t.Run(fmt.Sprintf("%v framed=%v", nav, inFrame), func(t *testing.T) {
				t.Parallel()
				site, other := newVideoSite(t), newVideoSite(t)
				site.mux.Handle("/hop", http.RedirectHandler(other.URL+"/clip.mp4", http.StatusFound))
				id := "v"
				if inFrame {
					id = "f"
					site.page("/", framed("f", "/embed"))
					site.page("/embed", element("/hop", ""))
				} else {
					site.page("/", element("/hop", ""))
				}
				p := liveProfile()
				p.Navigate = nav
				r := live(t, p, site.URL+"/")
				r.click(id)
				r.log("play: NotSupportedError")
				if site.count("/hop") != 1 || other.count("/clip.mp4") != 0 {
					t.Errorf("%d requests, %d elsewhere", site.count("/hop"), other.count("/clip.mp4"))
				}
			})
		}
	}
}

func TestPageTakesItsOwnVideoAlong(t *testing.T) {
	t.Parallel()
	site := newVideoSite(t)
	site.page("/{$}", element("/live.m3u8", `v.addEventListener('playing', () => { location.href = '/other' })`))
	site.page("/other", "<p>other")
	p := liveProfile()
	p.ScriptNavigation = profile.ScriptNavOrigin
	r := live(t, p, site.URL+"/")
	r.click("v")
	r.until("the other page", func() bool { return strings.HasSuffix(r.m.current.Path, "/other") })
	if r.m.player != nil {
		t.Error("its video plays on")
	}
}

// Starts that nobody waits for any more, or that something covers.
func TestStartsThatComeTooLate(t *testing.T) {
	t.Parallel()
	site := newVideoSite(t)
	site.page("/", element("/clip.mp4", ""))
	r := live(t, liveProfile(), site.URL+"/")
	start := loop.VideoMsg{VideoCommand: jsvm.VideoCommand{Kind: jsvm.VideoPlay, Start: 1, Seq: 1, Href: site.URL + "/clip.mp4"}, Target: loop.VideoTarget{Navigation: r.m.documentNav, Node: 1}}
	old := start
	old.Target.Navigation--
	r.start(r.m.onVideoCommand(old))
	r.m.media = &mediaView{}
	r.start(r.m.onVideoCommand(start))
	r.m.media = nil
	if r.m.loadingVideo != nil || r.m.player != nil {
		t.Fatal("a start of an old page, or beneath a picture, loads")
	}
	r.hold = func(msg tea.Msg) bool { _, loaded := msg.(elementLoadedMsg); return loaded }
	r.start(r.m.onVideoCommand(start))
	r.until("the download", func() bool { return len(r.held) == 1 })
	next := start
	next.Start, next.Href = 2, site.URL+"/none.mp4"
	r.start(r.m.onVideoCommand(next)) // before the finished download is delivered
	if dirEntries(t, r.dir) != 1 {
		t.Fatal("no file to remove")
	}
	r.release()
	r.until("the end of the second", func() bool { return r.m.loadingVideo == nil })
	r.until("an empty directory", func() bool { return dirEntries(t, r.dir) == 0 })
	if r.m.player != nil {
		t.Error("the first one plays")
	}
}

func TestHelperDiesDuringADownload(t *testing.T) {
	t.Parallel()
	site := newVideoSite(t)
	asked, answer := make(chan struct{}, 1), make(chan struct{})
	site.mux.HandleFunc("/slow.mp4", func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		<-answer
		w.Header().Set("Content-Type", "video/mp4")
		w.Write(make([]byte, 64))
	})
	site.page("/", element("/slow.mp4", ""))
	r := live(t, liveProfile(), site.URL+"/")
	r.click("v")
	r.until("the request", func() bool { return len(asked) > 0 })
	r.end.Close()
	r.until("the helper's end", func() bool { return r.m.bridge.dead.Load() })
	r.idle(50 * time.Millisecond)
	close(answer)
	r.log("play: NotSupportedError")
	if r.m.player != nil || dirEntries(t, r.dir) != 0 || !strings.Contains(r.seen, helperStopped) {
		t.Errorf("player %v, %d files, status %q", r.m.player, dirEntries(t, r.dir), r.seen)
	}
}

func TestTheLastPressWins(t *testing.T) {
	t.Parallel()
	site := newVideoSite(t)
	asked, answer := make(chan struct{}, 1), make(chan struct{})
	site.mux.HandleFunc("/slow.mp4", func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		select {
		case <-answer:
		case <-r.Context().Done():
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Write(make([]byte, 64))
	})
	site.page("/", turns(`w.src = '/slow.mp4'`, `start(v, 'v')`, `v.pause(); start(w, 'w')`, `start(v, 'v again')`))
	r := live(t, liveProfile(), site.URL+"/")
	r.click("v")
	r.log("v plays")
	r.beneath("v")
	r.until("the request", func() bool { return len(asked) > 0 })
	first := r.m.player
	if first == nil {
		t.Fatal("the first video has stopped")
	}
	r.beneath("v")
	r.log("w: AbortError")
	r.log("v again plays")
	close(answer)
	r.idle(100 * time.Millisecond)
	if r.m.player != first || !first.playing {
		t.Error("the other video took over")
	}
}

// Every seek is a message to the helper, and one of them can take it a while.
func TestSeeksAreFew(t *testing.T) {
	t.Parallel()
	site := newVideoSite(t)
	site.page("/", element("/clip.mp4", `v.addEventListener('playing', () => { let n = 0; const id = setInterval(() => { v.currentTime = ++n / 10; if (n === 200) { clearInterval(id); console.log('done') } }, 2) }, {once: true})`))
	r := live(t, liveProfile(), site.URL+"/")
	r.d.seekTakes = 50 * time.Millisecond
	r.click("v")
	began := time.Now()
	r.log("done")
	r.until("the last seek", func() bool { return r.d.saw("seek 20s") })
	n := 0
	r.d.mu.Lock()
	for _, op := range r.d.ops {
		if strings.HasPrefix(op, "seek") {
			n++
		}
	}
	r.d.mu.Unlock()
	if n > 60 {
		t.Errorf("%d seeks in %v", n, time.Since(began))
	}
	r.log("seeked")
}

// The host in the question is the one that will be asked, not a name that looks
// like another.
func TestQuestionShowsTheRealHost(t *testing.T) {
	m := &Model{cols: 120}
	for href, want := range map[string]string{
		"https://\u0430\u0440\u0440\u04cf\u0435.com/x": "xn--80ak6aa92e.com",
		"https://Cdn.Example:8443/x":                   "cdn.example:8443",
		"https://[::1]:80/x":                           "[::1]:80",
		"https://a\u202eb.com/":                        "",
	} {
		m.pendingVideo = &loop.VideoMsg{VideoCommand: jsvm.VideoCommand{Href: href}}
		question, whole := m.videoPrompt()
		if whole != (want != "") || whole && !strings.HasPrefix(question, "Play video from "+want+"?") || strings.ContainsRune(question, '\u202e') {
			t.Errorf("%q: %q %v", href, question, whole)
		}
	}
}
