// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"net/http"
	"net/http/httptest"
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
