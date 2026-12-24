// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"nimbleterminal.dev/ntmediabox"

	"nimbleterminal.dev/ntbrowser/hls"
	"nimbleterminal.dev/ntbrowser/internal/hlstest"
	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/loop"
	"nimbleterminal.dev/ntbrowser/profile"
)

// Space and Enter on a focused <video> are presses, as on a button.
func TestKeysStartFocusedVideo(t *testing.T) {
	for name, key := range map[string]tea.KeyPressMsg{"space": {Code: tea.KeySpace, Text: " "}, "enter": {Code: tea.KeyEnter}} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			sink := make(chanSink, 256)
			p := openProfile(profile.MediaVideo)
			l := loop.New(ctx, loop.Config{Profile: p, Width: 400, MinFrame: 5 * time.Millisecond}, sink)
			go l.Run()
			srv := videoServer(t)
			m := New(l, p, Options{Start: srv.URL + "/"})
			m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
			until := func(done func(tea.Msg) bool) {
				t.Helper()
				deadline := time.After(patience)
				for {
					select {
					case <-deadline:
						t.Fatal("timed out")
					case msg := <-sink:
						_, cmd := m.Update(msg)
						drive(m, cmd)
						if done(msg) {
							return
						}
					}
				}
			}
			m.Update(pageLoadedMsg{seq: m.navSeq, base: mustURL(t, srv.URL+"/"), html: `<p><video id=v width=100 height=50 src="clip.mp4"></video></p>`})
			until(func(tea.Msg) bool { return m.frameInputReady() })
			m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
			until(func(tea.Msg) bool { return m.focus.Control.Kind == "video" && m.frameInputReady() })
			m.Update(key)
			until(func(msg tea.Msg) bool {
				v, ok := msg.(loop.VideoMsg)
				return ok && v.Kind == jsvm.VideoPlay && v.Href == srv.URL+"/clip.mp4"
			})
		})
	}
}

// videoSite is a server with pages, a file, an HLS stream and a recording.
type videoSite struct {
	*httptest.Server
	mux     *http.ServeMux
	live    *hlstest.Server
	mu      sync.Mutex
	hits    map[string]int
	cookies map[string]string // the last Cookie header for each path
}

func newVideoSite(t *testing.T) *videoSite {
	s := &videoSite{mux: http.NewServeMux(), live: liveSite(), hits: map[string]int{}, cookies: map[string]string{}}
	s.mux.Handle("/live.m3u8", s.live)
	s.mux.Handle("/v/", s.live)
	s.mux.Handle("/s/", s.live)
	s.mux.HandleFunc("/clip.mp4", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Write(make([]byte, 2048))
	})
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.hits[r.URL.Path]++
		s.cookies[r.URL.Path] = r.Header.Get("Cookie")
		s.mu.Unlock()
		s.mux.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *videoSite) page(path, body string) {
	s.mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<!doctype html><style>body{margin:0}</style>"+body)
	})
}

func (s *videoSite) count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[path]
}

// element is a page or iframe document that is all video.
func element(src, script string) string {
	return `<video id=v style="width:320px;height:180px" src="` + src + `"></video><script>
const v = document.getElementById('v');
for (const e of ['playing', 'pause', 'ended', 'error', 'emptied', 'seeked']) v.addEventListener(e, () => console.log(e));
v.addEventListener('click', () => v.play().then(() => console.log('plays'), e => console.log('play: ' + e.name)));
` + script + `</script>`
}

func framed(id, src string) string {
	return `<iframe id=` + id + ` style="width:320px;height:180px" src="` + src + `"></iframe>`
}

