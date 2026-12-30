// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"fmt"
	"testing"
	"time"
)

// The script time limit stops the page's code, not the URL parser, so no
// address may keep the parser busy for longer than its length accounts for.
func TestHugeURLIsReadQuickly(t *testing.T) {
	const size = 1 << 20
	for _, unit := range []string{"@", "@:", "%@", "[", "/..", "1.", "語", `\\`} {
		for name, code := range map[string]string{
			"base": `try{new URL("x",huge)}catch{}`,
			"href": `try{const u=new URL("https://a.test/");u.href=huge}catch{}`,
		} {
			s, _, _ := formSandbox(t, "")
			s.cfg.Slice = time.Minute
			done := make(chan struct{})
			go func() {
				defer close(done)
				imageEval(t, s, fmt.Sprintf(`const huge="https://"+"%s".repeat(%d);%s`, unit, size/len(unit), code))
			}()
			select {
			case <-done:
				s.Close()
			case <-time.After(5 * time.Second):
				t.Fatalf("%s: 1 MiB of %q takes more than 5 s", name, unit)
			}
		}
	}
}
