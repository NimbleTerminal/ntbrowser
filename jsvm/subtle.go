// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
package jsvm

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strings"

	"github.com/grafana/sobek"
	wc "nimbleterminal.dev/ntbrowser/internal/webcrypto"
)

// CryptoHost runs bounded computation over copied data. The returned completion
// belongs to the originating live VM owner. Embedders opt in by implementing it.
type CryptoHost interface{ RunCrypto(work func() func()) bool }

type subtleBinding struct {
	s              *Sandbox
	proto, handles *sobek.Object
	uint8          sobek.Value
	pending        int
}

func (s *Sandbox) installSubtle(crypto, cryptoProto *sobek.Object, host CryptoHost) {
	vm := s.vm
	proto := s.cryptoPrototype("SubtleCrypto")
	obj := vm.NewObject()
	_ = obj.SetPrototype(proto)
	handles, e := vm.New(vm.Get("WeakMap"))
	if e != nil {
		panic(e)
	}
	b := &subtleBinding{s: s, proto: s.cryptoPrototype("CryptoKey"), handles: handles, uint8: vm.Get("Uint8Array")}
	s.subtle = b
	s.accessor(cryptoProto, "subtle", func(v sobek.Value) sobek.Value {
		if v != crypto {
			panic(vm.NewTypeError("invalid Crypto receiver"))
		}
		return obj
	}, nil)
	for _, property := range []string{"type", "algorithm", "extractable", "usages"} {
		s.accessor(b.proto, property, func(v sobek.Value) sobek.Value {
			k := b.key(v)
			switch property {
			case "type":
				return vm.ToValue(k.Type)
			case "extractable":
				return vm.ToValue(k.Extractable)
			case "algorithm":
				return b.keyState(v).Get("algorithm")
			default:
				return b.keyState(v).Get("usages")
			}
		}, nil)
	}
	for method, count := range map[string]int{"digest": 2, "generateKey": 3, "importKey": 5, "exportKey": 2, "sign": 3, "verify": 4, "encrypt": 3, "decrypt": 3, "deriveBits": 2, "deriveKey": 5, "wrapKey": 4, "unwrapKey": 7} {
		s.cryptoMethod(proto, method, count, func(c sobek.FunctionCall) sobek.Value {
			promise, resolve, reject := vm.NewPromise()
			var run func() (any, error)
			if ex := vm.Try(func() {
				if c.This != obj || len(c.Arguments) < count {
					panic(vm.NewTypeError("invalid " + method + " invocation"))
				}
				run = b.prepare(method, c)
			}); ex != nil {
				_ = reject(ex.Value())
				return vm.ToValue(promise)
			}
			settle := func(value any, err error) error {
				if err != nil {
					var ce *wc.Error
					if errors.As(err, &ce) {
						return reject(s.eventException(ce.Name, ce.Message))
					}
					return reject(s.eventException("OperationError", "cryptographic operation failed"))
				}
				return resolve(b.result(value))
			}
			if b.pending >= 16 {
				_ = reject(s.eventException("QuotaExceededError", "too many pending crypto jobs"))
				return vm.ToValue(promise)
			}
			b.pending++
			if !host.RunCrypto(func() func() {
				value, err := run()
				return func() {
					b.pending--
					if s.running {
						if e := settle(value, err); e != nil {
							panic(e)
						}
						return
					}
					if e := s.Run(func(*sobek.Runtime) error { return settle(value, err) }); e != nil {
						s.host.Log("error", e.Error())
					}
				}
			}) {
				b.pending--
				_ = reject(s.eventException("QuotaExceededError", "crypto workers busy"))
			}
			return vm.ToValue(promise)
		})
	}
}
func (b *subtleBinding) keyState(v sobek.Value) *sobek.Object {
	state, e := b.s.privateGet(b.handles, v)
	if e != nil {
		panic(e)
	}
	o, ok := state.(*sobek.Object)
	if !ok {
		panic(b.s.vm.NewTypeError("expected CryptoKey"))
	}
	return o
}
func (b *subtleBinding) key(v sobek.Value) *wc.Key {
	return b.keyState(v).Get("handle").Export().(*wc.Key)
}
func (b *subtleBinding) usesArray(uses []string) *sobek.Object {
	vm := b.s.vm
	items := make([]any, len(uses))
	for i, v := range uses {
		items[i] = v
	}
	return vm.NewArray(items...)
}
func (b *subtleBinding) keyAlgorithm(a wc.Algorithm) *sobek.Object {
	vm := b.s.vm
	o := vm.NewObject()
	defineFrozen(o, "name", vm.ToValue(a.Name))
	if a.Hash != "" {
		h := vm.NewObject()
		defineFrozen(h, "name", vm.ToValue(a.Hash))
		defineFrozen(o, "hash", h)
	}
	if a.NamedCurve != "" {
		defineFrozen(o, "namedCurve", vm.ToValue(a.NamedCurve))
	}
	if a.ModulusLength > 0 {
		defineFrozen(o, "modulusLength", vm.ToValue(a.ModulusLength))
		v, e := vm.New(b.uint8, vm.ToValue(vm.NewArrayBuffer(bytes.Clone(a.PublicExponent))))
		if e != nil {
			panic(e)
		}
		defineFrozen(o, "publicExponent", v)
	}
	if a.Name == "HMAC" || strings.HasPrefix(a.Name, "AES-") {
		defineFrozen(o, "length", vm.ToValue(a.Length))
	}
	return o
}
func (b *subtleBinding) result(v any) sobek.Value {
	vm := b.s.vm
	switch x := v.(type) {
	case []byte:
		return vm.ToValue(vm.NewArrayBuffer(x))
	case *wc.Key:
		o := vm.NewObject()
		_ = o.SetPrototype(b.proto)
		state := b.s.record()
		_ = state.Set("handle", vm.ToValue(x))
		_ = state.Set("algorithm", b.keyAlgorithm(x.Algorithm))
		_ = state.Set("usages", b.usesArray(x.Usages))
		if _, e := b.s.privateSet(b.handles, o, state); e != nil {
			panic(e)
		}
		return o
	case wc.Pair:
		o := vm.NewObject()
		defineFrozen(o, "publicKey", b.result(x.Public))
		defineFrozen(o, "privateKey", b.result(x.Private))
		return o
	case *wc.JWK:
		raw, e := json.Marshal(x)
		if e != nil {
			panic(e)
		}
		o, e := b.s.jsonParse(sobek.Undefined(), vm.ToValue(string(raw)))
		if e != nil {
			panic(e)
		}

		return o
	case bool:
		return vm.ToValue(x)
	default:
		panic("unknown Web Crypto result")
	}
}
func (b *subtleBinding) data(v sobek.Value) []byte {
	data := b.s.bufferSource(v, false)
	if len(data) > wc.MaxBytes {
		panic(b.s.eventException("QuotaExceededError", "crypto input exceeds 4 MiB"))
	}
	return bytes.Clone(data)
}
func (b *subtleBinding) str(v sobek.Value, max int) string {
	if v == nil {
		panic(b.s.vm.NewTypeError("missing required value"))
	}
	s, ok := v.ToString().(sobek.String)
	if !ok || s.Length() > max {
		panic(b.s.vm.NewTypeError("invalid crypto string"))
	}
	return s.String()
}
func (b *subtleBinding) strings(v sobek.Value, usage bool) []string {
	if _, ok := v.(*sobek.Object); !ok {
		panic(b.s.vm.NewTypeError("expected a sequence"))
	}
	out := []string{}
	b.s.vm.ForOf(v, func(value sobek.Value) bool {
		u := b.str(value, 32)
		if len(out) >= 32 {
			panic(b.s.vm.NewTypeError("too many key usages"))
		}
		if usage {
			switch u {
			case "sign", "verify", "encrypt", "decrypt", "wrapKey", "unwrapKey", "deriveBits", "deriveKey", "encapsulateBits", "encapsulateKey", "decapsulateBits", "decapsulateKey":
			default:
				panic(b.s.vm.NewTypeError("invalid key usage"))
			}
		}
		out = append(out, u)
		return true
	})
	return out
}
func (b *subtleBinding) number(v sobek.Value, max float64) int {
	if v == nil {
		panic(b.s.vm.NewTypeError("missing algorithm parameter"))
	}
	n := math.Trunc(v.ToFloat())
	if math.IsNaN(n) || n < 0 || n > max {
		panic(b.s.vm.NewTypeError("invalid algorithm parameter"))
	}
	return int(n)
}
func (b *subtleBinding) algName(v sobek.Value) string {
	if obj, ok := v.(*sobek.Object); ok {
		v = obj.Get("name")
	}
	name := b.str(v, 128)
	for i := 0; i < len(name); i++ {
		if name[i] >= 128 {
			panic(b.s.eventException("NotSupportedError", "unsupported algorithm"))
		}
	}
	return strings.ToUpper(name)
}
func (b *subtleBinding) hashName(v sobek.Value) string {
	name := b.algName(v)
	switch name {
	case "SHA-1", "SHA-256", "SHA-384", "SHA-512":
		return name
	}
	panic(b.s.eventException("NotSupportedError", "unsupported digest"))
}
func (b *subtleBinding) algorithm(op string, v sobek.Value) wc.Algorithm {
	name := b.algName(v)
	switch name {
	case "ED25519":
		name = "Ed25519"
	case "RSASSA-PKCS1-V1_5":
		name = "RSASSA-PKCS1-v1_5"
	}
	if !wc.Supports(name, op) {
		panic(b.s.eventException("NotSupportedError", "unsupported algorithm for "+op))
	}
	o, ok := v.(*sobek.Object)
	get := func(k string) sobek.Value {
		if ok {
			return o.Get(k)
		}
		return nil
	}
	required := func(k string) sobek.Value {
		x := get(k)
		if x == nil || sobek.IsUndefined(x) {
			panic(b.s.vm.NewTypeError("missing " + k))
		}
		return x
	}
	a := wc.Algorithm{Name: name, Length: -1, TagLength: 128}
	setup := op == "generateKey" || op == "importKey" || op == "target"
	switch name {
	case "HMAC":
		if setup {
			a.Hash = b.hashName(required("hash"))
			if n := get("length"); n != nil && !sobek.IsUndefined(n) {
				a.Length = b.number(n, math.MaxUint32)
			}
		}
	case "RSA-PSS", "RSA-OAEP", "RSASSA-PKCS1-v1_5":
		if setup {
			a.Hash = b.hashName(required("hash"))
		}
		if op == "generateKey" {
			a.ModulusLength = b.number(required("modulusLength"), math.MaxUint32)
			exponent := b.s.bufferSource(required("publicExponent"), true)
			if len(exponent) > 8 {
				panic(b.s.eventException("OperationError", "unsupported RSA exponent"))
			}
			a.PublicExponent = bytes.Clone(exponent)
		}
		if !setup && name == "RSA-PSS" {
			a.SaltLength = b.number(required("saltLength"), math.MaxUint32)
		}
		if !setup && name == "RSA-OAEP" {
			if v := get("label"); v != nil && !sobek.IsUndefined(v) {
				a.Label = b.data(v)
			}
		}
	case "ECDSA", "ECDH":
		if setup {
			a.NamedCurve = b.str(required("namedCurve"), 16)
		} else if name == "ECDSA" {
			a.Hash = b.hashName(required("hash"))
		} else {
			a.Public = b.key(required("public"))
		}
	case "Ed25519":
	case "X25519":
		if !setup {
			a.Public = b.key(required("public"))
		}
	case "AES-GCM", "AES-CBC", "AES-CTR", "AES-KW":
		if op == "generateKey" || op == "target" {
			a.Length = b.number(required("length"), 65535)
		}
		if !setup {
			switch name {
			case "AES-CTR":
				a.Counter = b.data(required("counter"))
				a.Length = b.number(required("length"), 255)
			case "AES-GCM", "AES-CBC":
				a.IV = b.data(required("iv"))
				if name == "AES-GCM" {
					if n := get("tagLength"); n != nil && !sobek.IsUndefined(n) {
						a.TagLength = b.number(n, 255)
					}
					if d := get("additionalData"); d != nil && !sobek.IsUndefined(d) {
						a.AdditionalData = b.data(d)
					}
				}
			}
		}
	case "HKDF", "PBKDF2":
		if !setup {
			a.Hash = b.hashName(required("hash"))
			a.Salt = b.data(required("salt"))
			if name == "HKDF" {
				a.Info = b.data(required("info"))
			} else {
				a.Iterations = b.number(required("iterations"), math.MaxUint32)
			}
		}
	default:
		panic(b.s.eventException("NotSupportedError", "unsupported algorithm"))
	}
	return a
}
func (b *subtleBinding) jwk(v sobek.Value) *wc.JWK {
	o, ok := v.(*sobek.Object)
	if !ok {
		panic(b.s.vm.NewTypeError("expected JsonWebKey"))
	}
	j := &wc.JWK{}
	for _, field := range []struct {
		name string
		p    *string
	}{{"kty", &j.Kty}, {"k", &j.K}, {"alg", &j.Alg}, {"use", &j.Use}, {"crv", &j.Crv}, {"x", &j.X}, {"y", &j.Y}, {"d", &j.D}, {"n", &j.N}, {"e", &j.E}, {"p", &j.P}, {"q", &j.Q}, {"dp", &j.DP}, {"dq", &j.DQ}, {"qi", &j.QI}} {
		if raw := o.Get(field.name); raw != nil && !sobek.IsUndefined(raw) {
			limit := 8192
			if field.name == "k" {
				limit = wc.MaxBytes
			}
			*field.p = b.str(raw, limit)
		}
	}
	if ext := o.Get("ext"); ext != nil && !sobek.IsUndefined(ext) {
		v := ext.ToBoolean()
		j.Ext = &v
	}
	if ops := o.Get("key_ops"); ops != nil && !sobek.IsUndefined(ops) {
		j.Ops = b.strings(ops, false)
	}
	return j
}
func (b *subtleBinding) prepare(op string, c sobek.FunctionCall) func() (any, error) {
	arg := c.Argument
	format := func() string {
		f := b.str(arg(0), 16)
		switch f {
		case "raw", "spki", "pkcs8", "jwk":
			return f
		}
		panic(b.s.vm.NewTypeError("invalid key format"))
	}
	switch op {
	case "digest":
		name := b.hashName(arg(0))
		data := b.data(arg(1))
		return func() (any, error) { return wc.Digest(name, data) }
	case "generateKey":
		a := b.algorithm(op, arg(0))
		ext := arg(1).ToBoolean()
		u := b.strings(arg(2), true)
		return func() (any, error) { return wc.Generate(a, ext, u) }
	case "importKey":
		f := format()
		a := b.algorithm(op, arg(2))
		var d []byte
		var j *wc.JWK
		if f == "jwk" {
			j = b.jwk(arg(1))
		} else {
			d = b.data(arg(1))
		}
		ext := arg(3).ToBoolean()
		u := b.strings(arg(4), true)
		return func() (any, error) { return wc.Import(f, d, j, a, ext, u) }
	case "exportKey":
		f := format()
		k := b.key(arg(1))
		return func() (any, error) { return wc.Export(f, k) }
	case "wrapKey":
		f := format()
		k := b.key(arg(1))
		w := b.key(arg(2))
		a := b.algorithm(op, arg(3))
		return func() (any, error) { return wc.Wrap(f, k, w, a) }
	case "unwrapKey":
		f := format()
		d := b.data(arg(1))
		k := b.key(arg(2))
		a := b.algorithm(op, arg(3))
		target := b.algorithm("importKey", arg(4))
		ext := arg(5).ToBoolean()
		u := b.strings(arg(6), true)
		return func() (any, error) { return wc.Unwrap(f, d, k, a, target, ext, u) }
	}
	a := b.algorithm(op, arg(0))
	k := b.key(arg(1))
	switch op {
	case "sign", "verify":
		data := b.data(arg(2))
		var sig []byte
		if op == "verify" {
			sig = data
			data = b.data(arg(3))
		}
		return func() (any, error) { return wc.Signature(op, a, k, data, sig) }
	case "encrypt", "decrypt":
		data := b.data(arg(2))
		return func() (any, error) { return wc.Crypt(op, a, k, data) }
	case "deriveBits":
		bits := -1
		if n := arg(2); !sobek.IsUndefined(n) && !sobek.IsNull(n) {
			bits = b.number(n, math.MaxUint32)
		}
		return func() (any, error) { return wc.Derive(op, a, k, bits) }
	case "deriveKey":
		target := b.algorithm("target", arg(2))
		ext := arg(3).ToBoolean()
		u := b.strings(arg(4), true)
		return func() (any, error) { return wc.DeriveKey(a, k, target, ext, u) }
	}
	panic("unknown crypto operation")
}
