// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
package loop

import (
	"context"
	"net/url"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrowser/netpolicy"
)

// A script that retitles the page (document.title = ...) reaches the host as
// a new TitleMsg with the frame it changed, so the status line follows it.
func TestScriptRetitleReachesHost(t *testing.T) {
	const doc = `<!doctype html><html><head><title>Before</title></head><body><p id="p">x</p>
<script>setTimeout(() => { document.title = "After"; document.getElementById("p").textContent = "y"; }, 5);</script></body></html>`
	origin, _ := url.Parse("http://127.0.0.1:1/page.html")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sink := make(chanSink, 64)
	l := New(ctx, Config{Profile: testProfile, Width: 400, MinFrame: 5 * time.Millisecond}, sink)
	go l.Run()
	l.LoadPage(doc, origin.String(), netpolicy.New(netpolicy.Policy{Origin: origin, AllowPrivate: true}))

	var titles []string
	deadline := time.After(patience)
	for {
		select {
		case <-deadline:
			t.Fatalf("titles sent: %q, want Before then After", titles)
		case m := <-sink:
			if v, ok := m.(TitleMsg); ok {
				titles = append(titles, v.Title)
				if v.Title == "After" {
					if titles[0] != "Before" {
						t.Errorf("titles = %q", titles)
					}
					return
				}
			}
		}
	}
}
