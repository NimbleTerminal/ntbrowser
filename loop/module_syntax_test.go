// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"nimbleterminal.dev/ntbrowser/profile"
)

// TestDynamicImportBlockedWhenExternalScriptsOff verifies that a classic
// bootstrap script using dynamic import() under the default inline-only browse
// profile logs a clean policy block, rejects its promise (handled or reported),
// and lets later scripts and page rendering proceed without a SyntaxError.
func TestDynamicImportBlockedWhenExternalScriptsOff(t *testing.T) {
	p, _ := profile.Builtin("browse")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sink := make(chanSink, 256)
	l := New(ctx, Config{Profile: p, Width: 400}, sink)
	go l.Run()
	l.LoadPage(`<p id="p">prerendered</p><script>
	{
		Promise.all([
			import("./_app/immutable/entry/start.js"),
			import("./_app/immutable/entry/app.js")
		]).then(([kit, app]) => kit.start(app)).catch(e => console.log("rejected:" + e.name));
	}
	</script><script>console.log("later script ran")</script>`, "https://example.test/", nil)
	var logs []LogMsg
	sawRejected, sawLater, sawFrame := false, false, false // the first frame may come before the lines
	waitFor(t, sink, func(m tea.Msg) bool {
		lm, ok := m.(LogMsg)
		if ok {
			logs = append(logs, lm)
			if lm.Line == "rejected:TypeError" {
				sawRejected = true
			}
			if lm.Line == "later script ran" {
				sawLater = true
			}
		}
		if f, ok := m.(FrameMsg); ok && f.Result != nil {
			sawFrame = true
		}
		return sawRejected && sawLater && sawFrame
	})
	for _, lm := range logs {
		if strings.Contains(lm.Line, "SyntaxError") {
			t.Fatalf("dynamic import reported as SyntaxError: %+v", lm)
		}
	}
}

// TestExcludedGlobalIsWarnedNotErrored: the loop reports a script stopped by a
// design-excluded global at warn level, keeping error for real page faults.
func TestExcludedGlobalIsWarnedNotErrored(t *testing.T) {
	p, _ := profile.Builtin("browse")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sink := make(chanSink, 256)
	l := New(ctx, Config{Profile: p, Width: 400}, sink)
	go l.Run()
	l.LoadPage(`<p>page</p><script>new XMLHttpRequest</script><script>undefinedFunction()</script>`, "https://example.test/", nil)
	var logs []LogMsg
	waitFor(t, sink, func(m tea.Msg) bool {
		if lm, ok := m.(LogMsg); ok {
			logs = append(logs, lm)
		}
		return len(logs) == 2
	})
	if logs[0].Level != "warn" || !strings.Contains(logs[0].Line, "script uses XMLHttpRequest, which this browser does not provide at https://example.test/#inline-0:1:") {
		t.Fatalf("unexpected first report: %+v", logs[0])
	}
	if logs[1].Level != "error" || !strings.Contains(logs[1].Line, "uncaught ReferenceError: undefinedFunction is not defined") {
		t.Fatalf("unexpected second report: %+v", logs[1])
	}
}

// A script Goja cannot parse for an unimplemented feature is skipped with a
// warning, like a module script, instead of failing the page.
func TestUnsupportedSyntaxIsWarnedNotErrored(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sink := make(chanSink, 256)
	l := New(ctx, Config{Profile: testProfile, Width: 400}, sink)
	go l.Run()
	l.LoadPage(`<script>async function* g(){ yield 1 }</script><script>console.log("after")</script>`, "https://example.test/", nil)
	var warned bool
	waitFor(t, sink, func(m tea.Msg) bool {
		lm, ok := m.(LogMsg)
		if !ok {
			return false
		}
		if lm.Level == "error" {
			t.Fatalf("error for unsupported syntax: %s", lm.Line)
		}
		warned = warned || (lm.Level == "warn" && strings.Contains(lm.Line, "script skipped") && strings.Contains(lm.Line, "Async generators"))
		return lm.Line == "after"
	})
	if !warned {
		t.Fatal("no skip warning")
	}
}
