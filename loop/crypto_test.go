// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
package loop

import "testing"

func TestWebCryptoWorkerCompletion(t *testing.T) {
	l, sink, f := scriptTestLoop(t, externalProfile, "https://example.test")
	l.LoadPage(`<script>
 const b=new Uint8Array([97,98,99]);
 const ops=Array.from({length:10},()=>crypto.subtle.digest("SHA-256",b));
 b.fill(0);
 Promise.all(ops).then(values=>{
 if(values.every(v=>new Uint8Array(v)[0]===186))console.log("digest-complete");
 });
 </script>`, "https://example.test/", f)
	waitLog(t, sink, "digest-complete")
}
