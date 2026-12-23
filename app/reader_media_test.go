// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"nimbleterminal.dev/ntbrowser/loop"
	"nimbleterminal.dev/ntbrowser/profile"
)

// mediaSite serves a page, a video, and a page address that redirects to it.
func mediaSite(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/page", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<p>page</p>"))
	})
	mux.HandleFunc("/clip.mp4", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Write(make([]byte, 2048))
	})
	mux.Handle("/hop", http.RedirectHandler("/clip.mp4", http.StatusFound))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// onPage puts the model on a committed page whose script may navigate.
func onPage(t *testing.T, r *videoRig, page string, gate profile.ScriptNavigation) {
	t.Helper()
	m := r.m
	m.profile.ScriptNavigation = gate
	m.current = mustURL(t, page)
	m.history, m.hIndex = []string{page}, 0
	m.documentNav, m.documentSeq = 1, m.navSeq
}

func scriptSubmit(m *Model, href string) tea.Cmd {
	return m.admit(loop.NavigateMsg{Href: href, Form: true, Script: true})
}

func scriptLocation(m *Model, href string) tea.Cmd {
	return m.scriptNavigate(locationRequest(m, href, "assign"))
}

func press(m *Model, k tea.KeyPressMsg) tea.Cmd {
	_, cmd := m.Update(k)
	return cmd
}

// Only a reader action starts video (profiles design, decision 20), however
// script reaches the response.
func TestScriptNavigationCannotStartVideo(t *testing.T) {
	srv := mediaSite(t)
	for name, start := range map[string]func(*Model, string) tea.Cmd{
		"form submission": scriptSubmit,
		"location":        scriptLocation,
	} {
		for _, path := range []string{"/clip.mp4", "/hop"} {
			t.Run(name+" "+path, func(t *testing.T) {
				r := videoModel(t, srv.URL)
				onPage(t, r, srv.URL+"/page", profile.ScriptNavOrigin)
				cmd := start(r.m, srv.URL+path)
				if cmd == nil {
					t.Fatalf("the navigation itself was refused: %q", r.m.status.text)
				}
				drain(t, r.m, cmd)
				if r.m.player != nil || r.d.saw("load") {
					t.Fatal("script started the player")
				}
				if n := dirEntries(t, r.dir); n != 0 {
					t.Fatalf("%d files downloaded", n)
				}
				if r.m.status.text != scriptMediaBlocked {
					t.Fatalf("status %q", r.m.status.text)
				}
				if got := r.m.current.String(); got != srv.URL+"/page" {
					t.Fatalf("the page changed to %s", got)
				}
			})
		}
	}
}

// The refusal comes from the headers: a body that never ends is not awaited.
func TestScriptVideoBodyIsNotRead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Write([]byte("x"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	r := videoModel(t, srv.URL)
	onPage(t, r, srv.URL+"/page", profile.ScriptNavOrigin)
	cmd := scriptLocation(r.m, srv.URL+"/clip.mp4")
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case msg := <-done:
		if got := msg.(pageLoadedMsg).line; got != scriptMediaBlocked {
			t.Fatalf("line %q", got)
		}
	case <-time.After(patience):
		r.m.navCancel()
		t.Fatal("waited for the body")
	}
}

