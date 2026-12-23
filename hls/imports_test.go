// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package hls

import (
	"go/build"
	"testing"
)

// The session decides what to fetch; netpolicy, behind the host's Fetch, does
// the fetching. Nothing here may open a socket or a file.
func TestNoSystemImports(t *testing.T) {
	forbidden := map[string]bool{"os": true, "os/exec": true, "net": true, "net/http": true, "syscall": true, "io/fs": true, "plugin": true, "unsafe": true}
	p, err := build.Import("nimbleterminal.dev/ntbrowser/hls", ".", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range p.Imports {
		if forbidden[imp] {
			t.Errorf("hls imports %s", imp)
		}
	}
}
