// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"crypto/rand"
	"encoding/hex"

	"github.com/grafana/sobek"
	"nimbleterminal.dev/ntbrowser/origin"
)

// maxRandomValuesBytes is the Web Crypto quota for one getRandomValues call.
const maxRandomValuesBytes = 65536

func (s *Sandbox) installCrypto() {
	vm := s.vm
	typedProto := vm.Get("Uint8Array").(*sobek.Object).Get("prototype").(*sobek.Object).Prototype()
	descriptor, _ := sobek.AssertFunction(vm.Get("Object").(*sobek.Object).Get("getOwnPropertyDescriptor"))
	getter := func(key sobek.Value) sobek.Callable {
		d, err := descriptor(sobek.Undefined(), typedProto, key)
		if err != nil {
			panic(err)
		}
		f, _ := sobek.AssertFunction(d.(*sobek.Object).Get("get"))
		return f
	}
	typedBuffer := getter(vm.ToValue("buffer"))
	typedOffset := getter(vm.ToValue("byteOffset"))
	typedLength := getter(vm.ToValue("byteLength"))
	typedTag := getter(sobek.SymToStringTag)
	call := func(f sobek.Callable, v sobek.Value) sobek.Value {
		r, err := f(v)
		if err != nil {
			panic(err)
		}
		return r
	}
	integerViews := map[string]bool{"Int8Array": true, "Uint8Array": true, "Uint8ClampedArray": true, "Int16Array": true, "Uint16Array": true, "Int32Array": true, "Uint32Array": true, "BigInt64Array": true, "BigUint64Array": true}

	secure := !s.cfg.InsecureAncestor && origin.Trustworthy(s.cfg.Location)
	defineFrozen(vm.GlobalObject(), "isSecureContext", vm.ToValue(secure))
	proto := s.cryptoPrototype("Crypto")
	dataProto := vm.Get("DataView").(*sobek.Object).Get("prototype")
	d, _ := descriptor(sobek.Undefined(), dataProto, vm.ToValue("buffer"))
	dataBuffer, _ := sobek.AssertFunction(d.(*sobek.Object).Get("get"))
	crypto := vm.NewObject()
	_ = crypto.SetPrototype(proto)
	s.cryptoMethod(proto, "getRandomValues", 1, func(c sobek.FunctionCall) sobek.Value {
		if c.This != crypto {
			panic(vm.NewTypeError("invalid Crypto receiver"))
		}
		v := c.Argument(0)
		// Intrinsic getters, never page-controlled fields: a plain object or a
		// Proxy is not a view, and a spoofed buffer property is ignored.
		buffer, err := typedBuffer(v)
		if err != nil {
			if _, e := dataBuffer(v); e == nil {
				panic(s.eventException("TypeMismatchError", "expected integer typed array"))
			}
			panic(vm.NewTypeError("argument must be an integer typed array"))
		}
		if !integerViews[call(typedTag, v).String()] {
			panic(s.eventException("TypeMismatchError", "getRandomValues requires an integer typed array"))
		}
		offset := int(call(typedOffset, v).ToInteger())
		length := int(call(typedLength, v).ToInteger())
		if length > maxRandomValuesBytes {
			panic(s.eventException("QuotaExceededError", "getRandomValues fills at most 65536 bytes"))
		}
		ab, ok := buffer.Export().(sobek.ArrayBuffer)
		if !ok || ab.Detached() {
			panic(vm.NewTypeError("detached buffer"))
		}
		s.fillRandom(ab.Bytes()[offset : offset+length])
		return v
	})
	defineFrozen(vm.GlobalObject(), "crypto", crypto)
	if !secure {
		return
	}
	if host, ok := s.host.(CryptoHost); ok {
		s.installSubtle(crypto, proto, host)
	}
	s.cryptoMethod(proto, "randomUUID", 0, func(c sobek.FunctionCall) sobek.Value {
		if c.This != crypto {
			panic(vm.NewTypeError("invalid Crypto receiver"))
		}
		var b [16]byte
		s.fillRandom(b[:])
		b[6] = b[6]&0x0f | 0x40 // version 4
		b[8] = b[8]&0x3f | 0x80 // RFC 4122 variant
		var text [36]byte
		hex.Encode(text[0:8], b[0:4])
		hex.Encode(text[9:13], b[4:6])
		hex.Encode(text[14:18], b[6:8])
		hex.Encode(text[19:23], b[8:10])
		hex.Encode(text[24:36], b[10:16])
		text[8], text[13], text[18], text[23] = '-', '-', '-', '-'
		return vm.ToValue(string(text[:]))
	})
}

// Glynx always uses OS entropy. Only an explicit ntbrowser replay uses the
// six-byte draws from its configured deterministic generator.
func (s *Sandbox) fillRandom(dst []byte) {
	if !s.cfg.ReplayCrypto {
		rand.Read(dst)
		return
	}
	for i := 0; i < len(dst); i += 6 {
		u := uint64(s.cfg.Rand() * (1 << 53))
		for j := 0; j < 6 && i+j < len(dst); j++ {
			dst[i+j] = byte(u >> (8 * j))
		}
	}
}

func (s *Sandbox) cryptoPrototype(name string) *sobek.Object {
	p := s.vm.NewObject()
	ctor := s.vm.ToValue(func(sobek.ConstructorCall) *sobek.Object { panic(s.vm.NewTypeError("Illegal constructor")) }).(*sobek.Object)
	_ = ctor.DefineDataProperty("name", s.vm.ToValue(name), sobek.FLAG_FALSE, sobek.FLAG_TRUE, sobek.FLAG_FALSE)
	_ = ctor.Set("prototype", p)
	defineFrozen(p, "constructor", ctor)
	_ = p.DefineDataPropertySymbol(sobek.SymToStringTag, s.vm.ToValue(name), sobek.FLAG_FALSE, sobek.FLAG_FALSE, sobek.FLAG_FALSE)
	defineFrozen(s.vm.GlobalObject(), name, ctor)
	return p
}

// Keep host methods hardened while exposing the Web IDL method names and arities.
func (s *Sandbox) cryptoMethod(proto *sobek.Object, name string, arity int, fn func(sobek.FunctionCall) sobek.Value) {
	method := s.vm.ToValue(fn).(*sobek.Object)
	_ = method.DefineDataProperty("length", s.vm.ToValue(arity), sobek.FLAG_FALSE, sobek.FLAG_TRUE, sobek.FLAG_FALSE)
	_ = method.DefineDataProperty("name", s.vm.ToValue(name), sobek.FLAG_FALSE, sobek.FLAG_TRUE, sobek.FLAG_FALSE)
	defineFrozen(proto, name, method)
}
