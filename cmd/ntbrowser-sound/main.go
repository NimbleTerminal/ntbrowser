// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

// Command ntbrowser-sound plays the sound of videos for ntbrowser in its own
// sandboxed process, which may use the sound system and nothing else.
// ntbrowser starts it; it is not meant to be run by hand. The connection is the
// socket on fd 3, and there are no arguments. It gets samples that ntbrowser
// has checked, and parses no media.
package main

import (
	"fmt"
	"os"

	"nimbleterminal.dev/ntaudio/output/miniaudio"
	"nimbleterminal.dev/ntbrowser/sound"
	"nimbleterminal.dev/ntmediabox"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "ntbrowser-sound is started by ntbrowser")
		os.Exit(2)
	}
	conn := ntmediabox.WorkerConn()
	p := newPlayer(func() device { return miniaudio.New() }, func(st sound.State) {
		_ = sound.WriteState(conn, st) // if the browser is gone, reading ends too
	})
	if err := p.run(sound.NewReader(conn)); err != nil {
		os.Exit(1)
	}
}
