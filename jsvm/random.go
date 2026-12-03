// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	crand "crypto/rand"
	"encoding/binary"
	"math/rand/v2"
	"sync"
)

// RandomSource seeds Math.random, and the legacy ntbrowser replay stream
// when explicitly selected. Frame owners may draw concurrently.
func RandomSource(seed uint64) func() float64 {
	var key [32]byte
	if seed == 0 {
		_, _ = crand.Read(key[:]) // never fails since Go 1.24; it aborts instead
	} else {
		binary.LittleEndian.PutUint64(key[:8], seed)
	}
	r := rand.New(rand.NewChaCha8(key))
	var mu sync.Mutex
	return func() float64 {
		mu.Lock()
		defer mu.Unlock()
		return r.Float64()
	}
}
