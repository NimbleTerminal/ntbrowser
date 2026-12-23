// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package hls

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

const base = "https://live.test/a/b/list.m3u8?token=1"

func parse(t *testing.T, text string) Playlist {
	t.Helper()
	p, err := Parse([]byte(text), base)
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	return p
}

// media wraps tags in the least a media playlist needs.
func media(tags string) string { return "#EXTM3U\n#EXT-X-TARGETDURATION:6\n" + tags }

func segments(t *testing.T, tags string) []Segment {
	t.Helper()
	p := parse(t, media(tags))
	if p.Media == nil || p.Variants != nil {
		t.Fatalf("not a media playlist: %+v", p)
	}
	return p.Media.Segments
}

// The shape of the Times Square recording's master playlist.
func TestParseMaster(t *testing.T) {
	p := parse(t, `#EXTM3U
#EXT-X-VERSION:3
#EXT-X-INDEPENDENT-SEGMENTS
#EXT-X-STREAM-INF:BANDWIDTH=13067736,AVERAGE-BANDWIDTH=6793193,CODECS="avc1.640028,mp4a.40.2",RESOLUTION=1920x1080,FRAME-RATE=29.970
file-8320k.m3u8
#EXT-X-IMAGE-STREAM-INF:BANDWIDTH=941634,CODECS="jpeg",RESOLUTION=1920x1080,URI="file-8320k_FullFrame_I-Frame.m3u8"
#EXT-X-I-FRAME-STREAM-INF:BANDWIDTH=941634,RESOLUTION=1920x1080,URI="iframes.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=1945477,CODECS="avc1.4d4028,mp4a.40.2",RESOLUTION=640x360
#EXT-X-IMAGE-STREAM-INF:BANDWIDTH=57759,CODECS="jpeg",RESOLUTION=312x176,URI="thumbs.m3u8"

# a comment
/root/file-1096k.m3u8?x=1,2
#EXT-X-STREAM-INF:PROGRAM-ID=1, BANDWIDTH=64000 , CODECS="mp4a.40.2"
https://cdn.test/audio.m3u8
`)
	want := []Variant{
		{URL: "https://live.test/a/b/file-8320k.m3u8", Bandwidth: 13067736, Width: 1920, Height: 1080, Codecs: "avc1.640028,mp4a.40.2"},
		{URL: "https://live.test/root/file-1096k.m3u8?x=1,2", Bandwidth: 1945477, Width: 640, Height: 360, Codecs: "avc1.4d4028,mp4a.40.2"},
		{URL: "https://cdn.test/audio.m3u8", Bandwidth: 64000, Codecs: "mp4a.40.2"},
	}
	if p.Media != nil || !reflect.DeepEqual(p.Variants, want) {
		t.Fatalf("%+v", p)
	}
}

func TestParseMedia(t *testing.T) {
	text := "\ufeff" + strings.ReplaceAll(`#EXTM3U
#EXT-X-VERSION:3
#EXT-X-TARGETDURATION:3
#EXT-X-MEDIA-SEQUENCE:41
#EXT-X-DISCONTINUITY-SEQUENCE:7
#EXT-X-SOMETHING-NEW:A=1
#EXTINF:2.002,title, with commas
one.ts
#EXTINF:9
../two.ts
#EXT-X-DISCONTINUITY
#EXT-X-PROGRAM-DATE-TIME:2026-12-31T23:00:00Z
#EXTINF:2,
?n=3
#EXT-X-GAP
#EXTINF:.5,
//cdn.test/four with space.ts
stray.ts
#EXTINF:1,
five.ts
`, "\n", "\r\n")
	p := parse(t, text)
	want := &Media{Target: 3 * time.Second, Segments: []Segment{
		{URL: "https://live.test/a/b/one.ts", Duration: 2002 * time.Millisecond, Seq: 41, Disc: 7},
		{URL: "https://live.test/a/two.ts", Duration: 9 * time.Second, Start: 2002 * time.Millisecond, Seq: 42, Disc: 7}, // longer than the target: common
		{URL: "https://live.test/a/b/list.m3u8?n=3", Duration: 2 * time.Second, Start: 11002 * time.Millisecond, Seq: 43, Disc: 8},
		{URL: "https://cdn.test/four%20with%20space.ts", Duration: 500 * time.Millisecond, Start: 13002 * time.Millisecond, Seq: 44, Disc: 8, Gap: true},
		{URL: "https://live.test/a/b/five.ts", Duration: time.Second, Start: 13502 * time.Millisecond, Seq: 45, Disc: 8},
	}}
	if p.Variants != nil || !reflect.DeepEqual(p.Media, want) {
		t.Fatalf("got  %+v\nwant %+v", p.Media, want)
	}
}