func TestElementPlays(t *testing.T) {
	t.Parallel()
	for _, src := range []string{"/clip.mp4", "/live.m3u8"} {
		for _, inFrame := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s framed=%v", src, inFrame), func(t *testing.T) {
				t.Parallel()
				site, other := newVideoSite(t), newVideoSite(t)
				target := "v"
				if inFrame {
					target = "f"
					site.page("/", framed("f", other.URL+"/embed"))
					other.page("/embed", element(src, `v.addEventListener('playing', () => console.log([v.paused, v.readyState >= 3, v.videoWidth / v.videoHeight > 0].join()))`))
				} else {
					site.page("/", element(src, `v.addEventListener('playing', () => console.log([v.paused, v.readyState >= 3, v.videoWidth / v.videoHeight > 0].join()))`))
				}
				r := live(t, liveProfile(), site.URL+"/")
				r.click(target)
				r.log("playing")
				r.log("false,true,true")
				r.log("plays")
				if r.m.player == nil || r.m.player.frames == 0 {
					t.Error("play() resolved before the first picture")
				}
				if len(r.m.history) != 1 || r.m.current.String() != site.URL+"/" {
					t.Errorf("at %v, history %v", r.m.current, r.m.history)
				}
				r.key(tea.KeyPressMsg{Code: tea.KeyEscape})
				r.log("pause")
				if r.m.player != nil || dirEntries(t, r.dir) != 0 {
					t.Error("Esc left something")
				}
			})
		}
	}
}

func TestElementAuthority(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		nav      NavMode
		hosts    []string
		prompts  bool
		refusal  string
		requests int
	}{
		"free":             {nav: NavFree, requests: 1},
		"confirm":          {nav: NavConfirm, prompts: true},
		"allowlist":        {nav: NavAllowlist, refusal: "NotSupportedError"},
		"allowlist listed": {nav: NavAllowlist, hosts: []string{"127.0.0.1"}, requests: 1},
		"off":              {nav: NavOff, refusal: "NotSupportedError"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site, other := newVideoSite(t), newVideoSite(t)
			site.page("/", framed("f", other.URL+"/embed"))
			other.page("/embed", element("/live.m3u8", ""))
			p := liveProfile()
			p.Navigate, p.Hosts = c.nav, c.hosts
			r := live(t, p, site.URL+"/")
			r.click("f")
			switch {
			case c.prompts:
				r.until("the prompt", func() bool { return r.m.pendingVideo != nil })
			case c.refusal != "":
				r.log("error")
				r.log("play: " + c.refusal)
				if r.m.player != nil || !strings.Contains(r.seen, "\nvideo: blocked: ") {
					t.Errorf("status lines %s", r.seen)
				}
			default:
				r.log("plays")
			}
			if n := other.count("/live.m3u8"); n != c.requests {
				t.Errorf("%d requests", n)
			}
		})
	}
}

