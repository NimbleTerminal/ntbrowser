// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package hls

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"maps"
	"time"
)

const (
	keyBytes     = aes.BlockSize
	maxKeys      = 8       // some streams change theirs with every segment
	maxInitBytes = 1 << 20 // usually about one kilobyte
)

// Neither says more: a key must not reach the screen or a log.
var (
	errKey     = errors.New("the stream's key is not usable")
	errDecrypt = errors.New("a segment could not be decrypted")
)

// secrets is what segments need besides themselves. A fetch works on its own
// copy and Run takes over what it learned.
type secrets struct {
	keys map[string][]byte
	init *Init // whose bytes initBody holds
	body []byte
}

// gather fetches a segment and whatever it needs, and decrypts it.
func gather(ctx context.Context, fetch func(context.Context, Request) (Response, error), seg Segment, known secrets, limit int64, total time.Duration) ([]byte, secrets, error) {
	known.keys = maps.Clone(known.keys)
	get := func(url string, r Range, k *Key, seq uint64, limit int64) ([]byte, error) {
		var secret []byte
		if k != nil {
			if secret = known.keys[k.URL]; secret == nil {
				r, err := fetch(ctx, Request{URL: k.URL, Kind: SegmentRequest, Limit: keyBytes, Total: minTotal})
				if err != nil {
					return nil, err
				}
				if len(r.Body) != keyBytes {
					return nil, errKey
				}
				if len(known.keys) >= maxKeys || known.keys == nil {
					known.keys = map[string][]byte{}
				}
				secret = r.Body
				known.keys[k.URL] = secret
			}
		}
		res, err := fetch(ctx, Request{URL: url, Kind: SegmentRequest, Range: r, Limit: max(limit, 1), Total: total})
		if err != nil {
			return nil, err
		}
		if len(res.Body) == 0 {
			return nil, errEmpty
		}
		if k == nil {
			return res.Body, nil
		}
		iv := k.IV
		if !k.HasIV {
			binary.BigEndian.PutUint64(iv[8:], seq)
		}
		return decrypt(res.Body, secret, iv)
	}
	if seg.Init == nil {
		known.init, known.body = nil, nil
	} else if !sameInit(known.init, seg.Init) {
		body, err := get(seg.Init.URL, seg.Init.Range, seg.Init.Key, 0, min(limit, maxInitBytes))
		if err != nil {
			return nil, known, err
		}
		known.init, known.body = seg.Init, body
	}
	body, err := get(seg.URL, seg.Range, seg.Key, seg.Seq, limit-int64(len(known.body)))
	return body, known, err
}

// decrypt undoes AES-128 in CBC mode with PKCS #7 padding, in place.
func decrypt(body, key []byte, iv [16]byte) ([]byte, error) {
	n := len(body)
	if n == 0 || n%aes.BlockSize != 0 {
		return nil, errDecrypt
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errKey
	}
	cipher.NewCBCDecrypter(block, iv[:]).CryptBlocks(body, body)
	pad := int(body[n-1])
	if pad == 0 || pad > aes.BlockSize {
		return nil, errDecrypt
	}
	for _, b := range body[n-pad:] {
		if int(b) != pad {
			return nil, errDecrypt
		}
	}
	return body[:n-pad], nil
}
