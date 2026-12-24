// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

//go:build !darwin

package sandbox

import "testing"

func TestSpeakerNeedsMacOS(t *testing.T) {
	const want = "sound works only on macOS so far"
	if _, err := StartSpeaker("/bin/true"); err == nil || err.Error() != want {
		t.Fatalf("%v, want %q", err, want)
	}
}
