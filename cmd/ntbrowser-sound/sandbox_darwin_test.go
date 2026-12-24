// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

//go:build cgo

package main

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nimbleterminal.dev/ntaudio/input"
	mic "nimbleterminal.dev/ntaudio/input/miniaudio"
	"nimbleterminal.dev/ntaudio/output"
	"nimbleterminal.dev/ntaudio/output/miniaudio"
	"nimbleterminal.dev/ntbrowser/sandbox"
	"nimbleterminal.dev/ntbrowser/sound"
	"nimbleterminal.dev/ntmediabox"
)

const probeName = "speaker-probe"

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == probeName {
		probe()
		return
	}
	os.Exit(m.Run())
}

func needsSpeaker(t *testing.T) string {
	t.Helper()
	if os.Getenv("NTBROWSER_TEST_SPEAKER") != "1" {
		t.Skip("NTBROWSER_TEST_SPEAKER=1 opens the sound device, and plays silence")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// probe runs as the speaker helper and reports what it can do.
func probe() {
	conn := ntmediabox.WorkerConn()
	defer conn.Close()
	report := func(name string, err error) { fmt.Fprintf(conn, "%s=%v %v\n", name, err == nil, err) }

	p := newPlayer(nil, nil)
	d := miniaudio.New()
	err := d.Start(renderer{p.src}, output.Config{})
	if st := d.Stats(); err == nil && st.Backend == "Null" {
		err = fmt.Errorf("the device is %s", st.Backend)
	}
	report("open", err)
	plays := func() error {
		before := d.Stats().PlayedFrames
		time.Sleep(700 * time.Millisecond)
		if st := d.Stats(); st.PlayedFrames < before+sampleRate/4 || st.Backend == "Null" {
			return fmt.Errorf("%d samples in 0.7 s on %s", st.PlayedFrames-before, st.Backend)
		}
		return nil
	}
	report("play", plays())
	restarts := d.Stats().DeviceRestarts
	d.SimulateRouteChange()
	time.Sleep(500 * time.Millisecond)
	err = plays()
	if err == nil && d.Stats().DeviceRestarts == restarts {
		err = fmt.Errorf("the device was not opened again")
	}
	report("route", err)
	_ = d.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	in, err := mic.Open(ctx, input.Config{})
	if in != nil {
		_ = in.Close()
	}
	report("record", err)
	home, err := os.ReadDir("/Users")
	if err == nil && len(home) == 0 {
		err = fmt.Errorf("empty")
	}
	report("users", err)
	_, err = os.ReadFile("/etc/passwd")
	report("passwd", err)
	report("write", os.WriteFile(filepath.Join(filepath.Dir(os.Args[0]), "new"), []byte("x"), 0o600))
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strings.TrimPrefix(filepath.Base(filepath.Dir(os.Args[0])), "port-"), time.Second)
	if c != nil {
		_ = c.Close()
	}
	report("network", err)
	report("program", exec.Command("/usr/bin/true").Run())
	fmt.Fprintln(conn, "done")
}

func TestRealSpeakerIsConfined(t *testing.T) {
	dir := needsSpeaker(t)
	l, err := net.Listen("tcp", "127.0.0.1:0") // so that only the sandbox can refuse
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	// The helper gets no arguments, so the folder's name says the port.
	dir = filepath.Join(dir, fmt.Sprintf("port-%d", l.Addr().(*net.TCPAddr).Port))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, probeName)
	if err := os.WriteFile(path, b, 0o700); err != nil {
		t.Fatal(err)
	}
	h, err := sandbox.StartSpeaker(path)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	time.AfterFunc(20*time.Second, func() { _ = h.Close() })
	got := map[string]string{}
	for r := bufio.NewScanner(h.Conn); r.Scan() && r.Text() != "done"; {
		name, result, _ := strings.Cut(r.Text(), "=")
		got[name] = result
	}
	for name, want := range map[string]bool{
		"open": true, "play": true, "route": true,
		"record": false, "users": false, "passwd": false, "write": false, "network": false, "program": false,
	} {
		if !strings.HasPrefix(got[name], fmt.Sprint(want)) {
			t.Errorf("%s: %q, want %v", name, got[name], want)
		}
		t.Logf("%s: %s", name, got[name])
	}
}

func TestRealSpeakerPlays(t *testing.T) {
	path := filepath.Join(needsSpeaker(t), "ntbrowser-sound")
	if out, err := exec.Command("go", "build", "-o", path, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	h, err := sandbox.StartSpeaker(path)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	var mu sync.Mutex
	var states []sound.State
	s := sound.New(h.Conn, sound.Options{Delay: sound.DefaultDelay, Notify: func(st sound.State) {
		mu.Lock()
		defer mu.Unlock()
		states = append(states, st)
	}})
	const gen, frames = 1, 1600 // 30 times a second
	s.Open(gen)
	s.Announce(ntmediabox.AudioState{Gen: gen, Rate: sampleRate, Channels: 2, MaxFrames: frames})
	s.Status(ntmediabox.Status{Gen: gen, State: ntmediabox.Playing})
	start, silence := time.Now(), make([]int16, 2*frames)
	for i := range 75 {
		at := timeOf(i * frames)
		time.Sleep(time.Until(start.Add(at - sound.Lead)))
		s.Chunk(ntmediabox.AudioChunk{Gen: gen, Seq: uint64(i + 1), PTS: at, Channels: 2, Samples: silence})
	}
	mu.Lock()
	defer mu.Unlock()
	t.Logf("%+v", states)
	if len(states) == 0 {
		t.Fatal("it says nothing")
	}
	if last := states[len(states)-1]; last.Phase != sound.Playing || last.Delay <= 0 || last.Gaps != 0 {
		t.Fatalf("%+v", last)
	}
}