func TestElementPrompt(t *testing.T) {
	t.Parallel()
	prompted := func(t *testing.T, src, script string, handle func(*videoSite)) (*liveRig, *videoSite, *videoSite) {
		t.Helper()
		t.Parallel()
		site, other := newVideoSite(t), newVideoSite(t)
		if handle != nil {
			handle(other)
		}
		site.page("/", `<div id=top>`+element(other.URL+src, script)+`</div>`)
		site.page("/other", "<p>other")
		p := liveProfile()
		p.Navigate, p.ScriptNavigation = NavConfirm, profile.ScriptNavConfirm
		r := live(t, p, site.URL+"/")
		r.click("v")
		r.until("the prompt", func() bool { return r.m.pendingVideo != nil })
		if want := "Play video from " + mustURL(t, other.URL).Host + "? Enter to play · Esc to stay"; !strings.Contains(statusLines(r.m), want) {
			t.Fatalf("%q, want %q", statusLines(r.m), want)
		}
		if ps := r.m.View().ProgramStatus; ps == nil || ps.State != tea.ProgramStateBlocked {
			t.Errorf("program status %+v", ps)
		}
		if n := other.count(src); n != 0 {
			t.Errorf("%d requests before the answer", n)
		}
		return r, site, other
	}
	enter, esc := tea.KeyPressMsg{Code: tea.KeyEnter}, tea.KeyPressMsg{Code: tea.KeyEscape}

	t.Run("enter", func(t *testing.T) {
		r, _, other := prompted(t, "/clip.mp4", "", nil)
		r.key(enter)
		r.log("plays")
		if len(r.m.history) != 1 || other.count("/clip.mp4") != 1 {
			t.Errorf("history %v, %d requests", r.m.history, other.count("/clip.mp4"))
		}
	})
	t.Run("enter, but it is a page", func(t *testing.T) {
		r, site, other := prompted(t, "/page", "", func(s *videoSite) { s.page("/page", "<title>evil</title>") })
		r.key(enter)
		r.log("play: NotSupportedError")
		r.idle(50 * time.Millisecond)
		if len(r.m.history) != 1 || r.m.current.String() != site.URL+"/" || r.m.player != nil || other.count("/page") != 1 {
			t.Errorf("at %v", r.m.current)
		}
	})
	t.Run("esc", func(t *testing.T) {
		r, _, other := prompted(t, "/clip.mp4", "", nil)
		r.key(esc)
		r.log("play: NotAllowedError")
		if r.m.pendingVideo != nil || other.count("/clip.mp4") != 0 {
			t.Error("Esc did not close it")
		}
	})
	for name, script := range map[string]string{
		"pause":   `v.pause()`,
		"src":     `v.src = '/clip2.mp4'`,
		"load":    `v.load()`,
		"removal": `v.remove()`,
	} {
		t.Run("the page takes it back by "+name, func(t *testing.T) {
			r, _, other := prompted(t, "/clip.mp4", `v.addEventListener('click', () => setTimeout(() => { `+script+` }, 300))`, nil)
			r.log("play: AbortError")
			r.until("the prompt to close", func() bool { return r.m.pendingVideo == nil })
			r.key(enter)
			r.idle(50 * time.Millisecond)
			if r.m.player != nil || other.count("/clip.mp4") != 0 {
				t.Error("played anyway")
			}
		})
	}
	// A page that asks something else at once would get the Enter that the reader
	// means for what is on the page.
	t.Run("no other question for a second after esc", func(t *testing.T) {
		r, _, other := prompted(t, "/clip.mp4", `v.addEventListener('click', () => setInterval(() => { location.href = '/other' }, 400))`, nil)
		for _, what := range []string{"the video", "the address"} {
			r.key(esc)
			closed := time.Now()
			if r.m.prompting() {
				t.Fatalf("Esc did not close the question about %s", what)
			}
			r.until("the next question", func() bool { return r.m.pendingNav != "" })
			if after := time.Since(closed); after < askAgainAfter {
				t.Errorf("another question %v after Esc on that about %s", after, what)
			}
		}
		r.m.profile.ScriptPrompts, r.m.pendingNav, r.m.pendingScript, r.m.tookBack = true, "", nil, time.Time{}
		r.update(loop.ScriptPermissionMsg{ID: 1, Navigation: r.m.documentNav, Source: r.m.current.String(), Destination: "https://scripts.test"})
		if r.key(esc); r.m.prompting() || !r.m.justTookBack() {
			t.Error("no pause after Esc on the question about a script")
		}
		if other.count("/clip.mp4") != 0 || len(r.m.history) != 1 {
			t.Error("something was opened")
		}
	})
	t.Run("no other question for a second after a click", func(t *testing.T) {
		r, _, _ := prompted(t, "/clip.mp4", `v.addEventListener('click', () => setInterval(() => { location.href = '/other' }, 400))`, nil)
		r.start(r.m.admit(loop.NavigateMsg{Href: "https://[bad"})) // the reader's, and it leads nowhere
		closed := time.Now()
		if r.m.prompting() {
			t.Fatal("the click did not close the question")
		}
		r.until("the next question", func() bool { return r.m.pendingNav != "" })
		if after := time.Since(closed); after < askAgainAfter {
			t.Errorf("another question after %v", after)
		}
	})
	t.Run("the reader can ask at once", func(t *testing.T) {
		r, _, _ := prompted(t, "/clip.mp4", "", nil)
		r.key(esc)
		r.log("play: NotAllowedError")
		r.click("v")
		r.until("the question", func() bool { return r.m.pendingVideo != nil })
		if !r.m.justTookBack() {
			t.Skip("too slow to tell")
		}
	})
	t.Run("nothing covers it", func(t *testing.T) {
		r, site, _ := prompted(t, "/clip.mp4", `v.addEventListener('click', () => setTimeout(() => { location.href = '/other'; document.body.append('more'); console.error('look here') }, 50))`, nil)
		r.log("look here")
		r.idle(50 * time.Millisecond)
		if got := statusLines(r.m); !strings.Contains(got, "Play video from") || r.m.pendingNav != "" || r.m.current.String() != site.URL+"/" {
			t.Errorf("%q, address prompt %q", got, r.m.pendingNav)
		}
		r.m.profile.ScriptPrompts = true
		ask := loop.ScriptPermissionMsg{ID: 1, Navigation: r.m.documentNav, Source: r.m.current.String(), Destination: "https://scripts.test"}
		r.update(ask)
		if len(r.m.scriptPermissions) != 0 {
			t.Error("a script prompt opened as well")
		}
		r.key(esc)
		r.update(ask)
		if len(r.m.scriptPermissions) != 1 {
			t.Fatal("no script prompt without it either")
		}
		r.beneath("v")
		r.log("play: NotAllowedError")
		r.log("play: NotAllowedError")
		if r.m.pendingVideo != nil || len(r.m.scriptPermissions) != 1 {
			t.Error("the video prompt took the place of the script prompt")
		}
	})
	t.Run("the whole host or no play", func(t *testing.T) {
		r, _, other := prompted(t, "/clip.mp4", "", nil)
		r.update(tea.WindowSizeMsg{Width: 40, Height: 24})
		if got := statusLines(r.m); !strings.Contains(got, mustURL(t, other.URL).Host+"?\n Enter play · Esc stay") {
			t.Errorf("40 columns: %q", got)
		}
		r.update(tea.WindowSizeMsg{Width: 24, Height: 24})
		r.key(enter)
		if r.m.pendingVideo == nil || r.m.loadingVideo != nil || !strings.Contains(statusLines(r.m), "Widen terminal") {
			t.Errorf("24 columns: %q", statusLines(r.m))
		}
	})
	t.Run("it covers no other prompt", func(t *testing.T) {
		t.Parallel()
		site, other := newVideoSite(t), newVideoSite(t)
		site.page("/", element(other.URL+"/clip.mp4", ""))
		p := liveProfile()
		p.Navigate = NavConfirm
		r := live(t, p, site.URL+"/")
		r.m.admit(loop.NavigateMsg{Href: other.URL + "/elsewhere"})
		r.click("v")
		r.log("play: NotAllowedError")
		if r.m.pendingVideo != nil || r.m.pendingNav != other.URL+"/elsewhere" || !strings.Contains(statusLines(r.m), "Open "+other.URL) {
			t.Errorf("%q", statusLines(r.m))
		}
	})
	for name, leave := range map[string]func(*liveRig){
		"a link":  func(r *liveRig) { r.start(r.m.admit(loop.NavigateMsg{Href: r.m.current.String() + "other"})) },
		"reload":  func(r *liveRig) { r.key(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl}) },
		"quit":    func(r *liveRig) { r.key(tea.KeyPressMsg{Code: 'q', Text: "q"}) },
		"address": func(r *liveRig) { r.start(r.m.navigate(r.m.current.String()+"other", pushNew, reachAny, byReader)) },
	} {
		t.Run("closed by "+name, func(t *testing.T) {
			r, _, _ := prompted(t, "/clip.mp4", "", nil)
			leave(r)
			if r.m.pendingVideo != nil {
				t.Error("still open")
			}
		})
	}
}

