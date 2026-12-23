// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package hls

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrowser/internal/hlstest"
)

// The Times Square recording's qualities, in its order.
var times = []Variant{
	{URL: "8320", Bandwidth: 13067736, Width: 1920, Height: 1080, Codecs: "avc1.640028,mp4a.40.2"},
	{URL: "4128", Bandwidth: 6910860, Width: 1280, Height: 720, Codecs: "avc1.4d4028,mp4a.40.2"},
	{URL: "2128", Bandwidth: 3639957, Width: 960, Height: 540, Codecs: "avc1.4d4028,mp4a.40.2"},
	{URL: "1096", Bandwidth: 1945477, Width: 640, Height: 360, Codecs: "avc1.4d4028,mp4a.40.2"},
	{URL: "576", Bandwidth: 1123039, Width: 384, Height: 216, Codecs: "avc1.4d4028,mp4a.40.2"},
	{URL: "6320", Bandwidth: 10308749, Width: 1920, Height: 1080, Codecs: "avc1.640028,mp4a.40.2"},
}

func urls(vs []Variant) string {
	var out []string
	for _, v := range vs {
		out = append(out, v.URL)
	}
	return strings.Join(out, " ")
}

func TestUsable(t *testing.T) {
	if got := urls(usable(times)); got != "576 1096 2128 4128 6320 8320" {
		t.Errorf("%s", got)
	}
	for name, c := range map[string]struct {
		in   []Variant
		want string
	}{
		"audio only":        {[]Variant{{URL: "a", Bandwidth: 64000, Codecs: "mp4a.40.2"}, {URL: "v", Bandwidth: 1, Codecs: "mp4a.40.2, hvc1.1.6"}}, "v"},
		"images":            {[]Variant{{URL: "i", Bandwidth: 5, Codecs: "jpeg", Width: 640, Height: 360}, {URL: "v", Bandwidth: 9, Height: 360}}, "v"},
		"over 1080":         {[]Variant{{URL: "4k", Bandwidth: 9, Width: 3840, Height: 2160}, {URL: "hd", Bandwidth: 5, Width: 1920, Height: 1080}}, "hd"},
		"portrait":          {[]Variant{{URL: "p", Bandwidth: 9, Width: 1080, Height: 1920}, {URL: "hd", Bandwidth: 5, Width: 1920, Height: 1080}}, "hd p"},
		"nothing under 4k":  {[]Variant{{URL: "8k", Bandwidth: 99, Width: 7680, Height: 4320}, {URL: "4k", Bandwidth: 9, Width: 3840, Height: 2160}}, "4k"},
		"says nothing":      {[]Variant{{URL: "x", Bandwidth: 5}}, "x"},
		"nothing but audio": {[]Variant{{URL: "a", Bandwidth: 64000, Codecs: "mp4a.40.2"}, {URL: "b", Bandwidth: 64000, Codecs: "ec-3"}}, ""},
	} {
		if got := urls(usable(c.in)); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestAudioOnlyIsExplained(t *testing.T) {
	_, err := New(Config{}, Response{URL: base, Body: []byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=64000,CODECS=\"mp4a.40.2\"\na.m3u8\n")})
	if err == nil || err.Error() != "audio-only stream · no audio in this profile" {
		t.Errorf("%v", err)
	}
}

func chosen(height int) *chooser { c := newChooser(usable(times)); c.start(height); return c }

func TestFirstChoice(t *testing.T) {
	for height, want := range map[int]string{100: "576", 200: "576", 216: "576", 217: "1096", 360: "1096", 700: "1096", 2000: "1096", 0: "576"} {
		if got := chosen(height).now().URL; got != want {
			t.Errorf("for %d px: %s, want %s", height, got, want)
		}
	}
	c := newChooser(usable(times[:3])) // all above 3 Mbit/s
	if c.start(2000); c.now().URL != "2128" {
		t.Errorf("%s", c.now().URL)
	}
}

// play measures n segments of 2 s that arrive at speed bits per second, and
// follows every choice.
func play(c *chooser, n int, speed float64, height int, buffered time.Duration, fmp4 bool) []string {
	var got []string
	for range n {
		size := float64(c.now().Bandwidth) / 8 * 2
		c.measured(int(size), time.Duration(size*8/speed*float64(time.Second)), 2*time.Second)
		if i := c.next(height, buffered, 2*time.Second, 16<<20, fmp4, time.Time{}); i != c.cur {
			c.move(i)
		}
		got = append(got, c.now().URL)
	}
	return got
}

func TestChoiceFollowsPictureAndSpeed(t *testing.T) {
	for height, want := range map[int]string{200: "576", 360: "1096", 700: "4128", 2000: "8320"} {
		got := play(chosen(height), 20, 100e6, height, 10*time.Second, false)
		if got[len(got)-1] != want {
			t.Errorf("for %d px on a fast network: %v, want %s", height, got, want)
		}
	}
	for speed, want := range map[float64]string{12e6: "4128", 9e6: "2128", 4e6: "1096", 1e6: "576", 1e5: "576"} {
		got := play(chosen(2000), 30, speed, 2000, 10*time.Second, false)
		if got[len(got)-1] != want {
			t.Errorf("at %g bit/s: %v, want %s", speed, got, want)
		}
	}
}

func TestStepsUpOneLevelAfterThree(t *testing.T) {
	got := play(chosen(2000), 12, 100e6, 2000, 10*time.Second, false)
	want := []string{"1096", "1096", "2128", "2128", "2128", "4128", "4128", "4128", "6320", "6320", "6320", "8320"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%v", got)
	}
	c := chosen(2000) // a slow one starts the count again
	play(c, 2, 100e6, 2000, 10*time.Second, false)
	c.measured(1000, time.Second, 2*time.Second)
	if got := play(c, 2, 100e6, 2000, 10*time.Second, false); slices.Contains(got, "2128") {
		t.Errorf("%v", got)
	}
}

func TestStepsDown(t *testing.T) {
	fast := func() *chooser { c := chosen(2000); play(c, 12, 100e6, 2000, 10*time.Second, false); return c }
	c := fast()
	got := play(c, 6, 5e6, 2000, 10*time.Second, false)
	for i, u := range got[3:] { // the average needs a few segments
		if u != "1096" && u != "576" && u != "2128" {
			t.Errorf("segment %d: %v", i, got)
		}
	}
	// Falling behind with little left: at once, whatever the average says.
	c = fast()
	c.measured(1<<20, 3*time.Second, 2*time.Second)
	if i := c.next(2000, time.Second, 2*time.Second, 16<<20, false, time.Time{}); c.variants[i].Bandwidth >= c.now().Bandwidth {
		t.Errorf("stays at %s", c.now().URL)
	}
	// Also when a playlist understates what its qualities need.
	c = newChooser([]Variant{{URL: "a", Bandwidth: 1}, {URL: "b", Bandwidth: 2}})
	c.move(1)
	c.measured(1<<20, 3*time.Second, 2*time.Second)
	if i := c.next(2000, time.Second, 2*time.Second, 16<<20, false, time.Time{}); i != 0 {
		t.Error("believes the playlist more than the clock")
	}
	if i := c.next(2000, 10*time.Second, 2*time.Second, 16<<20, false, time.Time{}); i != 1 {
		t.Error("gives up with plenty buffered")
	}
	// One slower segment is not a slow network.
	c = chosen(2000)
	play(c, 3, 100e6, 2000, 10*time.Second, false) // now at 2128
	if got := play(c, 1, 5e6, 2000, 10*time.Second, false); got[0] != "2128" {
		t.Errorf("%v", got)
	}
	// Little buffered, but not falling behind: the start, or the live edge.
	c = fast()
	c.measured(4<<20, 100*time.Millisecond, 2*time.Second)
	if i := c.next(2000, time.Second, 2*time.Second, 16<<20, false, time.Time{}); i != c.cur {
		t.Errorf("leaves %s for %s", c.now().URL, c.variants[i].URL)
	}
}

func TestResizeCounts(t *testing.T) {
	c := chosen(360)
	play(c, 5, 100e6, 360, 10*time.Second, false)
	if got := play(c, 1, 100e6, 2000, 10*time.Second, false); got[0] != "2128" {
		t.Errorf("larger: %v", got)
	}
	if got := play(c, 1, 100e6, 200, 10*time.Second, false); got[0] != "576" {
		t.Errorf("smaller: %v", got)
	}
}

// With fMP4 every change restarts the decoder, so it has to show.
func TestFragmentedStepsUpOnlyForThePicture(t *testing.T) {
	c := chosen(360)
	if got := play(c, 10, 100e6, 360, 10*time.Second, true); slices.ContainsFunc(got, func(u string) bool { return u != "1096" }) {
		t.Errorf("%v", got)
	}
	if got := play(c, 5, 100e6, 200, 10*time.Second, true); got[4] != "1096" { // nor is a smaller picture worth it
		t.Errorf("%v", got)
	}
	got := play(c, 30, 100e6, 1080, 10*time.Second, true)
	if got[len(got)-1] != "6320" { // 1080 lines are reached; more bits would not be seen
		t.Errorf("%v", got)
	}
}

func TestTooLargeSegmentsAreNotChosen(t *testing.T) {
	c := chosen(2000)
	for range 20 {
		c.measured(4<<20, 100*time.Millisecond, 10*time.Second)
		if i := c.next(2000, 30*time.Second, 10*time.Second, 5<<20, false, time.Time{}); i != c.cur {
			c.move(i)
		}
	}
	if got := c.now().URL; got != "2128" { // 3.6 Mbit/s for 10 s are 4.5 MB, 6.9 are 8.6
		t.Errorf("%s", got)
	}
}

func TestFallback(t *testing.T) {
	now := time.Unix(1000, 0)
	c := newChooser(usable(times))
	c.move(2)
	var got []string
	for {
		i, ok := c.fail(now)
		if !ok {
			break
		}
		c.move(i)
		got = append(got, c.now().URL)
	}
	if want := []string{"1096", "576", "4128", "6320", "8320"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	if len(c.out) != 0 {
		t.Error("with all of them out, none can be chosen")
	}
	c = newChooser(usable(times))
	c.move(2)
	i, _ := c.fail(now)
	c.move(i)
	for range 5 {
		c.measured(4<<20, 100*time.Millisecond, 2*time.Second)
	}
	if i := c.next(2000, 10*time.Second, 2*time.Second, 16<<20, false, now.Add(time.Second)); i == 2 {
		t.Error("back to the broken one at once")
	}
	if i := c.next(2000, 10*time.Second, 2*time.Second, 16<<20, false, now.Add(2*time.Minute)); i != 2 {
		t.Errorf("never tried again: %d", i)
	}
}

func ladder(srv *hlstest.Server) *hlstest.Server {
	for _, v := range times {
		srv.Variants = append(srv.Variants, hlstest.Variant{Name: v.URL, Bandwidth: v.Bandwidth, Width: v.Width, Height: v.Height, Codecs: v.Codecs})
	}
	srv.Media = func(name string, seq uint64) []byte {
		i := slices.IndexFunc(times, func(v Variant) bool { return v.URL == name })
		return labelled(srv.Length, times[i].Bandwidth/8*int(srv.Length/time.Second)/2)(name, seq)
	}
	return srv
}

// names is which quality each segment came from, without repeats.
func (r *rig) names() []string {
	r.t.Helper()
	r.count()
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, f := range r.streams {
		for _, l := range f.labels {
			name, _, _ := strings.Cut(l, " ")
			out = append(out, name)
		}
	}
	return slices.Compact(out)
}

func (r *rig) all() []uint64 {
	var out []uint64
	for i := range r.count() {
		out = append(out, r.seqs(i)...)
	}
	return out
}

// MPEG-TS changes quality inside one stream, and loses nothing. Live it needs a
// new one, because the numbers of two qualities may differ.
func TestQualityChangesInPlace(t *testing.T) {
	for name, srv := range map[string]*hlstest.Server{"live": liveServer(), "recording": recording(60, 2*time.Second)} {
		t.Run(name, func(t *testing.T) {
			run(t, ladder(srv), func(r *rig) { r.height = 2000 }, func(r *rig) {
				time.Sleep(60 * time.Second)
				if got := r.names(); !reflect.DeepEqual(got, []string{"1096", "2128", "4128", "6320", "8320"}) {
					t.Errorf("%v", got)
				}
				want := 1
				if srv.Live {
					want = 5
				}
				if got := r.all(); r.count() != want || !reflect.DeepEqual(got, from(got[0], len(got))) {
					t.Errorf("%d streams, %v", r.count(), got)
				}
				for i, f := range r.streams[:want-1] {
					if f.early {
						t.Errorf("stream %d was cut off", i)
					}
				}
				if got := r.state(); got.Height != 1080 || got.Phase != Playing {
					t.Errorf("%+v", got)
				}
			})
		})
	}
}

func TestQualityFollowsTheNetwork(t *testing.T) {
	run(t, ladder(liveServer()), func(r *rig) { r.height, r.speed = 2000, 6e6/8 }, func(r *rig) {
		time.Sleep(60 * time.Second)
		if got := r.names(); slices.Contains(got, "4128") || slices.Contains(got, "8320") || r.state().Phase != Playing {
			t.Errorf("%v, %+v", got, r.state())
		}
	})
}

// fMP4: each quality has its own init segment, so a change is a drain.
func TestFragmentedQualityChangeDrains(t *testing.T) {
	srv := ladder(recording(60, 2*time.Second))
	srv.Tags = func(name string, _ uint64) string { return fmt.Sprintf("#EXT-X-MAP:URI=\"/i-%s.mp4\"\n", name) }
	bodies := map[string]string{}
	for _, v := range times {
		bodies["/i-"+v.URL+".mp4"] = "INIT-" + v.URL
	}
	initSegments(srv, bodies)
	run(t, srv, func(r *rig) { r.height = 1080 }, func(r *rig) {
		time.Sleep(90 * time.Second) // 8320 has no more lines than 6320, and is not worth a restart
		if got := r.names(); !reflect.DeepEqual(got, []string{"1096", "2128", "4128", "6320"}) || r.count() != 4 {
			t.Fatalf("%v in %d streams", got, r.count())
		}
		if got := r.all(); !reflect.DeepEqual(got, from(0, len(got))) {
			t.Errorf("%v", got)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.streams[0].early || r.streams[1].pieces[0] != "INIT-2128" {
			t.Errorf("cut off %v, began with %q", r.streams[0].early, r.streams[1].pieces[0])
		}
	})
}

// One broken quality is not a broken stream.
func TestBrokenQualityIsLeft(t *testing.T) {
	for name, match := range map[string]func(string) bool{
		"segments": func(p string) bool { return strings.HasPrefix(p, "/s/1096/") },
		"playlist": func(p string) bool { return p == "/v/1096.m3u8" },
		"both":     func(p string) bool { return strings.Contains(p, "1096") },
	} {
		for _, live := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, live %v", name, live), func(t *testing.T) {
				srv := ladder(recording(60, 2*time.Second))
				if live {
					srv = ladder(liveServer())
				}
				srv.Answer = failing(match)
				run(t, srv, nil, func(r *rig) {
					r.until(Playing, 12*time.Second)
					time.Sleep(5 * time.Second)
					// The next lower one, and then what fits the picture best.
					if got := r.names(); got[0] != "576" || slices.Contains(got, "1096") {
						t.Errorf("%v", got)
					}
					if got := r.all(); !live && got[0] != 0 {
						t.Errorf("lost the beginning: %v", got)
					}
				})
			})
		}
	}
}

