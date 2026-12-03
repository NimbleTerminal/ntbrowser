// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
package webcrypto

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/rsa"
	"crypto/subtle"
	"encoding/json"
	"math/big"

	"filippo.io/edwards25519"

	kw "github.com/go-jose/go-jose/v4/cipher"
)

func Digest(name string, input []byte) ([]byte, error) {
	h := hash(name)
	if h == 0 {
		return nil, unsupported()
	}
	d := h.New()
	d.Write(input)
	return d.Sum(nil), nil
}
func Signature(use string, a Algorithm, k *Key, msg, sig []byte) (any, error) {
	if !k.allows(a.Name, use) {
		return nil, invalid()
	}
	verify := use == "verify"
	switch a.Name {
	case "Ed25519":
		if verify {
			pub := k.material.(ed25519.PublicKey)
			if len(sig) != ed25519.SignatureSize || !validEdPoint(pub) || !validEdPoint(sig[:32]) {
				return false, nil
			}
			return ed25519.Verify(pub, msg, sig), nil
		}
		return ed25519.Sign(k.material.(ed25519.PrivateKey), msg), nil
	case "HMAC":
		h := hmac.New(hash(k.Algorithm.Hash).New, k.material.([]byte))
		h.Write(msg)
		out := h.Sum(nil)
		if verify {
			return hmac.Equal(out, sig), nil
		}
		return out, nil
	case "ECDSA":
		digest, e := Digest(a.Hash, msg)
		if e != nil {
			return nil, e
		}
		size := (curve(k.Algorithm.NamedCurve).Params().BitSize + 7) / 8
		if verify {
			if len(sig) != 2*size {
				return false, nil
			}
			return ecdsa.Verify(k.material.(*ecdsa.PublicKey), digest, new(big.Int).SetBytes(sig[:size]), new(big.Int).SetBytes(sig[size:])), nil
		}
		r, s, e := ecdsa.Sign(rand.Reader, k.material.(*ecdsa.PrivateKey), digest)
		if e != nil {
			return nil, operation()
		}
		out := make([]byte, 2*size)
		r.FillBytes(out[:size])
		s.FillBytes(out[size:])
		return out, nil
	case "RSA-PSS", "RSASSA-PKCS1-v1_5":
		h := hash(k.Algorithm.Hash)
		d, _ := Digest(k.Algorithm.Hash, msg)
		if a.Name == "RSA-PSS" {
			if a.SaltLength == 0 {
				return emptySaltPSS(k, h, d, sig, verify)
			}
			if a.SaltLength < 0 || a.SaltLength > 512 {
				return nil, operation()
			}
			opts := &rsa.PSSOptions{SaltLength: a.SaltLength}
			if verify {
				return rsa.VerifyPSS(k.material.(*rsa.PublicKey), h, d, sig, opts) == nil, nil
			}
			return rsa.SignPSS(rand.Reader, k.material.(*rsa.PrivateKey), h, d, opts)
		}
		if verify {
			return rsa.VerifyPKCS1v15(k.material.(*rsa.PublicKey), h, d, sig) == nil, nil
		}
		return rsa.SignPKCS1v15(rand.Reader, k.material.(*rsa.PrivateKey), h, d)
	}
	return nil, unsupported()
}
func Crypt(use string, a Algorithm, k *Key, in []byte) ([]byte, error) {
	if !k.allows(a.Name, use) {
		return nil, invalid()
	}
	decrypt := use == "decrypt" || use == "unwrapKey"
	if a.Name == "RSA-OAEP" {
		h := hash(k.Algorithm.Hash).New()
		if decrypt {
			return rsa.DecryptOAEP(h, rand.Reader, k.material.(*rsa.PrivateKey), in, a.Label)
		}
		return rsa.EncryptOAEP(h, rand.Reader, k.material.(*rsa.PublicKey), in, a.Label)
	}
	secret, ok := k.material.([]byte)
	if !ok {
		return nil, unsupported()
	}
	block, err := aes.NewCipher(secret)
	if err != nil {
		return nil, operation()
	}
	switch a.Name {
	case "AES-KW":
		if len(in)%8 != 0 || len(in) < 16 || decrypt && len(in) < 24 {
			return nil, operation()
		}
		if decrypt {
			return kw.KeyUnwrap(block, in)
		}
		return kw.KeyWrap(block, in)
	case "AES-GCM":
		return gcm(block, decrypt, a, in)
	case "AES-CTR":
		if len(a.Counter) != 16 || a.Length < 1 || a.Length > 128 {
			return nil, operation()
		}
		blocks := (len(in) + 15) / 16
		if a.Length < 32 && uint64(blocks) > uint64(1)<<a.Length {
			return nil, operation()
		}
		counter := [16]byte(a.Counter)
		var stream [16]byte
		out := make([]byte, len(in))
		for i := 0; i < len(in); i += 16 {
			block.Encrypt(stream[:], counter[:])
			n := min(16, len(in)-i)
			subtle.XORBytes(out[i:i+n], in[i:i+n], stream[:n])
			for j, bits := 15, a.Length; bits > 0; j, bits = j-1, bits-8 {
				mask := byte((1 << min(bits, 8)) - 1)
				v := (counter[j] + 1) & mask
				counter[j] = counter[j]&^mask | v
				if v != 0 {
					break
				}
			}
		}
		return out, nil
	case "AES-CBC":
		if len(a.IV) != 16 {
			return nil, operation()
		}
		if !decrypt {
			n := 16 - len(in)%16
			out := append(bytes.Clone(in), bytes.Repeat([]byte{byte(n)}, n)...)
			cipher.NewCBCEncrypter(block, a.IV).CryptBlocks(out, out)
			return out, nil
		}
		if len(in) == 0 || len(in)%16 != 0 {
			return nil, operation()
		}
		out := make([]byte, len(in))
		cipher.NewCBCDecrypter(block, a.IV).CryptBlocks(out, in)
		n := int(out[len(out)-1])
		good := subtle.ConstantTimeLessOrEq(1, n) & subtle.ConstantTimeLessOrEq(n, 16)
		for i := 1; i <= 16; i++ {
			good &= 1 ^ (subtle.ConstantTimeLessOrEq(i, n) & (1 ^ subtle.ConstantTimeByteEq(out[len(out)-i], byte(n))))
		}
		if good != 1 {
			return nil, operation()
		}
		return out[:len(out)-n], nil
	}
	return nil, unsupported()
}
func gcm(b cipher.Block, decrypt bool, a Algorithm, in []byte) ([]byte, error) {
	switch a.TagLength {
	case 32, 64, 96, 104, 112, 120, 128:
	default:
		return nil, operation()
	}
	if len(a.IV) == 0 {
		return nil, operation()
	}
	g, e := cipher.NewGCMWithNonceSize(b, len(a.IV))
	if e != nil {
		return nil, operation()
	}
	tag := a.TagLength / 8
	if !decrypt {
		out := g.Seal(nil, a.IV, in, a.AdditionalData)
		return out[:len(in)+tag], nil
	}
	if len(in) < tag {
		return nil, operation()
	}
	if tag == g.Overhead() {
		return g.Open(nil, a.IV, in, a.AdditionalData)
	}
	// Go's AEAD accepts full tags. Recreate the candidate plaintext with the
	// GCM keystream and authenticate its ciphertext before releasing any bytes.
	n := len(in) - tag
	stream := g.Seal(nil, a.IV, make([]byte, n), nil)
	plain := stream[:n]
	subtle.XORBytes(plain, plain, in[:n])
	full := g.Seal(nil, a.IV, plain, a.AdditionalData)
	if !hmac.Equal(full[n:n+tag], in[n:]) {
		return nil, operation()
	}
	return plain, nil
}
func Derive(use string, a Algorithm, k *Key, bits int) ([]byte, error) {
	if !k.allows(a.Name, use) {
		return nil, invalid()
	}
	if bits > MaxBytes*8 {
		return nil, operation()
	}
	switch a.Name {
	case "ECDH", "X25519":
		p := a.Public
		if p == nil || p.Type != "public" || p.Algorithm.Name != a.Name || p.Algorithm.NamedCurve != k.Algorithm.NamedCurve {
			return nil, invalid()
		}
		var priv *ecdh.PrivateKey
		var pub *ecdh.PublicKey
		if a.Name == "X25519" {
			priv = k.material.(*ecdh.PrivateKey)
			pub = p.material.(*ecdh.PublicKey)
		} else {
			var e error
			priv, e = k.material.(*ecdsa.PrivateKey).ECDH()
			if e != nil {
				return nil, operation()
			}
			pub, e = p.material.(*ecdsa.PublicKey).ECDH()
			if e != nil {
				return nil, operation()
			}
		}
		data, e := priv.ECDH(pub)
		if e != nil {
			return nil, operation()
		}
		if bits < 0 {
			return data, nil
		}
		if bits > len(data)*8 {
			return nil, operation()
		}
		data = data[:(bits+7)/8]
		if bits%8 != 0 {
			data[len(data)-1] &= 0xff << (8 - bits%8)
		}
		return data, nil
	case "HKDF", "PBKDF2":
		h := hash(a.Hash)
		if h == 0 {
			return nil, unsupported()
		}
		if bits < 0 || bits%8 != 0 {
			return nil, operation()
		}
		n := bits / 8
		if n == 0 && (a.Name == "HKDF" || a.Iterations > 0) {
			return []byte{}, nil
		}
		if a.Name == "HKDF" {
			return hkdf.Key(h.New, k.material.([]byte), a.Salt, string(a.Info), n)
		}
		// Cap the total PRF work, including salt processing for each output block.
		blocks := (n + h.Size() - 1) / h.Size()
		if a.Iterations < 1 || int64(blocks)*(int64(a.Iterations)+int64(len(a.Salt))/64) > 2_000_000 {
			return nil, operation()
		}
		return pbkdf2.Key(h.New, string(k.material.([]byte)), a.Salt, a.Iterations, n)
	}
	return nil, unsupported()
}
func DeriveKey(a Algorithm, k *Key, target Algorithm, ext bool, usages []string) (*Key, error) {
	bits, e := length(target)
	if target.Name == "HKDF" || target.Name == "PBKDF2" {
		bits, e = -1, nil
	}
	if e != nil {
		return nil, e
	}
	b, e := Derive("deriveKey", a, k, bits)
	if e != nil {
		return nil, e
	}
	return Import("raw", b, nil, target, ext, usages)
}
func Wrap(format string, key, wrapping *Key, a Algorithm) ([]byte, error) {
	if !wrapping.allows(a.Name, "wrapKey") {
		return nil, invalid()
	}
	v, e := Export(format, key)
	if e != nil {
		return nil, e
	}
	var data []byte
	if j, ok := v.(*JWK); ok {
		data, e = json.Marshal(j)
		if e != nil {
			return nil, e
		}
	} else {
		data = v.([]byte)
	}
	if len(data) > MaxBytes {
		return nil, operation()
	}
	return Crypt("wrapKey", a, wrapping, data)
}
func Unwrap(format string, data []byte, k *Key, a, target Algorithm, ext bool, uses []string) (*Key, error) {
	b, e := Crypt("unwrapKey", a, k, data)
	if e != nil {
		return nil, e
	}
	var j *JWK
	if format == "jwk" {
		j = &JWK{}
		if e = json.Unmarshal(b, j); e != nil {
			return nil, badData()
		}
	}
	return Import(format, b, j, target, ext, uses)
}

func validEdPoint(encoded []byte) bool {
	p, err := new(edwards25519.Point).SetBytes(encoded)
	return err == nil && bytes.Equal(p.Bytes(), encoded) && new(edwards25519.Point).MultByCofactor(p).Equal(edwards25519.NewIdentityPoint()) == 0
}
