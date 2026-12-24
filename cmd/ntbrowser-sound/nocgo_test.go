// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

//go:build !cgo

package main

import (
	"testing"
	"time"

	"nimbleterminal.dev/ntaudio/output/miniaudio"
	"nimbleterminal.dev/ntbrowser/sound"
)

// Built without a C compiler, the helper says so when a stream has sound.
func TestSaysThatItCannotPlay(t *testing.T) {
	var told sound.State
	p := newPlayer(func() device { return miniaudio.New() }, func(st sound.State) { told = st })
	p.do(command{sound.Command{Kind: sound.OpenStream, Gen: 1, Channels: 2}, time.Now()})
	p.tick(time.Now())
	if told.Phase != sound.Failed || told.Reason != "this build cannot play sound" {
		t.Fatalf("%+v", told)
	}
}
