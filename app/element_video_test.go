// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"context"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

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
