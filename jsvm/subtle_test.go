// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
package jsvm

import (
	"testing"
	"time"
)

func TestWebCryptoSecureExposure(t *testing.T) {
	for _, tc := range []struct {
		url              string
		ancestor, secure bool
	}{
		{"https://example.test/", false, true}, {"http://example.test/", false, false}, {"https://example.test/", true, false},
		{"http://127.0.0.1:42", false, true}, {"http://[::1]/", false, true}, {"http://localhost.invalid/", false, false}, {"file:///tmp/sample.html", false, true},
	} {
		s, _ := eventSandbox(t, Config{Location: tc.url, InsecureAncestor: tc.ancestor})
		eventEval(t, s, `globalThis.security = [isSecureContext,typeof crypto.randomUUID==="function",typeof crypto.subtle==="object",typeof CryptoKey==="function"].every(v=>v===isSecureContext);assert(typeof crypto.getRandomValues==="function");`)
		if !s.vm.Get("security").ToBoolean() || s.vm.Get("isSecureContext").ToBoolean() != tc.secure {
			t.Fatal(tc)
		}
	}
}

func TestWebCryptoKeysAndVectors(t *testing.T) {
	s, _ := eventSandbox(t, Config{Location: "https://example.test", Slice: 3 * time.Second})
	eventEval(t, s, `
 const wc=crypto.subtle, utf=s=>new TextEncoder().encode(s);
 const hex=b=>Array.from(new Uint8Array(b),n=>n.toString(16).padStart(2,"0")).join("");
 const bytes=s=>Uint8Array.from(s.match(/../g),v=>parseInt(v,16));
 async function denied(name,fn){try{await fn()}catch(e){assert(e.name===name,e);return}throw Error("expected "+name)}
 async function run(){
   assert(hex(await wc.digest("SHA-256",utf("abc")))==="ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad");
   const k=await wc.importKey("raw",new Uint8Array(16),"AES-GCM",false,["encrypt"]);
   assert(k.algorithm===k.algorithm && k.usages===k.usages && k instanceof CryptoKey);
   const clone=structuredClone(k);
   assert(clone!==k && !clone.extractable);
   assert(hex(await wc.encrypt({name:"AES-GCM",iv:new Uint8Array(12)},clone,new Uint8Array()))==="58e2fccefa7e3061367f1d57a4e7455a");
   await denied("InvalidAccessError",()=>wc.exportKey("raw",clone));
   await denied("InvalidAccessError",()=>wc.decrypt({name:"AES-GCM",iv:new Uint8Array(12)},clone,new Uint8Array(16)));
   await denied("TypeError",()=>wc.exportKey("raw",Object.create(CryptoKey.prototype)));
   const pub=await wc.importKey("raw",bytes("d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a"),"Ed25519",false,["verify"]);
   const sig=bytes("e5564300c360ac729086e2cc806e828a84877f1eb8e5d974d873e065224901555fb8821590a33bacc61e39701cf9b46bd25bf5f0595bbe24655141438e7a100b");
   assert(await wc.verify("Ed25519",pub,sig,new Uint8Array()));sig[0]^=1;assert(!(await wc.verify("Ed25519",pub,sig,new Uint8Array())));
   const alice=await wc.generateKey("X25519",true,["deriveBits"]), bob=await wc.generateKey("X25519",true,["deriveBits"]);
   const shared=await wc.deriveBits({name:"X25519",public:bob.publicKey},alice.privateKey,256);
   assert(hex(shared)===hex(await wc.deriveBits({name:"X25519",public:alice.publicKey},bob.privateKey,256)));
   const p=await wc.importKey("raw",utf("password"),"PBKDF2",false,["deriveBits"]);
   assert(hex(await wc.deriveBits({name:"PBKDF2",hash:"SHA-1",salt:utf("salt"),iterations:1},p,160))==="0c60c80f961f0e71f3a9b524af6012062fe037a6");
   const ecAlg={name:"ECDSA",namedCurve:"P-256"};
   const ec=await wc.generateKey(ecAlg,true,["sign","verify"]);
   const ecRaw=new Uint8Array(await wc.exportKey("raw",ec.publicKey));
   assert(ecRaw.length===65 && ecRaw[0]===4);
   const ecCompressed=new Uint8Array(33);
   ecCompressed[0]=(ecRaw[64]&1)?3:2;
   ecCompressed.set(ecRaw.subarray(1,33),1);
   const ecFromRaw=await wc.importKey("raw",ecRaw,ecAlg,true,["verify"]);
   const ecFromComp=await wc.importKey("raw",ecCompressed,ecAlg,true,["verify"]);
   assert(hex(await wc.exportKey("raw",ecFromRaw))===hex(ecRaw));
   assert(hex(await wc.exportKey("raw",ecFromComp))===hex(ecRaw));
 }
 run().then(()=>globalThis.out="ok",e=>globalThis.out=String(e));
 `)
	if o := s.vm.Get("out"); o == nil || o.String() != "ok" {
		t.Fatal(o)
	}
}

func TestGlynxSeedCannotReplayCrypto(t *testing.T) {
	draw := func() string {
		s, _ := eventSandbox(t, Config{Location: "https://example.test/", Rand: RandomSource(42)})
		eventEval(t, s, `globalThis.out=Array.from(crypto.getRandomValues(new Uint8Array(32))).join(",")`)
		return s.vm.Get("out").String()
	}
	first, second := draw(), draw()
	if first == second {
		t.Fatal("Math.random seed reproduced cryptographic bytes")
	}
}
