// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package hls

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// NIST SP 800-38A, F.2.2, with the padding block that HLS adds (RFC 8216 4.3.2.4).
func TestDecryptVector(t *testing.T) {
	key := unhex(t, "2b7e151628aed2a6abf7158809cf4f3c")
	iv := [16]byte(unhex(t, "000102030405060708090a0b0c0d0e0f"))
	plain := unhex(t, "6bc1bee22e409f96e93d7e117393172a ae2d8a571e03ac9c9eb76fac45af8e51 30c81c46a35ce411e5fbc1191a0a52ef f69f2445df4f9b17ad2b417be66c3710")
	secret := unhex(t, "7649abac8119b246cee98e9b12e9197d 5086cb9b507219ee95db113a917678b2 73bed6b8e3c1743b7116e69e22229516 3ff1caa1681fac09120eca307586e1a7")
	if sealed := seal(key, iv, plain); !bytes.Equal(sealed[:64], secret) || len(sealed) != 80 {
		t.Fatalf("the test's own encryption is wrong: %x", sealed)
	}
	got, err := decrypt(seal(key, iv, plain), key, iv)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("%x, %v", got, err)
	}
}

func seal(key []byte, iv [16]byte, plain []byte) []byte {
	n := 16 - len(plain)%16
	out := append(bytes.Clone(plain), bytes.Repeat([]byte{byte(n)}, n)...)
	b, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	cipher.NewCBCEncrypter(b, iv[:]).CryptBlocks(out, out)
	return out
}

func TestDecryptPadding(t *testing.T) {
	key, iv := []byte("0123456789abcdef"), [16]byte{1}
	for n := range 40 {
		plain := bytes.Repeat([]byte{7}, n)
		if got, err := decrypt(seal(key, iv, plain), key, iv); err != nil || !bytes.Equal(got, plain) {
			t.Errorf("%d bytes: %x, %v", n, got, err)
		}
	}
	raw := func(block []byte) []byte { // encrypted with whatever padding it has
		b, _ := aes.NewCipher(key)
		out := bytes.Clone(block)
		cipher.NewCBCEncrypter(b, iv[:]).CryptBlocks(out, out)
		return out
	}
	for name, body := range map[string][]byte{
		"empty":        {},
		"not a block":  make([]byte, 17),
		"zero":         raw(make([]byte, 16)),
		"over 16":      raw(append(make([]byte, 15), 17)),
		"over a block": raw(append(make([]byte, 15), bytes.Repeat([]byte{17}, 17)...)),
		"uneven":       raw(append(make([]byte, 14), 3, 2)),
	} {
		if got, err := decrypt(body, key, iv); err == nil {
			t.Errorf("%s: %x", name, got)
		}
	}
	if _, err := decrypt(make([]byte, 16), key[:15], iv); err == nil {
		t.Error("a short key was accepted")
	}
}

func TestEncryptedStream(t *testing.T) {
	keys := map[string][]byte{"/k1": []byte("first-secret-key"), "/k2": []byte("other-secret-key")}
	plain := labelled(2*time.Second, segmentSize)
	srv := recording(12, 2*time.Second)
	srv.Head = "#EXT-X-KEY:METHOD=AES-128,URI=\"/k1\"\n"
	srv.Tags = tagAt(6, "#EXT-X-KEY:METHOD=AES-128,URI=\"/k2\",IV=0x0f\n")
	srv.Media = func(v string, seq uint64) []byte {
		if seq >= 6 {
			return seal(keys["/k2"], [16]byte{15: 0x0f}, plain(v, seq))
		}
		var iv [16]byte
		binary.BigEndian.PutUint64(iv[8:], seq)
		return seal(keys["/k1"], iv, plain(v, seq))
	}
	srv.Answer = func(w http.ResponseWriter, r *http.Request) bool {
		_, _ = w.Write(keys[r.URL.Path])
		return keys[r.URL.Path] != nil
	}
	run(t, srv, nil, func(r *rig) {
		r.until(Ended, 30*time.Second)
		if got := r.seqs(0); r.count() != 1 || !reflect.DeepEqual(got, from(0, 12)) {
			t.Errorf("a new key needs no new stream: %d, %v", r.count(), got)
		}
		if got := strings.Join(r.streams[0].pieces, ""); got != "" { // a wrong IV spoils only the first block
			t.Errorf("%q", got)
		}
		if a, b := len(srv.Requests("/k1")), len(srv.Requests("/k2")); a != 1 || b != 1 {
			t.Errorf("keys fetched %d and %d times", a, b)
		}
		for _, q := range r.asked {
			if strings.Contains(q.URL, "/k") && (q.Limit != 16 || q.Kind != SegmentRequest) {
				t.Errorf("%+v", q)
			}
		}
	})
}

func TestEncryptedInitSegment(t *testing.T) {
	key, iv := []byte("first-secret-key"), [16]byte{15: 9}
	plain := labelled(2*time.Second, segmentSize)
	srv := recording(3, 2*time.Second)
	srv.Head = "#EXT-X-KEY:METHOD=AES-128,URI=\"/k\",IV=0x09\n#EXT-X-MAP:URI=\"/i.mp4\"\n"
	srv.Media = func(v string, seq uint64) []byte { return seal(key, iv, plain(v, seq)) }
	initSegments(srv, map[string]string{"/k": string(key), "/i.mp4": string(seal(key, iv, []byte("INIT-A")))})
	run(t, srv, nil, func(r *rig) {
		r.until(Ended, 10*time.Second)
		if got := r.streams[0].pieces[0]; got != "INIT-A" {
			t.Errorf("%q", got)
		}
	})
}

// Neither a wrong key nor a wrong length may reach the reader or a log.
func TestBadKeys(t *testing.T) {
	const secret = "sixteen-byte-key"
	for name, key := range map[string]string{"wrong": secret, "short": secret[:15], "empty": ""} {
		t.Run(name, func(t *testing.T) {
			srv := recording(5, 2*time.Second)
			srv.Head = "#EXT-X-KEY:METHOD=AES-128,URI=\"/k\"\n"
			srv.Media = func(v string, seq uint64) []byte {
				return seal([]byte("the-true-key-is-"), [16]byte{}, []byte("media"))
			}
			initSegments(srv, map[string]string{"/k": key})
			run(t, srv, nil, func(r *rig) {
				r.until(Failed, 10*time.Second)
				if got := r.state(); got.Err == nil || strings.Contains(fmt.Sprintf("%+v %x", got, got.Err), "sixteen") || strings.Contains(fmt.Sprintf("%+v", got), hex.EncodeToString([]byte(secret))) {
					t.Errorf("%+v", got)
				}
				if r.count() != 0 {
					t.Error("something undecrypted was played")
				}
			})
		})
	}
}

// A key server that fails once is asked again, like any other.
func TestKeyIsRetried(t *testing.T) {
	key := []byte("first-secret-key")
	plain := labelled(2*time.Second, segmentSize)
	srv := recording(3, 2*time.Second)
	srv.Head = "#EXT-X-KEY:METHOD=AES-128,URI=\"/k\",IV=0x09\n"
	srv.Media = func(v string, seq uint64) []byte { return seal(key, [16]byte{15: 9}, plain(v, seq)) }
	var asked atomic.Int32
	srv.Answer = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/k" {
			return false
		}
		switch asked.Add(1) {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		case 2:
			_, _ = w.Write(key[:15])
			return true
		}
		_, _ = w.Write(key)
		return true
	}
	run(t, srv, nil, func(r *rig) {
		r.until(Ended, 10*time.Second)
		if asked.Load() != 3 {
			t.Errorf("asked %d times", asked.Load())
		}
	})
}
