// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package main

import "time"

const (
	// fullEnough: the buffer has been filled when it is this close to its
	// target. Only then does its level say whether sound is in step.
	fullEnough = 25 * time.Millisecond
	// maxOff is how far off the buffer may be on average.
	maxOff    = 40 * time.Millisecond
	judgement = time.Second
)

// level watches how full the buffer is right after sound has arrived. At any
// other time it says little: at a stream's end, for one, it has to run empty.
type level struct {
	full  bool
	quiet time.Time // do not look before this
	since time.Time
	sum   time.Duration
	n     int
}

// add takes how far the buffer is off, more than it should have or less, and
// once a second returns what is to be corrected, or 0.
func (l *level) add(off time.Duration, now time.Time) time.Duration {
	if now.Before(l.quiet) {
		return 0
	}
	if !l.full {
		if off < -fullEnough {
			return 0
		}
		l.full, l.since = true, now
	}
	l.sum += off
	l.n++
	if now.Sub(l.since) < judgement {
		return 0
	}
	mean := l.sum / time.Duration(l.n)
	l.sum, l.n, l.since = 0, 0, now
	if mean.Abs() <= maxOff {
		return 0
	}
	return mean
}

// reset forgets what was seen, and sees nothing before quiet.
func (l *level) reset(quiet time.Time) { *l = level{quiet: quiet} }
