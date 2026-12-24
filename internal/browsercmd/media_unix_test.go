// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

//go:build darwin || linux

package browsercmd

import (
	"io"
	"net"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrowser/profile"
	"nimbleterminal.dev/ntbrowser/sandbox"
)

func TestResumedMediaConnectionSupportsDeadlines(t *testing.T) {
	testResumed(t, func(fd int) (io.ReadWriteCloser, func(), error) {
		p, _ := profile.Builtin("browse")
		return startMedia(&state{Config: config{Profile: p.WithVideo()}, HelperFD: fd}, true)
	})
}

func TestResumedSoundConnection(t *testing.T) {
	testResumed(t, func(fd int) (io.ReadWriteCloser, func(), error) {
		p, _ := profile.Builtin("glynx")
		st := state{Config: config{Profile: p.WithStream()}, SoundFD: fd}
		conn, cleanup := startSound(&st, true)
		if st.SoundError != "" {
			t.Error(st.SoundError)
		}
		return conn, cleanup, nil
	})
	// A descriptor that is no socket silences streams, and nothing else.
	p, _ := profile.Builtin("glynx")
	st := state{Config: config{Profile: p.WithStream()}, SoundFD: -1}
	conn, cleanup := startSound(&st, true)
	if conn != nil || st.SoundError == "" {
		t.Errorf("%v, %q", conn, st.SoundError)
	}
	cleanup()
}

// Both helpers run before either connection is made to survive the re-exec, or
// the second would inherit the first one's.
func TestHelpersDoNotInheritConnections(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only macOS has a re-exec")
	}
	sandboxedStart(t, func(string) (*sandbox.Helper, error) { return fakeHelper(t), nil })
	p, _ := profile.Builtin("glynx")
	st := state{Config: config{Profile: p.WithStream()}, HelperFD: -1, SoundFD: -1}
	_, cleanup, err := startMedia(&st, false)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	_, cleanupSound := startSound(&st, false)
	defer cleanupSound()
	if st.HelperFD != -1 || st.SoundFD != -1 {
		t.Fatalf("made to survive too early: %d and %d", st.HelperFD, st.SoundFD)
	}
	if err := st.carryConnections(); err != nil {
		t.Fatal(err)
	}
	if st.HelperFD < 0 || st.SoundFD < 0 || st.HelperFD == st.SoundFD {
		t.Fatalf("%d and %d", st.HelperFD, st.SoundFD)
	}
	for _, fd := range []int{st.HelperFD, st.SoundFD} {
		flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFD, 0)
		if errno != 0 || flags&syscall.FD_CLOEXEC != 0 {
			t.Errorf("descriptor %d: flags %d, %v", fd, flags, errno)
		}
	}
}

// testResumed checks what comes back after the re-exec.
func testResumed(t *testing.T, resume func(fd int) (io.ReadWriteCloser, func(), error)) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	peer := os.NewFile(uintptr(fds[1]), "peer")
	defer peer.Close()
	conn, cleanup, err := resume(fds[0])
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	c, ok := conn.(net.Conn)
	if !ok {
		t.Fatal("resumed connection has no deadlines")
	}
	if err := c.SetReadDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	_, err = c.Read(make([]byte, 1))
	if e, ok := err.(net.Error); !ok || !e.Timeout() {
		t.Fatalf("read = %v, want timeout", err)
	}
	cleanup()
	cleanup()
	if _, err := conn.Write([]byte{1}); err == nil {
		t.Fatal("connection remained open")
	}
}
