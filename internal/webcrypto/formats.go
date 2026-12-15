// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
package webcrypto

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"slices"
	"strconv"
	"strings"

	jose "github.com/go-jose/go-jose/v4"
)

type JWK struct {
	Kty string   `json:"kty"`
	Alg string   `json:"alg,omitempty"`
	Use string   `json:"use,omitempty"`
	Ops []string `json:"key_ops"`
	Ext *bool    `json:"ext,omitempty"`
	K   string   `json:"k,omitempty"`
	Crv string   `json:"crv,omitempty"`
	X   string   `json:"x,omitempty"`
	Y   string   `json:"y,omitempty"`
	D   string   `json:"d,omitempty"`
	N   string   `json:"n,omitempty"`
	E   string   `json:"e,omitempty"`
	P   string   `json:"p,omitempty"`
	Q   string   `json:"q,omitempty"`
	DP  string   `json:"dp,omitempty"`
	DQ  string   `json:"dq,omitempty"`
	QI  string   `json:"qi,omitempty"`
}

func joseName(a Algorithm) string {
	sha := strings.TrimPrefix(a.Hash, "SHA-")
	switch a.Name {
	case "HMAC":
		return "HS" + sha
	case "AES-GCM", "AES-KW", "AES-CBC", "AES-CTR":
		return "A" + strconv.Itoa(a.Length) + strings.TrimPrefix(a.Name, "AES-")
	case "RSASSA-PKCS1-v1_5":
		return "RS" + sha
	case "RSA-PSS":
		return "PS" + sha
	case "RSA-OAEP":
		if sha == "1" {
			return "RSA-OAEP"
		}
		return "RSA-OAEP-" + sha
	case "Ed25519":
		return "Ed25519"
	case "ECDSA":
		switch a.NamedCurve {
		case "P-256":
			return "ES256"
		case "P-384":
			return "ES384"
		case "P-521":
			return "ES512"
		}
	}
	return ""
}

func importJWK(a Algorithm, j *JWK, ext bool, usages []string) (any, error) {
	if j == nil || j.Ext != nil && !*j.Ext && ext {
		return nil, badData()
	}
	for _, u := range usages {
		if j.Ops != nil && !slices.Contains(j.Ops, u) {
			return nil, badData()
		}
		use := "enc"
		if u == "sign" || u == "verify" {
			use = "sig"
		}
		if j.Use != "" && j.Use != use {
			return nil, badData()
		}
	}
	seen := map[string]bool{}
	for _, u := range j.Ops {
		if seen[u] {
			return nil, badData()
		}
		seen[u] = true
	}
	var material any
	switch j.Kty {
	case "oct":
		b, e := base64.RawURLEncoding.DecodeString(j.K)
		if e != nil {
			return nil, badData()
		}
		material = b
		if strings.HasPrefix(a.Name, "AES-") {
			a.Length = len(b) * 8
		}
	case "OKP":
		if j.Crv != a.Name {
			return nil, badData()
		}
		if a.Name == "X25519" {
			x, e := base64.RawURLEncoding.DecodeString(j.X)
			if e != nil {
				return nil, badData()
			}
			p, e := ecdh.X25519().NewPublicKey(x)
			if e != nil {
				return nil, badData()
			}
			material = p
			if j.D != "" {
				d, e := base64.RawURLEncoding.DecodeString(j.D)
				if e != nil {
					return nil, badData()
				}
				k, e := ecdh.X25519().NewPrivateKey(d)
				if e != nil || !bytes.Equal(k.PublicKey().Bytes(), x) {
					return nil, badData()
				}
				material = k
			}
		}
	case "RSA":
		if !isRSA(a.Name) || len(j.N) > 684 {
			return nil, badData()
		}
		for _, v := range []string{j.E, j.D, j.P, j.Q, j.DP, j.DQ, j.QI} {
			if len(v) > 684 {
				return nil, badData()
			}
		}
	case "EC":
		if j.Crv != a.NamedCurve {
			return nil, badData()
		}
	default:
		return nil, badData()
	}
	if a.Name != "ECDH" && a.Name != "X25519" && j.Alg != "" && j.Alg != joseName(a) && !(a.Name == "Ed25519" && j.Alg == "EdDSA") {
		return nil, badData()
	}
	if material == nil {
		raw, e := json.Marshal(j)
		if e != nil {
			return nil, badData()
		}
		var parsed jose.JSONWebKey
		if json.Unmarshal(raw, &parsed) != nil {
			return nil, badData()
		}
		material = parsed.Key
	}
	return material, nil
}