// With a short playlist a segment is dropped before all its tries are used up.
func TestBrokenQualityInAShortPlaylist(t *testing.T) {
	srv := ladder(liveServer())
	srv.Window = 3
	srv.Answer = failing(func(p string) bool { return strings.HasPrefix(p, "/s/1096/") })
	run(t, srv, nil, func(r *rig) { r.until(Playing, 15*time.Second) })
}

// A better quality that cannot be had costs nothing.
func TestBetterQualityFails(t *testing.T) {
	srv := ladder(recording(60, 2*time.Second))
	srv.Answer = failing(func(p string) bool { return p == "/v/2128.m3u8" })
	run(t, srv, func(r *rig) { r.height = 540 }, func(r *rig) {
		time.Sleep(50 * time.Second)
		if got := r.names(); !reflect.DeepEqual(got, []string{"1096", "4128"}) {
			t.Errorf("%v", got)
		}
		if got := r.all(); r.count() != 1 || !reflect.DeepEqual(got, from(0, len(got))) {
			t.Errorf("%d streams, %v", r.count(), got)
		}
		if n, old := len(srv.Requests("/v/2128.m3u8")), len(srv.Requests("/v/1096.m3u8")); n != 1 || old != 1 {
			t.Errorf("asked %d times, and %d times for the one that works", n, old)
		}
		if r.sawPhase(Buffering) {
			t.Error("playback was interrupted")
		}
	})
}

