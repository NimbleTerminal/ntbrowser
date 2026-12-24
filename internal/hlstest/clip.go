// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package hlstest

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// Clip describes a picture and a sound that belong together: white and 1 kHz
// for 100 ms of every second, else black and silent. In every other second the
// white is a light gray and the sound has half the level.
type Clip struct {
	Format    string // "ts" or "fmp4"
	Seconds   int
	At        time.Duration // in each second; a multiple of 40 ms, which is one picture
	TimesFrom time.Duration // of an MPEG-TS clip: its times start here
	SoundFrom time.Duration // the sound track starts this much later
	NoSound   bool          // there is no sound track
}

// Segments is a clip as a stream has it, one second in each.
type Segments struct {
	Init  []byte // of fMP4
	Media [][]byte
}

// FlashBeep has FFmpeg make a clip, and skips the test where there is none.
func FlashBeep(t testing.TB, c Clip) Segments {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg makes the test streams")
	}
	seconds := func(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', -1, 64) }
	length := time.Duration(c.Seconds) * time.Second
	box := func(first time.Duration, color string) string {
		first += 2*time.Second + time.Millisecond - c.At // 1 ms, or rounding could cost a picture
		return ",drawbox=enable='lt(mod(t+" + seconds(first) + ",2),0.1)':color=" + color + ":t=fill"
	}
	args := []string{"-v", "error",
		"-f", "lavfi", "-t", seconds(length), "-i", "color=black:s=320x180:r=25" + box(0, "white") + box(time.Second, "0xB0B0B0")}
	if !c.NoSound {
		// The expression's own time begins with the track.
		tone := fmt.Sprintf("(0.5-0.25*gte(mod(t+%[1]s\\,2)\\,1))*sin(2*PI*1000*t)*lt(mod(t+%[1]s\\,1)\\,0.1)", seconds(2*time.Second+c.SoundFrom-c.At))
		args = append(args, "-itsoffset", seconds(c.SoundFrom), "-f", "lavfi", "-t", seconds(length-c.SoundFrom), "-i", "aevalsrc="+tone+"|"+tone+":s=48000:c=stereo",
			"-map", "0:v", "-map", "1:a", "-c:a", "aac", "-b:a", "128k")
	}
	args = append(args, "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-g", "25",
		"-output_ts_offset", seconds(c.TimesFrom), "-f", "hls", "-hls_time", "1", "-hls_list_size", "0")
	if c.Format == "fmp4" {
		args = append(args, "-hls_segment_type", "fmp4")
	}
	dir := t.TempDir()
	cmd := exec.Command(ffmpeg, append(args, "-hls_segment_filename", "%d.seg", "list.m3u8")...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %v: %v: %s", args, err, out)
	}
	var out Segments
	if c.Format == "fmp4" {
		if out.Init, err = os.ReadFile(filepath.Join(dir, "init.mp4")); err != nil {
			t.Fatal(err)
		}
	}
	for i := range c.Seconds {
		b, err := os.ReadFile(filepath.Join(dir, strconv.Itoa(i)+".seg"))
		if err != nil {
			t.Fatal(err)
		}
		out.Media = append(out.Media, b)
	}
	return out
}

// Server serves the clip as a recording.
func (c Segments) Server() *Server {
	s := &Server{Target: time.Second, Length: time.Second, Count: len(c.Media), Media: func(_ string, seq uint64) []byte { return c.Media[seq] }}
	if c.Init != nil {
		s.Head = "#EXT-X-MAP:URI=\"/init.mp4\"\n"
		s.Answer = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/init.mp4" {
				return false
			}
			_, _ = w.Write(c.Init)
			return true
		}
	}
	return s
}
