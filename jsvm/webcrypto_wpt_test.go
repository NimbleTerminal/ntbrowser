// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
package jsvm

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestWebCryptoVectors runs upstream JavaScript fixtures against the same Goja
// bindings as the browser. WPT is an optional local checkout; CI's offline
// suite has its own known-answer and production-worker tests.
func TestWebCryptoVectors(t *testing.T) {
	root := os.Getenv("NTBROWSER_WEBCRYPTO_WPT")
	if root == "" {
		t.Skip("set NTBROWSER_WEBCRYPTO_WPT to a WPT WebCryptoAPI directory")
	}
	suites := []string{"getRandomValues.any.js", "randomUUID.https.any.js", "crypto_key_cached_slots.https.any.js", "export-key-error-order.https.any.js", "normalize-algorithm-name.https.any.js"}
	for _, dir := range []string{"digest", "encrypt_decrypt", "sign_verify", "generateKey", "import_export", "derive_bits_keys", "wrapKey_unwrapKey"} {
		paths, err := filepath.Glob(filepath.Join(root, dir, "*.any.js"))
		if err != nil || len(paths) == 0 {
			t.Fatalf("missing %s fixtures in %s", dir, root)
		}
		for _, p := range paths {
			suites = append(suites, filepath.Join(dir, filepath.Base(p)))
		}
	}
	meta := regexp.MustCompile(`(?m)^// META: script=([^\r\n]+)`)
	for _, suite := range suites {
		t.Run(suite, func(t *testing.T) {
			s, _ := eventSandbox(t, Config{Location: "https://wpt.test/", Slice: 30 * time.Second, HeapBudget: 1 << 30})
			read := func(path string) string {
				t.Helper()
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			eval := func(name, source string) {
				t.Helper()
				if err := s.Eval(name, source); err != nil {
					t.Fatal(err)
				}
			}
			eval("harness", read("testdata/webcrypto-harness.js"))
			path := filepath.Join(root, suite)
			source := read(path)
			for _, m := range meta.FindAllStringSubmatch(source, -1) {
				if m[1] == "/common/subset-tests.js" {
					continue
				} // all shards run together
				dep := filepath.Join(filepath.Dir(path), m[1])
				eval(m[1], read(dep))
			}
			eval(suite, source)
			n := 0
			for s.vm.Get("cryptoTests").ToObject(s.vm).Get("length").ToInteger() > 0 {
				eval("subtest", "runCryptoTest()")
				n++
				if verdict := s.vm.Get("cryptoVerdict").String(); verdict != "" {
					t.Fatal(strings.TrimSpace(verdict))
				}
			}
			if n == 0 {
				t.Fatal("fixture registered no subtests")
			}
			t.Logf("passed %d upstream cases", n)
		})
	}
}