func TestElementAnswerMustBeMedia(t *testing.T) {
	t.Parallel()
	answer := func(typ string, status int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { // the site is closed, and waits for this, before the test ends
			w.Header().Set("Content-Type", typ)
			w.WriteHeader(status)
			for range 1 << 10 { // more than any buffer on the way
				if _, err := w.Write(make([]byte, 32<<10)); err != nil {
					return
				}
			}
			t.Error("the whole body was read")
		}
	}
	for name, h := range map[string]http.Handler{
		"a page":            answer("text/html", 200),
		"a redirect to one": http.RedirectHandler("/html", http.StatusFound),
		"an image":          answer("image/png", 200),
		"404 video":         answer("video/mp4", 404),
		"500 video":         answer("video/mp4", 500),
		"404 stream":        answer("application/vnd.apple.mpegurl", 404),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site := newVideoSite(t)
			site.mux.Handle("/thing", h)
			site.mux.Handle("/html", answer("text/html", 200))
			site.page("/", element("/thing", `v.addEventListener('error', () => console.log('code ' + v.error.code))`))
			r := live(t, liveProfile(), site.URL+"/")
			r.click("v")
			r.log("code 4")
			r.log("play: NotSupportedError")
			if r.m.player != nil || len(r.m.history) != 1 || !strings.Contains(r.seen, "\nvideo: ") || dirEntries(t, r.dir) != 0 {
				t.Errorf("history %v, status lines %s", r.m.history, r.seen)
			}
		})
	}
}

