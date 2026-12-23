// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"strings"
	"testing"
	"time"
)

const watchErrors = `<script>
	window.addEventListener("error", e => console.log(e.message, e.filename.replace(location.origin, ""), e.lineno,
		e.colno > 0, e.error === null ? null : typeof e.error, e.isTrusted, e.cancelable, e.bubbles));
	window.addEventListener("load", () => setTimeout(() => console.log("END"), 50));
</script>`

func errorLines(logs []string) (lines []string) {
	for _, line := range logs {
		if strings.HasPrefix(line, "[error] ") {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestUncaughtErrorsReachWindow(t *testing.T) {
	files := map[string]string{
		"/throw.js":  "\n\nthrow new TypeError('external')",
		"/throw.mjs": "\nthrow new RangeError('module')",
		"/bad.js":    "\nlet = = 3",
	}
	const tail = " true object true true false"
	for _, tc := range []struct{ name, body, want string }{
		{"inline", `<script>throw new TypeError("inline")</script>`, "TypeError: inline / 1" + tail},
		{"external", `<script src="/throw.js"></script>`, "TypeError: external /throw.js 3" + tail},
		{"module", `<script type="module" src="/throw.mjs"></script>`, "RangeError: module /throw.mjs 2" + tail},
		{"timer", `<script>setTimeout(() => { throw new TypeError("timer") })</script>`, "TypeError: timer / 1" + tail},
		{"animation frame", `<script>requestAnimationFrame(() => { throw new TypeError("frame") })</script>`, "TypeError: frame / 1" + tail},
		{"inserted", `<script>const s = document.createElement("script"); s.src = "/throw.js"; document.body.append(s)</script>`, "TypeError: external /throw.js 3" + tail},
		{"primitive", `<script>throw "plain"</script>`, "plain / 1 true string true true false"},
		{"event listener", `<script>document.addEventListener("DOMContentLoaded", () => { throw new TypeError("listener") })</script>`, "TypeError: listener / 1" + tail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := pageLogs(t, `<!doctype html><body>`+watchErrors+tc.body, files)
			wantLogs(t, logs, tc.want, "END")
			if errs := errorLines(logs); len(errs) != 1 {
				t.Errorf("an unhandled error is logged %d times, want once: %q", len(errs), errs)
			}
		})
	}
	t.Run("syntax", func(t *testing.T) {
		logs := pageLogs(t, `<!doctype html><body><script>
			window.addEventListener("error", e => console.log(e.message.startsWith("SyntaxError: "), e.filename.endsWith("/bad.js"), e.lineno, e.error instanceof SyntaxError));
			window.addEventListener("load", () => console.log("END"));
		</script><script src="/bad.js"></script><script>console.log("next")</script>`, files)
		wantLogs(t, logs, "true true 2 true", "next", "END")
	})
}

// Canceling the event marks the error handled: the console stays quiet.
func TestHandledErrorIsNotLogged(t *testing.T) {
	for name, handler := range map[string]string{
		"preventDefault": `window.addEventListener("error", e => { console.log("got", e.error === thrown); e.preventDefault() });`,
		"onerror":        `window.onerror = (message, file, line, column, error) => { console.log("got", error === thrown); return true };`,
	} {
		t.Run(name, func(t *testing.T) {
			logs := pageLogs(t, `<!doctype html><body><script>var thrown = new TypeError("x");`+handler+`
				window.addEventListener("load", () => console.log("END"));</script>
				<script>throw thrown</script><script>console.log("next")</script>`, nil)
			wantLogs(t, logs, "got true", "next", "END")
			if errs := errorLines(logs); len(errs) != 0 {
				t.Errorf("logged a handled error: %q", errs)
			}
		})
	}
}

func TestThrowingErrorListenerDoesNotRecurse(t *testing.T) {
	logs := pageLogs(t, `<!doctype html><body><script>
		window.addEventListener("error", e => { console.log("listener", e.message); throw new Error("second") });
		window.addEventListener("load", () => console.log("END"));</script>
		<script>throw new Error("first")</script>`, nil)
	wantLogs(t, logs, "listener Error: first", "END")
	if errs := errorLines(logs); len(errs) != 2 {
		t.Errorf("%d error logs, want the script's and the listener's: %q", len(errs), errs)
	}
}

func TestUnhandledRejectionFiresNoErrorEvent(t *testing.T) {
	logs := pageLogs(t, `<!doctype html><body>`+watchErrors+`<script>Promise.reject(new Error("rejected"))</script>`, nil)
	wantLogs(t, logs, "END")
}

// The listener runs under the watchdog of the script that threw.
func TestRunawayErrorListenerIsInterrupted(t *testing.T) {
	l, sink, f := scriptTestLoopSlice(t, testProfile, "http://page.test", 100*time.Millisecond)
	l.LoadPage(`<!doctype html><body><script>window.addEventListener("error", () => { for (;;); })</script>
		<script>throw new Error("first")</script><script>console.log("next")</script>`, "http://page.test/", f)
	struck := false
	deadline := time.After(patience)
	for {
		select {
		case <-deadline:
			t.Fatal("the page never went on")
		case m := <-sink:
			lm, ok := m.(LogMsg)
			struck = struck || ok && strings.Contains(lm.Line, "strike 1/")
			if ok && lm.Line == "next" {
				if !struck {
					t.Error("no strike for the listener")
				}
				return
			}
		}
	}
}