func TestReaderStillStartsVideo(t *testing.T) {
	srv := mediaSite(t)
	clip, page := srv.URL+"/clip.mp4", srv.URL+"/page"
	for name, start := range map[string]func(*testing.T, *videoRig) tea.Cmd{
		"link or address": func(t *testing.T, r *videoRig) tea.Cmd {
			return r.m.admit(loop.NavigateMsg{Href: clip})
		},
		"form the reader sent": func(t *testing.T, r *videoRig) tea.Cmd {
			return r.m.admit(loop.NavigateMsg{Href: clip, Form: true})
		},
		"start URL": func(t *testing.T, r *videoRig) tea.Cmd {
			r.m.start = clip
			return r.m.Init()
		},
		"reload": func(t *testing.T, r *videoRig) tea.Cmd {
			r.m.current = mustURL(t, clip)
			return press(r.m, tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
		},
		"back": func(t *testing.T, r *videoRig) tea.Cmd {
			r.m.history, r.m.hIndex = []string{clip, page}, 1
			return r.m.step(-1)
		},
		"script prompt accepted": func(t *testing.T, r *videoRig) tea.Cmd {
			r.m.profile.ScriptNavigation = profile.ScriptNavConfirm
			if scriptLocation(r.m, clip) != nil || r.m.pendingScript == nil {
				t.Fatal("no prompt")
			}
			return press(r.m, tea.KeyPressMsg{Code: tea.KeyEnter})
		},
		"cross-origin prompt accepted": func(t *testing.T, r *videoRig) tea.Cmd {
			r.m.nav = NavConfirm
			r.m.current = mustURL(t, "https://elsewhere.test/")
			if r.m.admit(loop.NavigateMsg{Href: clip}) != nil || r.m.pendingNav == "" {
				t.Fatal("no prompt")
			}
			return press(r.m, tea.KeyPressMsg{Code: tea.KeyEnter})
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := videoModel(t, srv.URL)
			onPage(t, r, page, profile.ScriptNavOrigin)
			drain(t, r.m, start(t, r))
			if r.m.player == nil {
				t.Fatalf("no player; status %q", r.m.status.text)
			}
		})
	}
}

func TestScriptNavigationToPageUnchanged(t *testing.T) {
	srv := mediaSite(t)
	for name, start := range map[string]func(*Model, string) tea.Cmd{
		"form submission": scriptSubmit,
		"location":        scriptLocation,
	} {
		t.Run(name, func(t *testing.T) {
			r := videoModel(t, srv.URL)
			onPage(t, r, srv.URL+"/start", profile.ScriptNavOrigin)
			drain(t, r.m, start(r.m, srv.URL+"/page"))
			if got := r.m.current.String(); got != srv.URL+"/page" {
				t.Fatalf("still on %s; status %q", got, r.m.status.text)
			}
		})
	}
}

// A navigation that leaves the page where it was, such as one to a video,
// leaves the page's links working, too.
func TestLinksWorkAfterNavigationThatKeepsThePage(t *testing.T) {
	for name, end := range map[string]func(*Model){
		"nothing to show": func(m *Model) { m.Update(pageLoadedMsg{seq: m.navSeq, line: "application/zip · can't display"}) },
		"failed":          func(m *Model) { m.Update(pageLoadedMsg{seq: m.navSeq, err: errors.New("no")}) },
		"cancelled":       func(m *Model) { m.Update(pageLoadedMsg{seq: m.navSeq, err: context.Canceled}) },
		"stopped":         func(m *Model) { press(m, tea.KeyPressMsg{Code: tea.KeyEscape}) },
	} {
		t.Run(name, func(t *testing.T) {
			sink := make(chanSink, 256)
			l := loop.New(t.Context(), loop.Config{Profile: testLoopProfile, Width: 400, MinFrame: time.Millisecond}, sink)
			go l.Run()
			m := New(l, testLoopProfile, Options{})
			m.Update(tea.WindowSizeMsg{Width: 40, Height: 16})
			m.current = mustURL(t, "https://example.test/")
			m.documentNav = l.LoadPage(`<a id="nav" href="/next">Product</a>`, "https://example.test/", nil)
			f := chunkAppFrame(t, m, sink)
			for !m.frameInputReady() || f.Result.Bounds().Dx() != m.documentWidth() {
				f = chunkAppFrame(t, m, sink)
			}
			cell := cellOf(t, m, f, "nav")
			m.navigate("https://example.test/other", pushNew, reachAny, byReader)
			end(m)
			_, cmd := m.Update(tea.MouseClickMsg{X: cell.X, Y: cell.Y, Button: tea.MouseLeft})
			drive(m, cmd)
			_, cmd = m.Update(tea.MouseReleaseMsg{X: cell.X, Y: cell.Y, Button: tea.MouseLeft})
			drive(m, cmd)
			deadline := time.After(patience)
			for {
				select {
				case <-deadline:
					t.Fatal("the click did nothing")
				case msg := <-sink:
					if nav, ok := msg.(loop.NavigateMsg); ok {
						if nav.Href != "https://example.test/next" {
							t.Errorf("went to %s", nav.Href)
						}
						return
					}
					_, cmd = m.Update(msg)
					drive(m, cmd)
				}
			}
		})
	}
}