func TestElementAddress(t *testing.T) {
	t.Parallel()
	for _, src := range []string{"file:///etc/hosts", "data:video/mp4;base64,AAAA", "blob:https://example.test/1", "javascript:alert(1)"} {
		site := newVideoSite(t)
		site.page("/", element(src, ""))
		r := live(t, liveProfile(), site.URL+"/")
		r.click("v")
		r.log("play: NotSupportedError")
		if r.m.player != nil || r.m.loadingVideo != nil {
			t.Errorf("%s was tried", src)
		}
	}
}

func TestFramedVideoSendsNoCookies(t *testing.T) {
	t.Parallel()
	for _, inFrame := range []bool{true, false} {
		t.Run(fmt.Sprintf("framed=%v", inFrame), func(t *testing.T) {
			t.Parallel()
			site := newVideoSite(t)
			encrypt(t, site.live, make([]byte, 16))
			answer := site.live.Answer
			site.live.Answer = func(w http.ResponseWriter, r *http.Request) bool {
				w.Header().Add("Set-Cookie", "from"+strings.NewReplacer("/", "_", ".", "_").Replace(r.URL.Path)+"=1; Path=/")
				return answer(w, r)
			}
			site.mux.Handle("/hop", http.RedirectHandler("/live.m3u8", http.StatusFound))
			target := "v"
			if inFrame {
				target = "f"
				site.page("/", framed("f", "/embed"))
				site.page("/embed", element("/hop", ""))
			} else {
				site.page("/", element("/hop", ""))
			}
			p := liveProfile()
			r := live(t, p, site.URL+"/")
			r.m.policy.Cookies.Set(mustURL(t, site.URL), "id=reader; Path=/", false)
			r.click(target)
			r.until("a refresh", func() bool {
				return site.count("/v/360.m3u8") > 1 && site.count("/s/key") > 0
			})
			jar := r.m.policy.Cookies.Document(site.URL + "/")
			site.mu.Lock()
			defer site.mu.Unlock()
			seen := 0
			for path, sent := range site.cookies {
				if path == "/hop" || path == "/live.m3u8" || strings.HasPrefix(path, "/v/") || strings.HasPrefix(path, "/s/") {
					seen++
					if (sent != "") == inFrame || !inFrame && !strings.Contains(sent, "id=reader") {
						t.Errorf("%s was sent %q", path, sent)
					}
				}
			}
			if seen < 5 {
				t.Errorf("only %d kinds of requests: %v", seen, site.cookies)
			}
			if kept := strings.Contains(jar, "from_"); kept == inFrame {
				t.Errorf("the store holds %q", jar)
			}
		})
	}
}

func TestElementStopsWhileLoading(t *testing.T) {
	t.Parallel()
	for name, leave := range map[string]func(*liveRig){
		"esc":    func(r *liveRig) { r.key(tea.KeyPressMsg{Code: tea.KeyEscape}) },
		"reload": func(r *liveRig) { r.key(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl}) },
		"back":   func(r *liveRig) { r.m.history, r.m.hIndex = append(r.m.history, "x"), 1; r.start(r.m.step(-1)) },
	} {
		for _, begun := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, begun=%v", name, begun), func(t *testing.T) {
				t.Parallel()
				site := newVideoSite(t)
				asked, ended := make(chan struct{}, 1), make(chan struct{}, 1)
				site.mux.HandleFunc("/slow.mp4", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "video/mp4")
					if begun {
						w.Write(make([]byte, 64))
						w.(http.Flusher).Flush()
					}
					asked <- struct{}{}
					<-r.Context().Done()
					ended <- struct{}{}
				})
				again := make(chan struct{})
				first := true
				site.mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) {
					if !first {
						<-again // so that the page is still there to hear of it
					}
					first = false
					w.Header().Set("Content-Type", "text/html")
					io.WriteString(w, element("/slow.mp4", ""))
				})
				defer close(again)
				r := live(t, liveProfile(), site.URL+"/")
				r.click("v")
				r.until("the request", func() bool { return len(asked) > 0 })
				leave(r)
				r.log("play: AbortError")
				r.until("its end", func() bool { return len(ended) > 0 })
				r.idle(50 * time.Millisecond)
				if r.m.player != nil || r.m.loadingVideo != nil || dirEntries(t, r.dir) != 0 {
					t.Error("something is left")
				}
			})
		}
	}
}

