// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package main

import (
	"testing"
	"time"
)

func TestTimeline(t *testing.T) {
	const ms = time.Millisecond
	start := func() *timeline {
		var l timeline
		if silence, skip, fresh := l.place(time.Second, 960); silence != 0 || skip != 0 || !fresh {
			t.Fatalf("the first chunk: %d, %d, %v", silence, skip, fresh)
		}
		return &l // expects 1020 ms now
	}
	for name, c := range map[string]struct {
		at            time.Duration
		silence, skip int
		fresh         bool
	}{
		"exactly":            {at: 1020 * ms},
		"5 ms late":          {at: 1025 * ms},
		"5 ms early":         {at: 1015 * ms},
		"a hole of 500 ms":   {at: 1520 * ms, silence: 24000},
		"a hole of 2 s":      {at: 3020 * ms, silence: 96000},
		"an overlap of 10":   {at: 1010 * ms, skip: 480},
		"wholly in the past": {at: 900 * ms, skip: 960},
		"2.1 s on":           {at: 3120 * ms, fresh: true},
	} {
		t.Run(name, func(t *testing.T) {
			silence, skip, fresh := start().place(c.at, 960)
			if silence != c.silence || skip != c.skip || fresh != c.fresh {
				t.Fatalf("%d of silence, %d left out, fresh %v", silence, skip, fresh)
			}
		})
	}
	l := timeline{}
	l.place(5*time.Second, 960)
	if _, _, fresh := l.place(2900*ms, 960); !fresh {
		t.Error("2.1 s back does not start afresh")
	}

	// A small difference is not forgotten: it must not add up unseen.
	l = timeline{}
	l.place(0, 960)
	at, repaired := time.Duration(0), 0
	for i := 1; i <= 100; i++ {
		at = time.Duration(i) * 21 * ms // each is 1 ms later than it should be
		silence, _, _ := l.place(at, 960)
		repaired += silence
	}
	if off := l.next - (at + 20*ms); off.Abs() > 5*ms || repaired == 0 {
		t.Errorf("%s off after 100 chunks, %d frames of silence", off, repaired)
	}

	// What the player leaves out on purpose is no hole.
	l = *start()
	l.skip(150 * ms)
	left := 0
	for i := range 10 {
		silence, skip, fresh := l.place(1020*ms+time.Duration(i)*20*ms, 960)
		if silence != 0 || fresh {
			t.Fatalf("chunk %d: %d of silence, fresh %v", i, silence, fresh)
		}
		left += skip
	}
	if left != 7200 {
		t.Errorf("%d frames left out, want 7200", left)
	}
}

func TestTimeOfDays(t *testing.T) {
	t.Parallel()
	for _, d := range []time.Duration{time.Second / 8, 60 * time.Hour, 1000 * time.Hour} {
		if got := timeOf(int(d.Seconds() * sampleRate)); got != d {
			t.Errorf("%s of samples last %s", d, got)
		}
	}
}
