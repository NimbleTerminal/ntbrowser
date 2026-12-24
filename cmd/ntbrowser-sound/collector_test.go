// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package main

import (
	"sync"
	"time"

	"nimbleterminal.dev/ntaudio"
	"nimbleterminal.dev/ntaudio/output"
	"nimbleterminal.dev/ntaudio/output/miniaudio"
)

// heard is a sample and when it reaches the ear.
type heard struct {
	when        time.Time
	left, right float32
}

// collector is a device that plays in real time to nobody and remembers what
// it played.
type collector struct {
	mu      sync.Mutex
	delay   time.Duration
	backend string
	still   bool // takes no samples
	refuse  error
	busy    chan struct{} // Stats waits until it is closed
	reopens uint64
	starts  int
	stop    chan struct{}
	done    chan struct{}
	played  uint64
	samples []heard
	clock   *ntaudio.VirtualClock
}

func newCollector(delay time.Duration) *collector {
	return &collector{delay: delay, backend: "Test", clock: ntaudio.NewVirtualClock(48000)}
}

func (c *collector) Start(r output.Renderer, _ output.Config) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refuse != nil {
		return c.refuse
	}
	c.starts++
	c.stop, c.done = make(chan struct{}), make(chan struct{})
	c.setDelayLocked(c.delay)
	go c.play(r, c.stop, c.done)
	return nil
}

func (c *collector) play(r output.Renderer, stop, done chan struct{}) {
	defer close(done)
	const block = 240 // 5 ms
	var left, right [block]float32
	next := time.Now()
	for {
		select {
		case <-stop:
			return
		case <-time.After(time.Until(next)):
		}
		c.mu.Lock()
		still, delay := c.still, c.delay
		start := c.played
		c.mu.Unlock()
		if still {
			next = time.Now().Add(5 * time.Millisecond)
			continue
		}
		r.Render(start, left[:], right[:])
		c.mu.Lock()
		c.played += block
		for i := range block {
			c.samples = append(c.samples, heard{next.Add(delay + time.Duration(i)*time.Second/48000), left[i], right[i]})
		}
		c.mu.Unlock()
		next = next.Add(5 * time.Millisecond)
	}
}

func (c *collector) Stop() error {
	c.mu.Lock()
	stop, done := c.stop, c.done
	c.stop = nil
	c.mu.Unlock()
	if stop != nil {
		close(stop)
		<-done
	}
	return nil
}

func (c *collector) Clock() ntaudio.Clock { return c.clock }
func (c *collector) SampleRate() int      { return 48000 }

// reopen is what miniaudio does when the default device changes: it plays
// nothing for as long as that takes, and Stats does not return before. The new
// device takes its first samples a little later.
func (c *collector) reopen(takes, first time.Duration) {
	c.set(func() { c.still = true })
	c.hold(takes, func() { c.reopens++ })
	time.Sleep(first)
	c.set(func() { c.still = false })
}

// hold lets Stats wait for some time.
func (c *collector) hold(d time.Duration, then func()) {
	busy := make(chan struct{})
	c.set(func() { c.busy = busy })
	time.Sleep(d)
	c.set(func() { c.busy = nil; then() })
	close(busy)
}

func (c *collector) Stats() miniaudio.Stats {
	c.mu.Lock()
	busy := c.busy
	c.mu.Unlock()
	if busy != nil {
		<-busy
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return miniaudio.Stats{Backend: c.backend, PlayedFrames: c.played, DeviceRestarts: c.reopens}
}

func (c *collector) setDelayLocked(d time.Duration) {
	c.delay = d
	c.clock.SetLatencyFrames(ntaudio.DurationToFrames(d, 48000))
}

func (c *collector) set(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f()
}

func (c *collector) open() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stop != nil
}
