// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package hls

import (
	"testing"
	"time"
)

func FuzzParse(f *testing.F) {
	for _, s := range []string{
		"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1945477,CODECS=\"avc1,mp4a\",RESOLUTION=640x360\nv.m3u8\n",
		media("#EXT-X-MEDIA-SEQUENCE:41\n#EXT-X-DISCONTINUITY\n#EXTINF:2.002,t\none.ts\n#EXT-X-GAP\n#EXTINF:2,\n../two.ts\n#EXT-X-ENDLIST\n"),
		media("#EXT-X-MAP:URI=\"i.mp4\",BYTERANGE=\"9@1\"\n#EXTINF:1,\n#EXT-X-BYTERANGE:5@10\na\n#EXTINF:1,\n#EXT-X-BYTERANGE:5\na\n"),
		media("#EXT-X-KEY:METHOD=AES-128,URI=\"k\",IV=0x0f\n#EXTINF:1,\na\n#EXT-X-KEY:METHOD=NONE\n#EXTINF:1,\nb\n"),
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		p, err := Parse(body, base)
		if err != nil {
			return
		}
		if len(body) > MaxPlaylistBytes || (p.Media == nil) == (len(p.Variants) == 0) || len(p.Variants) > maxVariants {
			t.Fatalf("%+v", p)
		}
		for _, v := range p.Variants {
			if v.Bandwidth < 0 || v.Width < 0 || v.Height < 0 || v.URL == "" || len(v.URL) > maxURLBytes {
				t.Fatalf("%+v", v)
			}
		}
		if p.Media == nil {
			return
		}
		if m := p.Media; m.Target < time.Second || m.Target > time.Minute || len(m.Segments) > maxSegments {
			t.Fatalf("%+v", m)
		}
		var at time.Duration
		for i, s := range p.Media.Segments {
			if s.Start != at || s.Duration < 0 || s.Duration > maxSegmentDuration || s.URL == "" || len(s.URL) > maxURLBytes {
				t.Fatalf("segment %d: %+v", i, s)
			}
			at += s.Duration
			if i > 0 && (s.Seq != p.Media.Segments[i-1].Seq+1 || s.Disc < p.Media.Segments[i-1].Disc) {
				t.Fatalf("segment %d: %+v", i, s)
			}
			for _, r := range []Range{s.Range, initRange(s)} {
				if r != (Range{}) && (r.Offset < 0 || r.Length <= 0 || r.Offset+r.Length < 0) {
					t.Fatalf("segment %d: %+v", i, r)
				}
			}
			if s.Init != nil && s.Init.Key != nil && !s.Init.Key.HasIV {
				t.Fatalf("segment %d: init without an IV", i)
			}
		}
	})
}

func initRange(s Segment) Range {
	if s.Init == nil {
		return Range{}
	}
	return s.Init.Range
}