// The same after a video or a stream has been watched.
func TestPageIsCurrentAfterMedia(t *testing.T) {
	srv := mediaSite(t)
	r := videoModel(t, srv.URL)
	onPage(t, r, srv.URL+"/page", profile.ScriptNavOrigin)
	run(t, r.m, srv.URL+"/clip.mp4")
	if r.m.player == nil {
		t.Fatalf("no player: %q", r.m.status.text)
	}
	press(r.m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if scriptLocation(r.m, srv.URL+"/page2") == nil {
		t.Errorf("after a video: %q", r.m.status.text)
	}
	url := serve(t, liveSite())
	s := streamModel(t, url)
	onPage(t, s.videoRig, url+"/page", profile.ScriptNavOrigin)
	run(t, s.m, url+"/live.m3u8")
	if s.m.player == nil {
		t.Fatalf("no player: %q", s.m.status.text)
	}
	press(s.m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if scriptLocation(s.m, url+"/page2") == nil {
		t.Errorf("after a stream: %q", s.m.status.text)
	}
}

// Esc stops a navigation from its start, before the server has said a word.
func TestEscStopsLoading(t *testing.T) {
	release := make(chan struct{})
	asked := make(chan struct{}, 1)
	media := mediaSite(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow.mp4" {
			asked <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			r.URL.Path = "/clip.mp4"
		}
		media.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	esc := tea.KeyPressMsg{Code: tea.KeyEscape}

	r := videoModel(t, srv.URL)
	onPage(t, r, srv.URL+"/page", profile.ScriptNavOrigin)
	done := make(chan tea.Msg, 1)
	cmd := r.m.navigate(srv.URL+"/slow.mp4", pushNew, reachAny, byReader)
	go func() { done <- cmd() }()
	<-asked
	press(r.m, esc)
	if r.m.status.text != "stopped loading" || r.m.loadState != tea.ProgramStateIdle {
		t.Errorf("status %q, state %v", r.m.status.text, r.m.loadState)
	}
	select {
	case msg := <-done: // the request has ended, too
		r.m.Update(msg)
	case <-time.After(5 * time.Second):
		t.Fatal("the request goes on")
	}
	close(release)
	if r.m.player != nil || r.m.status.text != "stopped loading" {
		t.Errorf("player %v, status %q", r.m.player, r.m.status.text)
	}

	// The answer was already on its way when Esc was pressed.
	msg := r.m.navigate(srv.URL+"/clip.mp4", pushNew, reachAny, byReader)()
	if v := msg.(pageLoadedMsg); v.video == "" {
		t.Fatalf("%+v", v)
	}
	press(r.m, esc)
	r.m.Update(msg)
	if n := dirEntries(t, r.dir); r.m.player != nil || n != 0 {
		t.Errorf("player %v, %d files left", r.m.player, n)
	}

	// What else needs Esc comes first; what comes next is not stopped.
	cmd = r.m.navigate(srv.URL+"/clip.mp4", pushNew, reachAny, byReader)
	r.m.pendingNav = "https://other.test/"
	press(r.m, esc)
	if r.m.pendingNav != "" || !strings.HasPrefix(r.m.status.text, "stayed on") {
		t.Errorf("the question is still there: %q", r.m.status.text)
	}
	if r.m.Update(cmd()); r.m.player == nil {
		t.Errorf("no player: %q", r.m.status.text)
	}

	// A page that has come belongs to the reader, and so does Esc.
	press(r.m, esc)
	run(t, r.m, srv.URL+"/page")
	if press(r.m, esc); r.m.status.text == "stopped loading" || r.m.loadState != tea.ProgramStateWorking {
		t.Errorf("status %q, state %v", r.m.status.text, r.m.loadState)
	}
}