func TestParseEnded(t *testing.T) {
	for tags, want := range map[string]bool{
		"": false, "#EXT-X-ENDLIST\n": true, "#EXT-X-PLAYLIST-TYPE:VOD\n": true, "#EXT-X-PLAYLIST-TYPE:EVENT\n": false, "#EXT-X-PLAYLIST-TYPE:EVENT\n#EXT-X-ENDLIST\n": true,
	} {
		if p := parse(t, media(tags+"#EXTINF:1,\na.ts\n")); p.Media.Ended != want {
			t.Errorf("%q: ended %v", tags, p.Media.Ended)
		}
	}
	if p := parse(t, media("")); p.Media == nil || len(p.Media.Segments) != 0 || p.Media.Ended {
		t.Errorf("a live stream that has not begun: %+v", p)
	}
}

func TestParseByteRanges(t *testing.T) {
	got := segments(t, `#EXT-X-MAP:URI="all.mp4",BYTERANGE="100@0"
#EXTINF:1,
#EXT-X-BYTERANGE:50@100
all.mp4
#EXT-X-BYTERANGE:60
#EXTINF:1,
all.mp4
#EXTINF:1,
#EXT-X-BYTERANGE:5@9
other.mp4
#EXTINF:1,
#EXT-X-BYTERANGE:6
other.mp4
#EXTINF:1,
whole.mp4
`)
	var ranges []Range
	for _, s := range got {
		ranges = append(ranges, s.Range)
		if s.Init == nil || s.Init.URL != "https://live.test/a/b/all.mp4" || s.Init.Range != (Range{0, 100}) {
			t.Errorf("init %+v", s.Init)
		}
	}
	if want := []Range{{100, 50}, {150, 60}, {9, 5}, {14, 6}, {}}; !reflect.DeepEqual(ranges, want) {
		t.Fatalf("got %v, want %v", ranges, want)
	}
	for name, tags := range map[string]string{
		"implicit first":            "#EXTINF:1,\n#EXT-X-BYTERANGE:5\na.ts\n",
		"implicit, other resource":  "#EXTINF:1,\n#EXT-X-BYTERANGE:5@0\na.ts\n#EXTINF:1,\n#EXT-X-BYTERANGE:5\nb.ts\n",
		"implicit after a whole":    "#EXTINF:1,\na.ts\n#EXTINF:1,\n#EXT-X-BYTERANGE:5\na.ts\n",
		"empty range":               "#EXTINF:1,\n#EXT-X-BYTERANGE:0@5\na.ts\n",
		"negative":                  "#EXTINF:1,\n#EXT-X-BYTERANGE:-5@5\na.ts\n",
		"overflow":                  "#EXTINF:1,\n#EXT-X-BYTERANGE:9223372036854775807@1\na.ts\n",
		"overflow by going on":      "#EXTINF:1,\n#EXT-X-BYTERANGE:5@9223372036854775802\na.ts\n#EXTINF:1,\n#EXT-X-BYTERANGE:5\na.ts\n",
		"init range without length": "#EXT-X-MAP:URI=\"a\",BYTERANGE=\"@5\"\n#EXTINF:1,\na.ts\n",
	} {
		if _, err := Parse([]byte(media(tags)), base); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseKeys(t *testing.T) {
	got := segments(t, `#EXTINF:1,
clear.ts
#EXT-X-KEY:METHOD=AES-128,URI="k1?a=1,2",IV=0x000102030405060708090a0B0c0d0e0f
#EXTINF:1,
1.ts
#EXTINF:1,
2.ts
#EXT-X-KEY:METHOD=AES-128,URI="https://keys.test/k2",KEYFORMAT="identity",KEYFORMATVERSIONS="1"
#EXTINF:1,
3.ts
#EXT-X-KEY:METHOD=AES-128,URI="k3",IV=0Xff
#EXTINF:1,
4.ts
#EXT-X-KEY:METHOD=NONE
#EXTINF:1,
5.ts
`)
	one := &Key{URL: "https://live.test/a/b/k1?a=1,2", IV: [16]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}, HasIV: true}
	want := []*Key{nil, one, one, {URL: "https://keys.test/k2"}, {URL: "https://live.test/a/b/k3", IV: [16]byte{15: 255}, HasIV: true}, nil}
	for i, s := range got {
		if !reflect.DeepEqual(s.Key, want[i]) {
			t.Errorf("segment %d: %+v, want %+v", i, s.Key, want[i])
		}
	}
	for name, c := range map[string]struct {
		tag  string
		want error
	}{
		"sample aes":        {`METHOD=SAMPLE-AES,URI="k"`, ErrProtected},
		"sample aes ctr":    {`METHOD=SAMPLE-AES-CTR,URI="data:x",KEYFORMAT="urn:uuid:edef8ba9"`, ErrProtected},
		"fairplay":          {`METHOD=AES-128,URI="skd://x",KEYFORMAT="com.apple.streamingkeydelivery"`, ErrProtected},
		"unknown method":    {`METHOD=AES-256,URI="k"`, ErrProtected},
		"no method":         {`URI="k"`, nil},
		"no address":        {`METHOD=AES-128`, nil},
		"iv too long":       {`METHOD=AES-128,URI="k",IV=0x000102030405060708090a0b0c0d0e0f00`, nil},
		"iv not hex":        {`METHOD=AES-128,URI="k",IV=0xzz`, nil},
		"iv without prefix": {`METHOD=AES-128,URI="k",IV=000102030405060708090a0b0c0d0e0f`, nil},
	} {
		_, err := Parse([]byte(media("#EXT-X-KEY:"+c.tag+"\n#EXTINF:1,\na.ts\n")), base)
		if err == nil || (c.want != nil && !errors.Is(err, c.want)) || (c.want == nil && errors.Is(err, ErrProtected)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// An init segment is encrypted by the key in force where it is declared, and
// has no sequence number to take an IV from.
func TestParseInit(t *testing.T) {
	got := segments(t, `#EXT-X-MAP:URI="clear.mp4"
#EXT-X-KEY:METHOD=AES-128,URI="k",IV=0x01
#EXTINF:1,
1.m4s
#EXT-X-MAP:URI="secret.mp4"
#EXTINF:1,
2.m4s
`)
	if got[0].Init.Key != nil || got[0].Key == nil || got[1].Init.Key == nil || got[1].Init.Key != got[1].Key {
		t.Fatalf("%+v %+v", got[0], got[1])
	}
	for name, tags := range map[string]string{
		"encrypted without iv": "#EXT-X-KEY:METHOD=AES-128,URI=\"k\"\n#EXT-X-MAP:URI=\"a.mp4\"\n",
		"no address":           "#EXT-X-MAP:BYTERANGE=\"5@0\"\n",
	} {
		if _, err := Parse([]byte(media(tags+"#EXTINF:1,\na.m4s\n")), base); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		text string
		want error
	}{
		"empty":                  {"", ErrNotHLS},
		"web page":               {"<!doctype html><p>Sign in", ErrNotHLS},
		"no header":              {"#EXT-X-TARGETDURATION:6\n#EXTINF:1,\na.ts\n", ErrNotHLS},
		"header prefix":          {"#EXTM3U8\n#EXT-X-TARGETDURATION:6\n", ErrNotHLS},
		"plain m3u":              {"#EXTM3U\n#EXTINF:123,A song\nsong.mp3\n", ErrNotHLS},
		"both kinds":             {"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\na\n#EXT-X-TARGETDURATION:6\n", ErrNotHLS},
		"variables":              {"#EXTM3U\n#EXT-X-DEFINE:NAME=\"h\",VALUE=\"x\"\n#EXT-X-TARGETDURATION:6\n", ErrUnsupported},
		"variables in a master":  {"#EXTM3U\n#EXT-X-DEFINE:QUERYPARAM=\"h\"\n#EXT-X-STREAM-INF:BANDWIDTH=1\na\n", ErrUnsupported},
		"target 0":               {"#EXTM3U\n#EXT-X-TARGETDURATION:0\n", ErrLimit},
		"target 61":              {"#EXTM3U\n#EXT-X-TARGETDURATION:61\n", ErrLimit},
		"target text":            {"#EXTM3U\n#EXT-X-TARGETDURATION:six\n", nil},
		"target negative":        {"#EXTM3U\n#EXT-X-TARGETDURATION:-6\n", nil},
		"duration negative":      {media("#EXTINF:-1,\na.ts\n"), nil},
		"duration NaN":           {media("#EXTINF:NaN,\na.ts\n"), nil},
		"duration infinite":      {media("#EXTINF:Inf,\na.ts\n"), nil},
		"duration exponent":      {media("#EXTINF:1e300,\na.ts\n"), nil},
		"duration huge":          {media("#EXTINF:99999999999999999999,\na.ts\n"), nil},
		"duration missing":       {media("#EXTINF:,\na.ts\n"), nil},
		"sequence negative":      {media("#EXT-X-MEDIA-SEQUENCE:-1\n"), nil},
		"sequence overflow":      {media("#EXT-X-MEDIA-SEQUENCE:18446744073709551616\n"), nil},
		"sequence near overflow": {media("#EXT-X-MEDIA-SEQUENCE:18446744073709551615\n#EXTINF:1,\na\n#EXTINF:1,\nb\n"), nil},
		"disc overflow":          {media("#EXT-X-DISCONTINUITY-SEQUENCE:18446744073709551615\n#EXT-X-DISCONTINUITY\n#EXTINF:1,\na\n"), nil},
		"bandwidth negative":     {"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=-1\na\n", nil},
		"bandwidth overflow":     {"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=99999999999999999999\na\n", nil},
		"bandwidth missing":      {"#EXTM3U\n#EXT-X-STREAM-INF:RESOLUTION=1x1\na\n", nil},
		"resolution text":        {"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1,RESOLUTION=big\na\n", nil},
		"resolution negative":    {"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1,RESOLUTION=1x-1\na\n", nil},
		"attribute unquoted":     {"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1,CODECS=\"avc1\na\n", nil},
		"attribute without name": {"#EXTM3U\n#EXT-X-STREAM-INF:=1\na\n", nil},
		"control in address":     {media("#EXTINF:1,\na\x01.ts\n"), nil},
		"key in the playlist":    {media("#EXT-X-KEY:METHOD=AES-128,URI=\"data:text/plain;base64,AAAAAAAAAAAAAAAAAAAAAA==\"\n#EXTINF:1,\na\n"), ErrUnsupported},
	} {
		p, err := Parse([]byte(c.text), base)
		if err == nil || (c.want != nil && !errors.Is(err, c.want)) {
			t.Errorf("%s: %+v, %v", name, p, err)
		}
	}
	if _, err := Parse([]byte(media("")), "https://live.test/%zz"); err == nil {
		t.Error("a broken base was accepted")
	}
}

func TestParseLimits(t *testing.T) {
	n := func(k int, each string) string { return strings.Repeat(each, k) }
	pad := func(k int, text string) string { return text + strings.Repeat("\n", k-len(text)) }
	for name, c := range map[string]struct{ at, over string }{
		"segments":     {media(n(20000, "#EXTINF:1,\na\n")), media(n(20001, "#EXTINF:1,\na\n"))},
		"variants":     {"#EXTM3U\n" + n(64, "#EXT-X-STREAM-INF:BANDWIDTH=1\na\n"), "#EXTM3U\n" + n(65, "#EXT-X-STREAM-INF:BANDWIDTH=1\na\n")},
		"line":         {media("#" + n(8191, "x") + "\n"), media("#" + n(8192, "x") + "\n")},
		"line, no end": {media("#" + n(8191, "x")), media("#" + n(8192, "x"))},
		"body":         {pad(2<<20, media("")), pad(2<<20+1, media(""))},
		"target":       {"#EXTM3U\n#EXT-X-TARGETDURATION:1\n", "#EXTM3U\n#EXT-X-TARGETDURATION:0.5\n"},
		"target high":  {"#EXTM3U\n#EXT-X-TARGETDURATION:60\n", "#EXTM3U\n#EXT-X-TARGETDURATION:60.5\n"},
	} {
		if _, err := Parse([]byte(c.at), base); err != nil {
			t.Errorf("%s at the limit: %v", name, err)
		}
		if _, err := Parse([]byte(c.over), base); !errors.Is(err, ErrLimit) {
			t.Errorf("%s over the limit: %v", name, err)
		}
	}
}

// Every relative address takes on the playlist's own, so a small body can ask
// for gigabytes of resolved ones. A redirect chooses the base.
func TestParseBoundsResolvedAddresses(t *testing.T) {
	long := "https://live.test/" + strings.Repeat("d", 7000) + "/list.m3u8"
	body := []byte(media(strings.Repeat("#EXTINF:1,\na\n", 20000)))
	if _, err := Parse(body, long); !errors.Is(err, ErrLimit) {
		t.Errorf("20,000 addresses of 7 KB: %v", err)
	}
	if _, err := Parse([]byte(media("#EXTINF:1,\na\n")), long); err != nil {
		t.Errorf("one address of 7 KB: %v", err)
	}
	if _, err := Parse([]byte(media("#EXTINF:1,\na\n")), "https://live.test/"+strings.Repeat("d", 1<<20)+"/list.m3u8"); !errors.Is(err, ErrLimit) {
		t.Errorf("a 1 MiB base: %v", err)
	}
}

// Errors are shown to the reader and may be logged: they say what is wrong
// without repeating a server's text.
func TestParseErrorsDoNotQuoteTheServer(t *testing.T) {
	const evil = "\x1b]0;evil\x07"
	for _, text := range []string{
		media("#EXTINF:" + evil + ",\na\n"), media("#EXT-X-KEY:METHOD=" + evil + ",URI=\"k\"\n"), media("#EXTINF:1,\n" + evil + "\n"),
		media("#EXT-X-KEY:METHOD=AES-128,URI=\"k\",IV=" + evil + "\n"), "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=" + evil + "\na\n",
	} {
		if _, err := Parse([]byte(text), base); err == nil || strings.Contains(fmt.Sprint(err), "evil") {
			t.Errorf("%q: %v", text, err)
		}
	}
}

// Segments are often named after the time, and browsers take a colon in a
// relative address.
func TestParseColonInAddress(t *testing.T) {
	for ref, want := range map[string]string{
		"2026-12-22T18:00:00.ts":     "https://live.test/a/2026-12-22T18:00:00.ts",
		"seg_18:00:00.ts?t=1:2":      "https://live.test/a/seg_18:00:00.ts?t=1:2",
		"./18:00.ts":                 "https://live.test/a/18:00.ts",
		"/b/18:00.ts":                "https://live.test/b/18:00.ts",
		"https://cdn.test/a/18:0.ts": "https://cdn.test/a/18:0.ts",
	} {
		p, err := Parse([]byte(media("#EXTINF:1,\n"+ref+"\n")), "https://live.test/a/list.m3u8")
		if err != nil || p.Media.Segments[0].URL != want {
			t.Errorf("%s: %+v, %v", ref, p.Media, err)
		}
	}
}
