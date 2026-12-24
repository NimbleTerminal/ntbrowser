// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package main

import (
	"errors"
	"time"

	"nimbleterminal.dev/ntaudio"
	"nimbleterminal.dev/ntaudio/output"
	"nimbleterminal.dev/ntaudio/output/miniaudio"
	"nimbleterminal.dev/ntaudio/source/pcm"
	"nimbleterminal.dev/ntbrowser/sound"
)

const (
	noDevice      = "no sound device"
	deviceStopped = "the sound device stopped"
	cannotPlay    = "this build cannot play sound" // it was built without cgo

	deviceRetry   = 2 * time.Second
	deviceStalls  = time.Second // it takes no samples for so long
	deviceLook    = 100 * time.Millisecond
	delayLook     = time.Second
	delayChanges  = 10 * time.Millisecond // less is no change
	leastBuffered = 80 * time.Millisecond
)

// device is what the player uses of *miniaudio.Output.
type device interface {
	output.Output
	Stats() miniaudio.Stats
}

// renderer lets a device play a pcm.Source.
type renderer struct{ *pcm.Source }

func (r renderer) RenderStream(ntaudio.StreamID, uint64, []float32) {}

func (r renderer) SampleRate() int { return sampleRate }

// openDevice opens the default device, or notes why it cannot.
func (p *player) openDevice() {
	d := p.open()
	err := d.Start(renderer{p.src}, output.Config{})
	// Where there is no device, or it may not be used, miniaudio takes one
	// that plays to nobody.
	if err != nil || d.Stats().Backend == "Null" {
		_ = d.Stop()
		if errors.Is(err, miniaudio.ErrUnsupportedPlatform) {
			p.fail(cannotPlay)
		} else {
			p.fail(noDevice)
		}
		p.retry = time.Now().Add(deviceRetry)
		return
	}
	now := time.Now()
	p.dev, p.still = d, false
	st := d.Stats()
	p.played, p.moved, p.reopens, p.opened = st.PlayedFrames, now, st.DeviceRestarts, now
	p.looked, p.delayLooked = now, now
	p.setDeviceDelay(d.Clock().Snapshot().LatencyDuration())
	p.state.Phase, p.state.Reason = sound.Playing, ""
}

func (p *player) closeDevice() {
	if p.dev != nil {
		_ = p.dev.Stop()
		p.dev = nil
	}
	p.still = false
}

// lookAtDevice notices when the device is lost, back, or another one.
func (p *player) lookAtDevice(now time.Time) {
	if p.dev == nil {
		if len(p.streams) > 0 && !now.Before(p.retry) {
			p.openDevice()
		}
		return
	}
	if now.Sub(p.looked) < deviceLook {
		return
	}
	st := p.dev.Stats() // waits while miniaudio opens the device again
	now = time.Now()
	p.looked = now
	reopened := st.DeviceRestarts != p.reopens
	switch {
	case st.Backend == "Null":
		p.closeDevice()
		p.fail(noDevice)
		p.retry = now.Add(deviceRetry)
		p.refill()
		return
	case reopened || st.PlayedFrames != p.played:
		p.played, p.moved = st.PlayedFrames, now
		if p.still {
			p.still = false
			p.state.Phase, p.state.Reason = sound.Playing, ""
		}
	case !p.still && now.Sub(p.moved) >= deviceStalls:
		p.still = true
		p.fail(deviceStopped)
		p.refill()
	}
	if reopened {
		// Nothing was heard meanwhile, and what is still waiting would only be
		// heard too late.
		p.reopens, p.opened = st.DeviceRestarts, now
		p.refill()
	}
	if reopened || now.Sub(p.delayLooked) >= delayLook { // it may be another one
		p.delayLooked = now
		d := p.dev.Clock().Snapshot().LatencyDuration()
		if (d - p.state.Delay).Abs() > delayChanges {
			p.setDeviceDelay(d)
		}
	}
}

// setDeviceDelay sets how much sound is kept waiting, so that with the device's
// own delay it is heard when it should be.
func (p *player) setDeviceDelay(d time.Duration) {
	p.state.Delay = d
	target := max(leastBuffered, sound.Lead+p.delay-d)
	for _, s := range p.streams {
		s.startAt += target - p.target
	}
	p.target = target
	p.level.reset(time.Time{})
	if p.easeUntil.IsZero() {
		p.steer()
	}
}

func (p *player) fail(reason string) {
	p.state.Phase, p.state.Reason = sound.Failed, reason
}
