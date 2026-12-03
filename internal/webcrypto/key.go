// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

// Package webcrypto operates on copied inputs and opaque keys, independently of the JS runtime.
package webcrypto

import (
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	_ "crypto/sha1"
	_ "crypto/sha256"
	_ "crypto/sha512"
	"math/big"
	"slices"
	"strings"
)

const MaxBytes = 4 << 20

type Error struct{ Name, Message string }

func (e *Error) Error() string    { return e.Message }
func fail(name, msg string) error { return &Error{name, msg} }
func unsupported() error          { return fail("NotSupportedError", "unsupported algorithm or operation") }
func invalid() error              { return fail("InvalidAccessError", "key does not permit this operation") }
func badData() error              { return fail("DataError", "invalid key data") }
func operation() error            { return fail("OperationError", "cryptographic operation failed") }

type Algorithm struct {
	Name, Hash, NamedCurve                                         string
	Length, ModulusLength, TagLength, Iterations, SaltLength       int
	PublicExponent, IV, Counter, AdditionalData, Salt, Info, Label []byte
	Public                                                         *Key
}
type Key struct {
	Algorithm   Algorithm
	Type        string
	Extractable bool
	Usages      []string
	material    any
}
type Pair struct{ Public, Private *Key }

func hash(name string) crypto.Hash {
	switch name {
	case "SHA-1":
		return crypto.SHA1
	case "SHA-256":
		return crypto.SHA256
	case "SHA-384":
		return crypto.SHA384
	case "SHA-512":
		return crypto.SHA512
	}
	return 0
}
func curve(name string) elliptic.Curve {
	switch name {
	case "P-256":
		return elliptic.P256()
	case "P-384":
		return elliptic.P384()
	case "P-521":
		return elliptic.P521()
	}
	return nil
}
func permitted(name, kind string) []string {
	switch name {
	case "AES-GCM", "AES-CBC", "AES-CTR":
		return []string{"encrypt", "decrypt", "wrapKey", "unwrapKey"}
	case "AES-KW":
		return []string{"wrapKey", "unwrapKey"}
	case "RSA-OAEP":
		if kind == "public" {
			return []string{"encrypt", "wrapKey"}
		}
		return []string{"decrypt", "unwrapKey"}
	case "ECDSA", "RSA-PSS", "RSASSA-PKCS1-v1_5", "Ed25519":
		if kind == "public" {
			return []string{"verify"}
		}
		return []string{"sign"}
	case "HMAC":
		return []string{"sign", "verify"}
	case "ECDH", "X25519", "HKDF", "PBKDF2":
		if kind != "public" {
			return []string{"deriveBits", "deriveKey"}
		}
	}
	return nil
}
func key(a Algorithm, kind string, material any, ext bool, usages []string) (*Key, error) {
	if kind != "public" && len(usages) == 0 {
		return nil, fail("SyntaxError", "secret and private keys require a usage")
	}
	for _, u := range usages {
		if !slices.Contains(permitted(a.Name, kind), u) {
			return nil, fail("SyntaxError", "invalid key usage")
		}
	}
	var normalized []string
	for _, u := range []string{"encrypt", "decrypt", "sign", "verify", "deriveKey", "deriveBits", "wrapKey", "unwrapKey"} {
		if slices.Contains(usages, u) {
			normalized = append(normalized, u)
		}
	}
	return &Key{a, kind, ext, normalized, material}, nil
}
func (k *Key) allows(name, use string) bool {
	return k != nil && k.Algorithm.Name == name && slices.Contains(k.Usages, use)
}
func length(a Algorithm) (int, error) {
	switch a.Name {
	case "AES-GCM", "AES-KW", "AES-CTR", "AES-CBC":
		if a.Length == 128 || a.Length == 192 || a.Length == 256 {
			return a.Length, nil
		}
	case "HMAC":
		h := hash(a.Hash)
		if h == 0 {
			return 0, unsupported()
		}
		if a.Length < 0 {
			return h.New().BlockSize() * 8, nil
		}
		if a.Length > 0 && a.Length <= MaxBytes*8 {
			return a.Length, nil
		}
	default:
		return 0, unsupported()
	}
	return 0, operation()
}
func Generate(a Algorithm, ext bool, usages []string) (any, error) {
	var priv, pub any
	switch a.Name {
	case "Ed25519":
		p, k, e := ed25519.GenerateKey(rand.Reader)
		if e != nil {
			return nil, e
		}
		priv, pub = k, p
	case "X25519":
		k, e := ecdh.X25519().GenerateKey(rand.Reader)
		if e != nil {
			return nil, e
		}
		priv, pub = k, k.PublicKey()
	case "ECDH", "ECDSA":
		c := curve(a.NamedCurve)
		if c == nil {
			return nil, unsupported()
		}
		k, e := ecdsa.GenerateKey(c, rand.Reader)
		if e != nil {
			return nil, e
		}
		priv, pub = k, &k.PublicKey
	case "RSA-OAEP", "RSA-PSS", "RSASSA-PKCS1-v1_5":
		if hash(a.Hash) == 0 {
			return nil, unsupported()
		}
		if a.ModulusLength < 1024 || a.ModulusLength > 4096 || len(a.PublicExponent) > 8 || new(big.Int).SetBytes(a.PublicExponent).Cmp(big.NewInt(65537)) != 0 {
			return nil, operation()
		}
		k, e := rsa.GenerateKey(rand.Reader, a.ModulusLength)
		if e != nil {
			return nil, operation()
		}
		priv, pub = k, &k.PublicKey
	default:
		bits, e := length(a)
		if e != nil {
			return nil, e
		}
		a.Length = bits
		b := make([]byte, (bits+7)/8)
		rand.Read(b)
		if bits%8 != 0 {
			b[len(b)-1] &= 0xff << (8 - bits%8)
		}
		return key(a, "secret", b, ext, usages)
	}
	var pu, pr []string
	for _, u := range usages {
		switch {
		case slices.Contains(permitted(a.Name, "public"), u):
			pu = append(pu, u)
		case slices.Contains(permitted(a.Name, "private"), u):
			pr = append(pr, u)
		default:
			return nil, fail("SyntaxError", "invalid key-pair usage")
		}
	}
	p, e := key(a, "public", pub, true, pu)
	if e != nil {
		return nil, e
	}
	k, e := key(a, "private", priv, ext, pr)
	if e != nil {
		return nil, e
	}
	return Pair{p, k}, nil
}
func isRSA(name string) bool { return strings.HasPrefix(name, "RSA") }

func (k *Key) StorageBytes() int {
	if secret, ok := k.material.([]byte); ok {
		return len(secret)
	}
	return 8192 // upper bound for the supported RSA/curve key material
}

// Supports checks the Web Crypto operation registry before reading its parameters.
func Supports(name, op string) bool {
	switch op {
	case "sign", "verify", "encrypt", "decrypt", "wrapKey", "unwrapKey", "deriveBits", "deriveKey":
		return slices.Contains(permitted(name, "public"), op) || slices.Contains(permitted(name, "private"), op)
	case "target":
		return name == "HKDF" || name == "PBKDF2" || name == "HMAC" || strings.HasPrefix(name, "AES-") && len(permitted(name, "secret")) != 0
	case "generateKey":
		if name == "HKDF" || name == "PBKDF2" {
			return false
		}
		fallthrough
	case "importKey":
		return len(permitted(name, "private")) != 0
	}
	return false
}