// A live playlist that stops answering is a broken quality, too.
func TestPlaylistBreaksInTheMiddle(t *testing.T) {
	srv := ladder(liveServer())
	var dead atomic.Bool
	srv.Answer = failing(func(p string) bool { return dead.Load() && strings.Contains(p, "1096") })
	run(t, srv, nil, func(r *rig) {
		r.until(Playing, 2*time.Second)
		time.Sleep(10 * time.Second)
		dead.Store(true)
		time.Sleep(20 * time.Second)
		if got := r.state(); got.Phase != Playing {
			t.Errorf("%+v, %v", got, r.names())
		}
	})
}

func TestSegmentLimitBoundsTheQuality(t *testing.T) {
	srv := ladder(recording(60, 2*time.Second))
	run(t, srv, func(r *rig) { r.height, r.limit = 2000, 600<<10 }, func(r *rig) {
		time.Sleep(40 * time.Second)
		if got := r.names(); !reflect.DeepEqual(got, []string{"1096"}) { // 2128 needs 910 KB for 2 s
			t.Errorf("%v", got)
		}
	})
}

// A playlist asked for before the quality changed must not pass for the new one.
func TestLatePlaylistIsIgnored(t *testing.T) {
	s, err := New(Config{Height: func() int { return 360 }}, Response{URL: base, Body: []byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\na\n#EXT-X-STREAM-INF:BANDWIDTH=2\nb\n")})
	if err != nil {
		t.Fatal(err)
	}
	list := parse(t, media("#EXTINF:1,\nx\n#EXTINF:1,\ny\n#EXT-X-ENDLIST\n")).Media
	s.moving, s.refreshed = true, 2
	if err := s.onList(listResult{from: s.quality.variants[1], media: list}); err != nil || s.list != nil {
		t.Errorf("%v, %+v", err, s.list)
	}
	if err := s.onList(listResult{from: s.quality.variants[0], media: list}); err != nil || s.list != list || s.moving {
		t.Errorf("%v, %+v", err, s.list)
	}
	s.end = time.Hour
	if s.cut(1); s.pos != time.Second || s.end != time.Second {
		t.Errorf("after a cut nothing is buffered: %v to %v", s.pos, s.end)
	}
}

// A quality that breaks in the middle: the same segment comes from another.
func TestQualityBreaksInTheMiddle(t *testing.T) {
	srv := ladder(recording(60, 2*time.Second))
	srv.Answer = failing(func(p string) bool {
		var seq int
		return strings.HasPrefix(p, "/s/1096/") && func() bool { fmt.Sscanf(p, "/s/1096/%d.ts", &seq); return seq >= 7 }()
	})
	run(t, srv, nil, func(r *rig) {
		time.Sleep(40 * time.Second)
		if got := r.all(); r.count() != 1 || !reflect.DeepEqual(got, from(0, len(got))) || len(got) < 20 {
			t.Errorf("%d streams, %v", r.count(), got)
		}
		if got := r.names(); len(got) < 2 || got[0] != "1096" || got[1] != "576" || slices.Contains(got[1:], "1096") {
			t.Errorf("%v", got)
		}
	})
}

// A network that fails for a while must not leave the reader with whichever
// quality was tried last.
func TestOutageDoesNotUseUpTheQualities(t *testing.T) {
	srv := ladder(liveServer())
	var dead atomic.Bool
	srv.Answer = failing(func(string) bool { return dead.Load() })
	run(t, srv, nil, func(r *rig) {
		r.until(Playing, 2*time.Second)
		time.Sleep(10 * time.Second)
		dead.Store(true)
		time.Sleep(2 * time.Minute)
		dead.Store(false)
		time.Sleep(2 * time.Minute)
		if got := r.state(); got.Phase != Playing || got.Height != 360 {
			t.Errorf("%+v", got)
		}
	})
}

// A quality that was only a way out is left for the one that fits, even where
// a change restarts the decoder.
func TestFallbackIsNotKept(t *testing.T) {
	c := chosen(360)
	play(c, 1, 100e6, 360, 10*time.Second, true)
	c.move(4)
	if got := play(c, 1, 100e6, 360, 10*time.Second, true); got[0] != "6320" {
		t.Errorf("a chosen one: %v", got)
	}
	c.fallback = true
	if got := play(c, 1, 100e6, 360, 10*time.Second, true); got[0] != "1096" {
		t.Errorf("a way out: %v", got)
	}
}

func TestEveryQualityFails(t *testing.T) {
	srv := ladder(recording(60, 2*time.Second))
	srv.Answer = failing(func(p string) bool { return strings.HasPrefix(p, "/v/") })
	run(t, srv, nil, func(r *rig) {
		if took := r.until(Failed, 15*time.Second); took > 5*time.Second {
			t.Errorf("took %v", took)
		}
	})
}

// Variants of a recording may be cut differently; only the time counts.
func TestQualitiesCutDifferently(t *testing.T) {
	srv := ladder(recording(60, 2*time.Second))
	srv.Answer = failing(func(p string) bool {
		var seq int
		return strings.HasPrefix(p, "/s/1096/") && func() bool { fmt.Sscanf(p, "/s/1096/%d.ts", &seq); return seq >= 7 }()
	})
	run(t, srv, func(r *rig) {
		r.rewrite = func(path, body string) string { // numbers from 100 on
			if path == "/v/576.m3u8" {
				return strings.Replace(body, "MEDIA-SEQUENCE:0", "MEDIA-SEQUENCE:100", 1)
			}
			return body
		}
	}, func(r *rig) {
		time.Sleep(40 * time.Second)
		if got := r.all(); r.count() != 1 || !reflect.DeepEqual(got, from(0, len(got))) || len(got) < 20 {
			t.Errorf("%d streams, %v", r.count(), got)
		}
	})
}

func TestProtectedQualityIsExplained(t *testing.T) {
	srv := ladder(recording(60, 2*time.Second))
	srv.Head = "#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://x\",KEYFORMAT=\"com.apple.streamingkeydelivery\"\n"
	run(t, srv, nil, func(r *rig) {
		if took := r.until(Failed, 5*time.Second); took > time.Second {
			t.Errorf("took %v", took)
		}
		if got := r.state(); !errors.Is(got.Err, ErrProtected) {
			t.Errorf("%+v", got)
		}
	})
}

func slowLadder(live bool, length time.Duration, window int) *hlstest.Server {
	srv := recording(60, length)
	if live {
		srv = liveServer()
		srv.Window = window
	}
	srv.Target, srv.Length = length, length
	return ladder(srv)
}

// A quality that never answers is as broken as one that refuses, although a
// live segment is gone from the playlist before all its tries are used up.
func TestSilentQualityIsLeft(t *testing.T) {
	for _, window := range []int{3, 6, 12, 0} {
		for name, match := range map[string]func(string) bool{
			"segments": func(p string) bool { return strings.HasPrefix(p, "/s/1096/") },
			"all":      func(p string) bool { return strings.Contains(p, "1096") },
			"lowest":   func(p string) bool { return strings.HasPrefix(p, "/s/576/") },
		} {
			t.Run(fmt.Sprintf("%s, window %d", name, window), func(t *testing.T) {
				run(t, slowLadder(window > 0, 6*time.Second, window), func(r *rig) {
					r.silent = match
					if name == "lowest" {
						r.height = 200
					}
				}, func(r *rig) {
					took := r.until(Playing, 5*time.Minute-time.Second)
					if limit := 70 * time.Second; took > limit {
						t.Errorf("took %v", took)
					}
				})
			})
		}
	}
}

// The same in the middle, with the old playlist's segment still being tried.
func TestQualityFallsSilent(t *testing.T) {
	for name, match := range map[string]func(string) bool{
		"segments": func(p string) bool { return strings.HasPrefix(p, "/s/1096/") },
		"all":      func(p string) bool { return strings.Contains(p, "1096") },
	} {
		t.Run(name, func(t *testing.T) {
			var dead atomic.Bool
			run(t, slowLadder(true, 6*time.Second, 6), func(r *rig) {
				r.silent = func(p string) bool { return dead.Load() && match(p) }
			}, func(r *rig) {
				r.until(Playing, 5*time.Second)
				time.Sleep(30 * time.Second)
				dead.Store(true)
				time.Sleep(50 * time.Second)
				if got := r.state(); got.Phase != Playing || got.Height == 360 {
					t.Errorf("%+v, %v", got, r.names())
				}
				time.Sleep(30 * time.Second)
				if got := r.names(); len(got) > 1 && got[1] != "576" {
					t.Errorf("%v", got)
				}
			})
		})
	}
}

// From 40 to 0.8 Mbit/s, which is enough for the lowest quality.
func TestNetworkSlowsDown(t *testing.T) {
	for _, live := range []bool{true, false} {
		for _, length := range []time.Duration{6 * time.Second, 10 * time.Second} {
			t.Run(fmt.Sprintf("live %v, %v", live, length), func(t *testing.T) {
				run(t, slowLadder(live, length, 6), func(r *rig) { r.height, r.speed = 2000, 40e6/8 }, func(r *rig) {
					time.Sleep(3 * time.Minute)
					if got := r.state(); got.Height != 1080 || got.Phase != Playing {
						t.Fatalf("%+v, %v", got, r.names())
					}
					r.setSpeed(8e5)
					began := time.Now()
					for r.state().Height > 216 {
						if time.Since(began) > time.Minute {
							t.Fatalf("still %+v after %v", r.state(), time.Since(began))
						}
						time.Sleep(100 * time.Millisecond)
					}
					r.until(Playing, 20*time.Second)
					waiting := 0
					for range 120 {
						time.Sleep(time.Second)
						if r.state().Phase != Playing {
							waiting++
						}
					}
					if waiting > 10 {
						t.Errorf("not playing for %d s of the next 120", waiting)
					}
				})
			})
		}
	}
}

// Too slow even for the lowest quality: a higher one would only be worse.
func TestSlowNetworkStaysAtTheLowest(t *testing.T) {
	run(t, slowLadder(true, 6*time.Second, 6), func(r *rig) { r.speed = 4e5 / 8 }, func(r *rig) {
		time.Sleep(4 * time.Minute)
		if got := r.names(); got[len(got)-1] != "576" || len(got) > 2 {
			t.Errorf("%v", got)
		}
		if n := len(r.all()); n < 20 {
			t.Errorf("only %d segments came", n)
		}
	})
}

// Nothing says that live qualities share their sequence numbers.
func TestLiveQualitiesNumberedDifferently(t *testing.T) {
	for _, by := range []int{-300, -6, -3, -2, -1, 1, 2, 3, 6, 300} {
		t.Run(fmt.Sprint(by), func(t *testing.T) {
			run(t, slowLadder(true, 6*time.Second, 6), func(r *rig) {
				r.height = 540
				r.rewrite = func(path, body string) string {
					add := 1000
					if path == "/v/2128.m3u8" {
						add += by
					}
					if at := strings.Index(body, "#EXT-X-MEDIA-SEQUENCE:"); at >= 0 {
						var seq int
						fmt.Sscanf(body[at:], "#EXT-X-MEDIA-SEQUENCE:%d", &seq)
						return strings.Replace(body, fmt.Sprintf("SEQUENCE:%d\n", seq), fmt.Sprintf("SEQUENCE:%d\n", seq+add), 1)
					}
					return body
				}
			}, func(r *rig) {
				r.until(Playing, 5*time.Second)
				waiting := 0
				for range 90 {
					time.Sleep(time.Second)
					if r.state().Phase != Playing {
						waiting++
					}
				}
				if got := r.names(); !reflect.DeepEqual(got, []string{"1096", "2128"}) || waiting > 1 {
					t.Errorf("%v, not playing for %d s", got, waiting)
				}
				at := 0.0 // in segments, where the last stream was left
				for i := range r.count() {
					got := r.seqs(i)
					if !reflect.DeepEqual(got, from(got[0], len(got))) {
						t.Errorf("stream %d goes back or skips: %v", i, got)
					}
					if i > 0 && (float64(got[0]) < at-2 || float64(got[0]) > at+2) {
						t.Errorf("stream %d begins at %d, the one before was left at %.1f", i, got[0], at)
					}
					r.mu.Lock()
					at = float64(got[0]) + r.streams[i].played.Seconds()/6
					r.mu.Unlock()
				}
			})
		})
	}
}

func TestNumberedAlike(t *testing.T) {
	list := func(first, n int) *Media { // of 6 s each
		return parse(t, fmt.Sprintf("#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXT-X-MEDIA-SEQUENCE:%d\n%s", first, strings.Repeat("#EXTINF:6,\na\n", n))).Media
	}
	at := time.Unix(1000, 0)
	s := &Session{list: list(100, 6), listedAt: at} // 100 to 105
	for _, c := range []struct {
		last  int
		after time.Duration
		want  bool
	}{
		{103, 0, false}, {104, 0, true}, {105, 0, true}, {106, 0, true}, {107, 0, false},
		{104, 13 * time.Second, true}, {108, 13 * time.Second, true}, {109, 13 * time.Second, false},
		{106, -time.Minute, true}, {107, -time.Minute, false}, {0, 0, false},
	} {
		if got := s.numberedAlike(list(c.last, 1), at.Add(c.after)); got != c.want {
			t.Errorf("ends at %d after %v: %v", c.last, c.after, got)
		}
	}
	s.list = list(100, 0)
	if s.numberedAlike(list(100, 1), at) {
		t.Error("nothing to compare with")
	}
}

// A refused request says nothing about the network.
func TestQuickFailureIsNotSlow(t *testing.T) {
	c := chosen(2000)
	s := &Session{cfg: Config{Height: func() int { return 2000 }, SegmentLimit: 16 << 20}, quality: c, list: &Media{Target: 2 * time.Second}}
	j := &job{seg: Segment{Duration: 2 * time.Second}}
	if s.tooSlow(j, 2*time.Second) || c.speed != 0 || c.now().URL != "1096" {
		t.Errorf("in time: %+v", c)
	}
	if !s.tooSlow(j, 2*time.Second+time.Millisecond) || c.now().URL != "576" || !s.moving || s.forced {
		t.Errorf("late: %+v", c)
	}
	if s.tooSlow(j, time.Minute) || c.now().URL != "576" || c.out[c.cur] != (time.Time{}) {
		t.Errorf("late, with nothing lower: %+v", c)
	}
	s.quality = newChooser([]Variant{{URL: "a"}, {URL: "b"}}) // a playlist need not tell the truth
	if s.quality.move(1); !s.tooSlow(j, time.Minute) || s.quality.cur != 0 {
		t.Errorf("without bandwidths: %+v", s.quality)
	}
}

// Leaving a quality also ends the request that still waits for it.
func TestLeavingAQualityEndsItsRequest(t *testing.T) {
	var dead atomic.Bool
	srv := slowLadder(true, 6*time.Second, 6)
	run(t, srv, func(r *rig) {
		r.silent = func(p string) bool {
			var seq int
			if _, err := fmt.Sscanf(p, "/s/1096/%d.ts", &seq); err == nil && seq >= 9 {
				dead.Store(true)
			}
			return dead.Load() && strings.HasPrefix(p, "/s/1096/")
		}
		r.refuse = func(p string) error {
			if dead.Load() && p == "/v/1096.m3u8" {
				return ErrRefused
			}
			return nil
		}
	}, func(r *rig) {
		time.Sleep(time.Minute)
		lists, segments := srv.Requests("/v/576.m3u8"), srv.Requests("/s/576/")
		if len(lists) == 0 || len(segments) == 0 {
			t.Fatalf("never left: %v", r.names())
		}
		if took := segments[0].At.Sub(lists[0].At); took > time.Second {
			t.Errorf("the next segment was asked for %v after its playlist", took)
		}
		if got := r.all(); !reflect.DeepEqual(got, from(got[0], len(got))) {
			t.Errorf("%v", got)
		}
	})
}

// Live, more bits for the same lines are not worth a restart either.
func TestLiveStepsUpOnlyForThePicture(t *testing.T) {
	run(t, ladder(liveServer()), func(r *rig) { r.height = 1080 }, func(r *rig) {
		time.Sleep(60 * time.Second)
		if got := r.names(); !reflect.DeepEqual(got, []string{"1096", "2128", "4128", "6320"}) {
			t.Errorf("%v", got)
		}
	})
}
