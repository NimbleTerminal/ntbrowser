// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
package webcrypto

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"encoding/binary"
	"math/big"

	"github.com/cloudflare/circl/blindsign/blindrsa"
)

// Go's rsa.PSSSaltLengthAuto uses the integer zero. Web Crypto instead
// specifies an exact, empty salt. Construct the deterministic RFC 8017 §9.1.1
// representative for that case only. CIRCL supplies the blinded, checked RSA
// private operation; raw representatives are never accepted from callers.
func emptySaltPSS(k *Key, h crypto.Hash, digest, sig []byte, verify bool) (any, error) {
	var pub *rsa.PublicKey
	if verify {
		pub = k.material.(*rsa.PublicKey)
	} else {
		pub = &k.material.(*rsa.PrivateKey).PublicKey
	}
	bits := pub.N.BitLen() - 1
	size := (bits + 7) / 8
	if size < h.Size()+2 {
		return nil, operation()
	}
	rep := make([]byte, pub.Size())
	em := rep[len(rep)-size:]
	db := em[:size-h.Size()-1]
	sum := h.New()
	sum.Write(make([]byte, 8))
	sum.Write(digest)
	hashed := sum.Sum(nil)
	var i [4]byte
	for start := 0; start < len(db); start += h.Size() {
		binary.BigEndian.PutUint32(i[:], uint32(start/h.Size()))
		sum.Reset()
		sum.Write(hashed)
		sum.Write(i[:])
		copy(db[start:], sum.Sum(nil))
	}
	db[len(db)-1] ^= 1
	db[0] &= byte(0xff >> (size*8 - bits))
	copy(em[len(db):], hashed)
	em[len(em)-1] = 0xbc
	if verify {
		s := new(big.Int).SetBytes(sig)
		if len(sig) != pub.Size() || s.Cmp(pub.N) >= 0 {
			return false, nil
		}
		actual := s.Exp(s, big.NewInt(int64(pub.E)), pub.N).FillBytes(make([]byte, pub.Size()))
		return bytes.Equal(rep, actual), nil
	}
	return blindrsa.NewSigner(k.material.(*rsa.PrivateKey)).BlindSign(rep)
}
