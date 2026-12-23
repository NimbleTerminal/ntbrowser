// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"strings"
	"testing"
)

func TestCompileModuleImportAttributes(t *testing.T) {
	for source, want := range map[string]string{
		`import d from "./a.json" with { type: "json" }`:               "json",
		"import './a.json'\nwith\n{'type':'json',}\n;let x = 1":        "json",
		`export * as d from "./\u0061.json" with {type:"json"}`:        "json",
		`import d from "./a.json" with {}`:                             "script",
		`import d from "./a.json" with { type: "css" }`:                "not supported",
		`import d from "./a.json" with { type: "json", type: "json" }`: "duplicate",
		`import d from "./a.json" with { , }`:                          "SyntaxError",
		`import d from "./a.json" with { type: "json" "x": "y" }`:      "SyntaxError",
		`import d from "./a.json"; with { type: "json" }`:              "SyntaxError",
		`import d from "./a.json"; "./a.json" with { type: "json" }`:   "SyntaxError",
		`import d from "./a.json" with {} with {}`:                     "SyntaxError",
		"const upfrom = 1; upfrom\n'./a.json'\nwith { type: 'json' }":  "SyntaxError",
		"const o = {}; o.from\n'./a.json'\nwith { type: 'json' }":      "SyntaxError",
		"const from = 1; from\n'./a.json'\nwith { type: 'json' }":      "SyntaxError",
		`import*as d from"./a.json"with{type:"json"}`:                  "json",
		`import"./a.json"with{type:"json"}`:                            "json",
		`export{default}from"./a.json"with{type:"json"}`:               "json",
	} {
		s, _, _ := formSandbox(t, ``)
		requested, err := s.CompileModule("https://example.test/m.mjs", "https://example.test/m.mjs", source)
		switch want {
		case "json", "script":
			if err != nil || len(requested) != 1 || requested[0] != "./a.json" {
				t.Errorf("%s: requested %q, %v", source, requested, err)
				break
			}
			key := s.ImportKey("https://example.test/m.mjs", "./a.json", "https://example.test/a.json")
			if url, isJSON := ModuleURL(key); url != "https://example.test/a.json" || isJSON != (want == "json") {
				t.Errorf("%s: import key %q", source, key)
			}
		default:
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error %v, want %q", source, err, want)
			}
		}
		s.Close()
	}
}

// Every clause costs a parse of the whole module, so a large one gets few.
func TestImportAttributesBoundParsing(t *testing.T) {
	const clause = "import {} from './a.json' with { type: 'json' };\n"
	for _, tc := range []struct {
		name          string
		size, clauses int
		want          bool
	}{
		{"many clauses", 0, maxImportAttributes, true},
		{"too many clauses", 0, maxImportAttributes + 1, false},
		{"large module", 1 << 19, 8, true},
		{"large module, many clauses", 1 << 19, 32, false},
	} {
		s, _, _ := formSandbox(t, ``)
		source := "/*" + strings.Repeat("x", tc.size) + "*/" + strings.Repeat(clause, tc.clauses)
		if _, err := s.CompileModule("https://example.test/m.mjs", "https://example.test/m.mjs", source); (err == nil) != tc.want {
			t.Errorf("%s: %v, want compiled %v", tc.name, err, tc.want)
		}
		s.Close()
	}
}
