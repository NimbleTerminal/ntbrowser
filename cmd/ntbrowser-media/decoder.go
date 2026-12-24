// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package main

import (
	"nimbleterminal.dev/ntmediabox"
	"nimbleterminal.dev/ntvideo"
)

// The shared decoder validates staged names, applies request limits, and
// releases media on Stop. Native decoding stays in this helper module.
// With sound, that of streams is decoded beside libmpv, which itself never
// plays any.
func newVideoDecoder(dir string, withSound bool) ntmediabox.Decoder {
	return ntvideo.NewWorkerDecoder(dir, ntvideo.PlayerOptions{
		DisableHardwareDecoding: true,
		DisableAudio:            true,
		StreamAudio:             withSound,
	})
}
