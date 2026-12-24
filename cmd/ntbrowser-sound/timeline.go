// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package main

import "time"

const (
	sampleRate = 48000
	// sameTime is how far a chunk may be from where the last one ended and
	// still follow it. source/pcm draws the same line.
	sameTime = 5 * time.Millisecond
	// maxRepair is the longest hole or overlap that is repaired.
	maxRepair = 2 * time.Second
)

func framesIn(d time.Duration) int { return int(d * sampleRate / time.Second) }

func timeOf(frames int) time.Duration {
	// Multiplied at once, two days of samples would be too many.
	return time.Duration(frames/sampleRate)*time.Second + time.Duration(frames%sampleRate)*time.Second/sampleRate
}

// timeline makes the times that source/pcm sees continuous. That leaves holes
// out, and at an overlap it throws away all that it has.
type timeline struct {
	next    time.Duration // where the next chunk should start
	started bool
}

// place says what to do with a chunk of so many frames that starts at a time:
// first add some silence, or leave out its first frames. fresh: it has nothing
// to do with what came before.
func (l *timeline) place(at time.Duration, frames int) (silence, skip int, fresh bool) {
	off := at - l.next
	switch {
	case !l.started || off.Abs() > maxRepair:
		l.next, l.started = at+timeOf(frames), true
		return 0, 0, true
	case off > sameTime:
		silence = framesIn(off)
	case off < -sameTime:
		skip = min(frames, framesIn(-off))
	}
	l.next += timeOf(silence + frames - skip)
	return silence, skip, false
}

// skip leaves out the next d of the sound.
func (l *timeline) skip(d time.Duration) { l.next += d }