func TestTwoFramesTakeTurns(t *testing.T) {
	t.Parallel()
	site := newVideoSite(t)
	site.page("/", framed("a", "/embed?a")+framed("b", "/embed?b"))
	site.page("/embed", element("/live.m3u8", `for (const e of ['playing', 'pause', 'timeupdate']) v.addEventListener(e, () => console.log(location.search + ' ' + e))`))
	r := live(t, liveProfile(), site.URL+"/")
	r.click("a")
	r.log("?a playing")
	r.playing()
	first := r.m.player
	r.until("the end of the first", func() bool {
		if !slices.Contains(r.logs, "iframe: ?a pause") {
			r.beneath("b") // the first goes on reporting, which is no answer to this click
			r.idle(100 * time.Millisecond)
		}
		return slices.Contains(r.logs, "iframe: ?a pause")
	})
	r.log("?a pause")
	r.log("?b playing")
	if r.m.player == nil || r.m.player == first {
		t.Fatal("still the first")
	}
	r.logs = nil
	r.key(tea.KeyPressMsg{Code: tea.KeyEscape})
	r.log("?b pause")
	r.idle(300 * time.Millisecond) // longer than between two reports
	if slices.ContainsFunc(r.logs, func(l string) bool { return strings.Contains(l, "?a") }) {
		t.Errorf("the first heard of the second: %q", r.logs)
	}
}

func TestElementEndAndFailureUncoverThePage(t *testing.T) {
	t.Parallel()
	set := func(r *liveRig, st ntmediabox.State) { r.d.mu.Lock(); r.d.state = st; r.d.mu.Unlock() }
	fail := func(r *liveRig) { r.d.smu.Lock(); r.d.fail = "broken"; r.d.smu.Unlock() }
	for name, c := range map[string]struct {
		src    string
		end    func(*liveRig, *videoSite)
		event  string
		status string
	}{
		"a file ends":         {"/clip.mp4", func(r *liveRig, _ *videoSite) { set(r, ntmediabox.Ended) }, "ended", ""},
		"a file fails":        {"/clip.mp4", func(r *liveRig, _ *videoSite) { set(r, ntmediabox.Failed) }, "error", "can't play"},
		"a stream ends":       {"/live.m3u8", nil, "ended", ""},
		"a stream fails":      {"/live.m3u8", func(r *liveRig, _ *videoSite) { fail(r) }, "error", "can't play: broken"},
		"the helper has died": {"/live.m3u8", func(r *liveRig, _ *videoSite) { r.end.Close() }, "error", helperStopped},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site := newVideoSite(t)
			if c.end == nil {
				recorded := recordedSite(2)
				site.live.Live, site.live.Window, site.live.Count = recorded.Live, recorded.Window, recorded.Count
			}
			site.page("/", element(c.src, ""))
			r := live(t, liveProfile(), site.URL+"/")
			r.click("v")
			r.log("playing") // the short stream may have ended by now
			if c.end != nil {
				c.end(r, site)
			}
			r.log(c.event)
			if r.m.player != nil || !strings.Contains(r.seen, "\nvideo: "+c.status) && c.status != "" || dirEntries(t, r.dir) != 0 {
				t.Errorf("player %v, status lines %s", r.m.player != nil, r.seen)
			}
			if c.event == "ended" {
				r.click("v") // and again, from the start
				r.log("playing")
			}
		})
	}
	t.Run("a stall does not", func(t *testing.T) {
		t.Parallel()
		site := newVideoSite(t)
		site.page("/", element("/live.m3u8", `v.addEventListener('waiting', () => console.log('waiting ' + v.paused))`))
		r := live(t, liveProfile(), site.URL+"/")
		r.click("v")
		r.log("playing")
		p := r.m.player
		r.update(streamStateMsg{p.stream, hls.State{Phase: hls.Stalled, Live: true}})
		r.log("waiting false")
		if r.m.player != p {
			t.Error("the video has gone")
		}
	})
}