func Import(format string, data []byte, j *JWK, a Algorithm, ext bool, usages []string) (*Key, error) {
	var m any
	var err error
	switch format {
	case "jwk":
		m, err = importJWK(a, j, ext, usages)
	case "spki", "pkcs8":
		if len(data) > 8192 {
			return nil, badData()
		}
		if format == "spki" {
			m, err = x509.ParsePKIXPublicKey(data)
			if err != nil && (a.Name == "ECDSA" || a.Name == "ECDH") {
				m, err = compressedECSPKI(data, a.NamedCurve)
			}
		} else {
			if !boundedPKCS8(data) {
				return nil, badData()
			}
			m, err = x509.ParsePKCS8PrivateKey(data)
		}
	case "raw":
		switch a.Name {
		case "Ed25519":
			if len(data) != ed25519.PublicKeySize {
				return nil, badData()
			}
			m = ed25519.PublicKey(data)
		case "X25519":
			m, err = ecdh.X25519().NewPublicKey(data)
		case "ECDH", "ECDSA":
			c := curve(a.NamedCurve)
			if c == nil {
				return nil, unsupported()
			}
			m, err = ecdsa.ParseUncompressedPublicKey(c, data)
			if err != nil {
				m, err = parseCompressedECPublicKey(c, data)
			}
		default:
			m = data
		}
	default:
		return nil, unsupported()
	}
	if err != nil {
		return nil, badData()
	}
	kind := "public"
	switch k := m.(type) {
	case []byte:
		kind = "secret"
		switch a.Name {
		case "HMAC":
			if hash(a.Hash) == 0 {
				return nil, unsupported()
			}
			if len(k) == 0 {
				return nil, badData()
			}
			bits := len(k) * 8
			if a.Length < 0 {
				a.Length = bits
			}
			if a.Length <= bits-8 || a.Length > bits {
				return nil, badData()
			}
		case "HKDF", "PBKDF2":
			if ext {
				return nil, fail("SyntaxError", "derivation key must be non-extractable")
			}
			if format != "raw" {
				return nil, unsupported()
			}
		case "AES-GCM", "AES-CBC", "AES-KW", "AES-CTR":
			a.Length = len(k) * 8
			if _, e := length(a); e != nil {
				return nil, badData()
			}
		default:
			return nil, badData()
		}
	case *rsa.PrivateKey, *rsa.PublicKey:
		if !isRSA(a.Name) || hash(a.Hash) == 0 {
			return nil, badData()
		}
		var p *rsa.PublicKey
		if priv, ok := m.(*rsa.PrivateKey); ok {
			kind = "private"
			priv.Precompute() // immutable before sharing with workers
			p = &priv.PublicKey
		} else {
			p = m.(*rsa.PublicKey)
		}
		a.ModulusLength = p.N.BitLen()
		if a.ModulusLength > 4096 {
			return nil, badData()
		}
		a.PublicExponent = big.NewInt(int64(p.E)).Bytes()
	case *ecdsa.PrivateKey, *ecdsa.PublicKey:
		if a.Name != "ECDH" && a.Name != "ECDSA" {
			return nil, badData()
		}
		var c elliptic.Curve
		if priv, ok := m.(*ecdsa.PrivateKey); ok {
			kind = "private"
			c = priv.Curve
		} else {
			c = m.(*ecdsa.PublicKey).Curve
		}
		if c != curve(a.NamedCurve) {
			return nil, badData()
		}
	case ed25519.PrivateKey, ed25519.PublicKey:
		if a.Name != "Ed25519" {
			return nil, badData()
		}
		if _, ok := m.(ed25519.PrivateKey); ok {
			kind = "private"
		}
	case *ecdh.PrivateKey:
		if a.Name != "X25519" || k.Curve() != ecdh.X25519() {
			return nil, badData()
		}
		kind = "private"
	case *ecdh.PublicKey:
		if a.Name != "X25519" || k.Curve() != ecdh.X25519() {
			return nil, badData()
		}
	default:
		return nil, badData()
	}
	return key(a, kind, m, ext, usages)
}

