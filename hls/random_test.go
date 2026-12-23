// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package hls

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Whatever servers, networks and readers do, a session does not panic or hang,
// leaves nothing behind (run checks that), and no stream goes back in time.
func TestRandomSessions(t *testing.T) {
	for seed := range uint64(150) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex // fetches come from several goroutines
			rnd := rand.New(rand.NewPCG(seed, 0))
			chance := func(percent int) bool {
				mu.Lock()
				defer mu.Unlock()
				return rnd.IntN(100) < percent
			}
			number := func(n int) int {
				mu.Lock()
				defer mu.Unlock()
				return rnd.IntN(n)
			}
			length := time.Duration(1+number(10)) * time.Second
			srv := slowLadder(chance(70), length, 1+number(8))
			if chance(30) {
				srv.Count = 20 + number(40)
			}
			if chance(30) {
				srv.Tags = func(_ string, seq uint64) string {
					return map[bool]string{true: "#EXT-X-DISCONTINUITY\n"}[seq%7 == 3]
				}
			}
			offsets := map[string]int{}
			for _, v := range times {
				offsets["/v/"+v.URL+".m3u8"] = 1000 + number(2)*number(12)
			}
			trouble := number(12)
			run(t, srv, func(r *rig) {
				r.height, r.speed = 100+number(2000), (1+number(400))*1e5/8
				r.silent = func(path string) bool { return path != "/live.m3u8" && chance(trouble/4) }
				r.refuse = func(path string) error {
					if path != "/live.m3u8" && chance(trouble) {
						return errors.New("no luck")
					}
					return nil
				}
				r.rewrite = func(path, body string) string {
					head, rest, found := strings.Cut(body, "#EXT-X-MEDIA-SEQUENCE:")
					if !found {
						return body
					}
					var seq int
					fmt.Sscan(rest, &seq)
					_, rest, _ = strings.Cut(rest, "\n")
					if srv.Live && chance(trouble) {
						rest = ""
					}
					return fmt.Sprintf("%s#EXT-X-MEDIA-SEQUENCE:%d\n%s", head, seq+offsets[path], rest)
				}
			}, func(r *rig) {
				for range 60 {
					time.Sleep(time.Duration(number(5000)) * time.Millisecond)
					switch number(12) {
					case 0:
						r.s.Pause(true)
					case 1, 2:
						r.s.Pause(false)
					case 3:
						r.s.Live()
					case 4:
						r.s.Step(time.Duration(number(120)-60) * time.Second)
					case 5:
						r.setSpeed((1 + number(400)) * 1e5)
					case 6:
						srv.Jump(time.Duration(number(200)) * time.Second)
					}
				}
				for i := range r.count() {
					if got := r.seqs(i); !slices.IsSorted(got) || len(slices.Compact(slices.Clone(got))) != len(got) {
						t.Errorf("stream %d went back: %v", i, got)
					}
				}
			})
		})
	}
}