// Whatever takes the video away ends the requests of its stream as well.
func TestElementStopReasons(t *testing.T) {
	t.Parallel()
	after := func(script string) string {
		return `v.addEventListener('playing', () => setTimeout(() => { ` + script + ` }, 50))`
	}
	for name, c := range map[string]struct {
		script string // in the iframe
		top    string // in the page
		do     func(*liveRig)
	}{
		"removed":         {script: after(`v.remove()`)},
		"another src":     {script: after(`v.src = '/clip.mp4'`)},
		"load":            {script: after(`v.load()`)},
		"iframe removed":  {top: `addEventListener('message', () => document.getElementById('f').remove())`},
		"iframe replaced": {top: `addEventListener('message', () => { document.getElementById('f').src = '/other' })`},
		"iframe reloads":  {script: after(`location.reload()`)},
		"esc":             {do: func(r *liveRig) { r.key(tea.KeyPressMsg{Code: tea.KeyEscape}) }},
		"the reader leaves": {do: func(r *liveRig) {
			r.start(r.m.navigate(r.m.current.String()+"other", pushNew, reachAny, byReader))
		}},
		"the page leaves": {top: `addEventListener('message', () => { location.href = '/other' })`},
		"quit":            {do: func(r *liveRig) { r.key(tea.KeyPressMsg{Code: 'q', Text: "q"}) }},
		"cleanup":         {do: func(r *liveRig) { r.m.Cleanup(); r.m.player = nil }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site := newVideoSite(t)
			site.page("/{$}", framed("f", "/embed")+`<script>`+c.top+`</script>`)
			if c.top != "" {
				c.script = after(`parent.postMessage('plays', '*')`)
			}
			site.page("/embed", element("/live.m3u8", c.script))
			site.page("/other", "<p>other")
			p := liveProfile()
			p.ScriptNavigation = profile.ScriptNavOrigin
			r := live(t, p, site.URL+"/")
			r.click("f")
			r.playing()
			if c.do != nil {
				c.do(r)
			}
			r.until("the end of the player", func() bool { return r.m.player == nil })
			r.idle(200 * time.Millisecond) // what was under way
			requests := func() int { return len(site.live.Requests("/v/")) + len(site.live.Requests("/s/")) }
			before := requests()
			r.idle(2200 * time.Millisecond) // more than two refreshes
			if n := requests() - before; n != 0 {
				t.Errorf("%d requests afterwards", n)
			}
		})
	}
}

func TestScriptPauseAndSeek(t *testing.T) {
	t.Parallel()
	const script = `let n = 0; v.addEventListener('playing', () => { if (++n === 1) setTimeout(() => { v.currentTime = 25; console.log('at ' + v.currentTime); v.pause() }, 50) });`
	t.Run("file", func(t *testing.T) {
		t.Parallel()
		site := newVideoSite(t)
		site.page("/", element("/clip.mp4", script))
		r := live(t, liveProfile(), site.URL+"/")
		r.click("v")
		r.log("playing")
		r.log("at 25")
		r.log("seeked")
		r.until("the helper to pause", func() bool { return r.d.saw("seek 25s") && r.d.saw("pause") })
		if r.m.player == nil || r.m.player.playing {
			t.Fatal("not paused")
		}
		r.beneath("v") // starts it again where it is
		r.log("playing")
		if !r.m.player.playing || site.count("/clip.mp4") != 1 {
			t.Errorf("playing %v, %d requests", r.m.player.playing, site.count("/clip.mp4"))
		}
	})
	t.Run("stream", func(t *testing.T) {
		t.Parallel()
		site := newVideoSite(t)
		recorded := recordedSite(12)
		site.live.Live, site.live.Window, site.live.Count, site.live.Target, site.live.Length = false, 0, 12, recorded.Target, recorded.Length
		site.page("/", element("/live.m3u8", script))
		r := live(t, liveProfile(), site.URL+"/")
		r.d.room = 50 << 10
		r.click("v")
		r.log("seeked")
		r.until("the pause", func() bool { return strings.Contains(statusLines(r.m), "⏸ 0:20 / 2:00") })
		r.log("playing")
		r.beneath("v")
		r.log("playing")
		if n, _ := r.d.streams(); n != 2 || site.count("/live.m3u8") != 1 {
			t.Errorf("%d streams, %d requests for the playlist", n, site.count("/live.m3u8"))
		}
	})
	t.Run("the reader's pause", func(t *testing.T) {
		t.Parallel()
		site := newVideoSite(t)
		site.page("/", element("/live.m3u8", ""))
		r := live(t, liveProfile(), site.URL+"/")
		r.click("v")
		r.log("playing")
		r.key(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
		r.log("pause")
		r.key(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
		r.log("playing")
	})
}
