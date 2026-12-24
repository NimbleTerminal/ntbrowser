// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"io"
	"time"

	tea "charm.land/bubbletea/v2"
	"nimbleterminal.dev/ntmediabox"

	"nimbleterminal.dev/ntbrowser/sound"
)

type (
	// speakerMsg is news of the helper that plays sound.
	speakerMsg struct{ state sound.State }
	// streamSoundMsg says what sound a stream has, or why it has no more.
	streamSoundMsg struct{ state ntmediabox.AudioState }
)

// NewSpeaker starts talking to the helper that plays sound, for NewMediaBridge.
// Sound is heard delay after its picture has left the media helper. Without a
// connection there is no Speaker, and streams are silent.
func NewSpeaker(conn io.ReadWriteCloser, delay time.Duration, send func(tea.Msg)) *sound.Speaker {
	if conn == nil {
		return nil
	}
	return sound.New(conn, sound.Options{Delay: delay, Notify: func(st sound.State) { send(speakerMsg{st}) }})
}

func (m *Model) onSpeaker(st sound.State) {
	if st == m.speaker {
		return
	}
	m.speaker = st
	m.policy.Trace.Record("sound", map[string]any{"phase": st.Phase.String(), "reason": st.Reason, "delay_ms": st.Delay.Milliseconds(), "gaps": st.Gaps})
}
