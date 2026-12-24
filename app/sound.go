// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package app

import (
	"fmt"
	"io"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"nimbleterminal.dev/ntmediabox"

	"nimbleterminal.dev/ntbrowser/loop"
	"nimbleterminal.dev/ntbrowser/profile"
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

// volume is the reader's own, for all videos until the program ends. No page
// hears of it.
type volume struct {
	muted   bool
	percent int
}

const volumeStep, leastVolume, fullVolume = 10, 10, 100

// gain is what the samples are multiplied by: the reader's volume, by the ear's
// measure rather than the wave's, and the page's.
func (m *Model) gain() float64 {
	p := m.player
	if p == nil || m.volume.muted || p.pageMuted {
		return 0
	}
	own := float64(m.volume.percent) / fullVolume
	return max(0, min(1, own*own*own*p.pageVolume))
}

func (m *Model) sendGain() { m.bridge.speaker.SetGain(m.gain()) }

// mutedByPage reports that the page has seen to it that nothing is heard.
func (p *player) mutedByPage() bool { return p.pageMuted || p.pageVolume == 0 }

// soundKey changes the volume while the video has the keyboard.
func (m *Model) soundKey(key string) (handled bool) {
	switch key {
	case "m":
		if m.volume.muted || m.player.mutedByPage() {
			m.soundOn()
		} else {
			m.volume.muted = true
		}
	case "-":
		m.volume.percent = max(leastVolume, m.volume.percent-volumeStep)
	case "=", "+":
		m.volume.percent = min(fullVolume, m.volume.percent+volumeStep)
		m.soundOn()
	default:
		return false
	}
	m.sendGain()
	return true
}

// soundOn undoes the reader's mute and the page's. The page's element hears of
// the latter with the next state, but the reader does not wait for that; one
// without running scripts has only what is kept here.
func (m *Model) soundOn() {
	p := m.player
	m.volume.muted = false
	if !p.mutedByPage() {
		return
	}
	p.pageMuted = false
	if p.pageVolume == 0 {
		p.pageVolume = 1
	}
	m.unmutes++
	p.unmute = m.unmutes
}

// onElementSound takes what an element says about its sound, whether its video
// plays, loads or is still asked about.
func (m *Model) onElementSound(v loop.VideoMsg) {
	for _, start := range []*loop.VideoMsg{m.pendingVideo, m.loadingVideo} {
		if sameStart(start, v) {
			start.Muted, start.Volume = v.Muted, v.Volume
		}
	}
	if p := m.player; p != nil && sameStart(p.element, v) {
		m.pageSound(v)
	}
}

// pageSound has the player follow its element.
func (m *Model) pageSound(v loop.VideoMsg) {
	m.player.pageMuted, m.player.pageVolume = v.Muted, v.Volume
	m.sendGain()
}

// canSound reports whether the video could be heard at all in this run.
func (m *Model) canSound() bool {
	return m.profile.Sound == profile.SoundOn && m.player.stream != nil && m.soundError == ""
}

const mutedByPage = "muted by the page"

// soundStatus says why nothing is heard, or how loud it is if that is not
// simply all of it.
func (m *Model) soundStatus() string {
	p := m.player
	switch {
	case m.profile.Sound != profile.SoundOn:
		return "sound is off in this profile"
	case p.stream == nil:
		return "no sound for files yet"
	case m.soundError != "":
		return clean("no sound: " + m.soundError)
	case m.speaker.Phase == sound.Failed:
		return clean("no sound: " + m.speaker.Reason)
	case p.sound.Gen != 0 && p.sound.Channels == 0 && p.sound.Reason != "":
		return clean("no sound: " + p.sound.Reason)
	case p.sound.Gen != 0 && p.sound.Channels == 0:
		return "no sound in this stream"
	case m.volume.muted:
		return "muted"
	case p.mutedByPage():
		return mutedByPage
	case m.volume.percent != fullVolume:
		return fmt.Sprintf("volume %d%%", m.volume.percent)
	}
	return ""
}

// withSound adds the sound to a video's status line, and the key that helps if
// it would and there is room.
func (m *Model) withSound(line string) string {
	status := m.soundStatus()
	if status == "" {
		return line
	}
	line += " · " + status
	if hint := line + " · m for sound"; status == mutedByPage && (m.player.keys || !m.player.inline()) && ansi.StringWidth(hint) <= m.cols {
		return hint
	}
	return line
}