func Export(format string, k *Key) (any, error) {
	if k.Algorithm.Name == "HKDF" || k.Algorithm.Name == "PBKDF2" {
		return nil, unsupported()
	}
	if !k.Extractable {
		return nil, invalid()
	}
	switch format {
	case "raw":
		switch m := k.material.(type) {
		case []byte:
			return bytes.Clone(m), nil
		case ed25519.PublicKey:
			return bytes.Clone(m), nil
		case *ecdh.PublicKey:
			return m.Bytes(), nil
		case *ecdsa.PublicKey:
			b, e := m.Bytes()
			if e != nil {
				return nil, operation()
			}
			return b, nil
		}
	case "spki":
		if k.Type == "public" {
			return x509.MarshalPKIXPublicKey(k.material)
		}
	case "pkcs8":
		if k.Type == "private" {
			return x509.MarshalPKCS8PrivateKey(k.material)
		}
	case "jwk":
		var j JWK
		switch m := k.material.(type) {
		case *ecdh.PrivateKey:
			j.Kty, j.Crv, j.X, j.D = "OKP", "X25519", base64.RawURLEncoding.EncodeToString(m.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(m.Bytes())
		case *ecdh.PublicKey:
			j.Kty, j.Crv, j.X = "OKP", "X25519", base64.RawURLEncoding.EncodeToString(m.Bytes())
		default:
			raw, e := json.Marshal(jose.JSONWebKey{Key: k.material})
			if e != nil || json.Unmarshal(raw, &j) != nil {
				return nil, operation()
			}
		}
		j.Ext = &k.Extractable
		j.Ops = append([]string{}, k.Usages...)
		j.Alg = joseName(k.Algorithm)
		return &j, nil
	default:
		return nil, unsupported()
	}
	return nil, invalid()
}

// crypto/x509 handles uncompressed points. For compressed points check the
// complete algorithm identifier against the canonical SPKI for the decoded key.
func compressedECSPKI(data []byte, name string) (*ecdsa.PublicKey, error) {
	type spki struct {
		Algorithm pkix.AlgorithmIdentifier
		Public    asn1.BitString
	}
	var in, canonical spki
	rest, e := asn1.Unmarshal(data, &in)
	c := curve(name)
	if e != nil || len(rest) != 0 || c == nil || in.Public.BitLength != 8*len(in.Public.Bytes) {
		return nil, badData()
	}
	pub, e := parseCompressedECPublicKey(c, in.Public.Bytes)
	if e != nil {
		return nil, badData()
	}
	der, e := x509.MarshalPKIXPublicKey(pub)
	if e != nil {
		return nil, badData()
	}
	if _, e = asn1.Unmarshal(der, &canonical); e != nil {
		return nil, badData()
	}
	canonical.Public = in.Public
	expected, e := asn1.Marshal(canonical)
	if e != nil || !bytes.Equal(expected, data) {
		return nil, badData()
	}
	return pub, nil
}

func parseCompressedECPublicKey(c elliptic.Curve, data []byte) (*ecdsa.PublicKey, error) {
	x, y := elliptic.UnmarshalCompressed(c, data)
	if x == nil {
		return nil, badData()
	}
	n := (c.Params().BitSize + 7) / 8
	if x.Sign() < 0 || y.Sign() < 0 || len(x.Bytes()) > n || len(y.Bytes()) > n {
		return nil, badData()
	}
	raw := make([]byte, 1+2*n)
	raw[0] = 4
	x.FillBytes(raw[1 : 1+n])
	y.FillBytes(raw[1+n:])
	return ecdsa.ParseUncompressedPublicKey(c, raw)
}

// Check RSA integer sizes before x509 validates the private key. This keeps
// native arithmetic within the modulus budget even for an invalid input.
func boundedPKCS8(data []byte) bool {
	var outer struct {
		Version   int
		Algorithm pkix.AlgorithmIdentifier
		Private   []byte
	}
	rest, err := asn1.Unmarshal(data, &outer)
	if err != nil || len(rest) != 0 {
		return false
	}
	if !outer.Algorithm.Algorithm.Equal(asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 1}) {
		return true
	}
	var seq asn1.RawValue
	rest, err = asn1.Unmarshal(outer.Private, &seq)
	if err != nil || len(rest) != 0 || seq.Tag != asn1.TagSequence || !seq.IsCompound {
		return false
	}
	var version int
	fields, err := asn1.Unmarshal(seq.Bytes, &version)
	if err != nil || version != 0 {
		return false
	} // two-prime RSA
	for i := 0; i < 8; i++ {
		var integer asn1.RawValue
		fields, err = asn1.Unmarshal(fields, &integer)
		if err != nil || integer.Class != asn1.ClassUniversal || integer.Tag != asn1.TagInteger || len(integer.Bytes) > 513 {
			return false
		}
	}
	return len(fields) == 0
}
