// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	_ "embed"
	"sync"

	"github.com/grafana/sobek"
)

//go:embed streams.js
var streamSource string

// Programs are immutable. Each page runs the bootstrap in its own realm,
// before page code, with fresh prototypes, private state and promises.
var streamProgram = sync.OnceValue(func() *sobek.Program {
	ast, err := sobek.Parse("ntbrowser:streams", streamSource, sandboxParserOptions()...)
	if err != nil {
		panic(err)
	}
	program, err := sobek.CompileAST(ast, true)
	if err != nil {
		panic(err)
	}
	return program
})

func (s *Sandbox) installStreams() {
	v, err := s.vm.RunProgram(streamProgram())
	if err != nil {
		panic(err)
	}
	s.responseBody, _ = sobek.AssertFunction(v)
}
