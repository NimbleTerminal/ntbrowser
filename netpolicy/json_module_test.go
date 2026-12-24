// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package netpolicy

import "testing"

func TestJSONModuleTypes(t *testing.T) {
	for ct, want := range map[string]bool{
		"application/json": true, "text/json; charset=utf-8": true, "application/ld+json": true, "Application/JSON": true,
		"text/javascript": false, "text/plain": false, "text/html": false, "": false, "application/json+x": false,
	} {
		if err := acceptableFor(KindJSONModule, "/data.json", ct); (err == nil) != want {
			t.Errorf("content type %q: %v, want accepted %v", ct, err, want)
		}
	}
}
