// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/grafana/sobek"
	sobekast "github.com/grafana/sobek/ast"
)

// Each clause costs a parse of the module, outside the script time slice.
const (
	maxImportAttributes = 64      // clauses in one module
	maxAttributeParsing = 8 << 20 // source bytes parsed for them
)

// jsonModulePrefix marks the module-map key of a JSON module. A URL never
// starts with a NUL, so a page cannot spell one as a specifier.
const jsonModulePrefix = "\x00json\x00"

// jsonModuleSource is the whole body of a JSON module. Its value comes from
// the host's import.meta hook, which no page code in the module can reach.
const jsonModuleSource = "export default import.meta.value;"

// ModuleURL splits a module-map key into the URL to fetch and whether the
// module was imported as JSON.
func ModuleURL(key string) (url string, isJSON bool) {
	return strings.CutPrefix(key, jsonModulePrefix)
}

// ModuleKeyFor returns the module-map key for url when it is of the same type
// as key (a redirected fetch keeps its type).
func ModuleKeyFor(key, url string) string {
	if strings.HasPrefix(key, jsonModulePrefix) {
		return jsonModulePrefix + url
	}
	return url
}

// ImportKey returns the module-map key for the module that parentKey imports
// as specifier, which resolved to url.
func (s *Sandbox) ImportKey(parentKey, specifier, url string) string {
	if cm := s.modules[parentKey]; cm != nil && cm.jsonImports[specifier] {
		return jsonModulePrefix + url
	}
	return url
}

// parseModuleSource parses a module whose static imports may carry import
// attributes, which Sobek's parser does not know. The parser itself says where
// a clause is: `with {` is an error everywhere else, and it never reports one
// inside a string, comment, template or regular expression. Each clause is
// replaced by blanks, so reported positions stay right.
func (s *Sandbox) parseModuleSource(name, source string) (*sobek.SourceTextModuleRecord, map[string]bool, error) {
	var jsonImports map[string]bool
	var firstErr error
	blanked := map[int]string{} // by where the specifier stands
	for n := 0; ; n++ {
		record, err := s.parseModuleSafe(name, source)
		var syntax *sobek.CompilerSyntaxError
		if err == nil {
			// Whatever was blanked must have belonged to an import.
			for _, specifier := range blanked {
				if !slices.Contains(record.RequestedModules(), specifier) {
					return nil, nil, firstErr
				}
			}
			return record, jsonImports, nil
		}
		if !errors.As(err, &syntax) {
			return nil, nil, err
		}
		if firstErr == nil {
			firstErr = err
		}
		clause, ok := findImportAttributes(source, syntax.Offset)
		if _, repeated := blanked[clause.literal]; !ok || repeated {
			return nil, nil, err
		}
		blanked[clause.literal] = clause.specifier
		if n >= maxImportAttributes || (n+1)*len(source) > maxAttributeParsing {
			return nil, nil, fmt.Errorf("ntbrowser/jsvm: module %s has too many import attribute clauses for its size", name)
		}
		isJSON, err := importType(clause.attributes)
		if err != nil {
			return nil, nil, fmt.Errorf("%w (module %s, importing %q)", err, name, clause.specifier)
		}
		if isJSON {
			if jsonImports == nil {
				jsonImports = map[string]bool{}
			}
			jsonImports[clause.specifier] = true
		}
		source = source[:clause.start] + blank(source[clause.start:clause.end]) + source[clause.end:]
	}
}

type attributeClause struct {
	start, end int // the clause, from "with" to after "}"
	literal    int // where the specifier before it starts
	specifier  string
	attributes [][2]string // key and value pairs
}

const jsSpace = " \t\r\n"

// findImportAttributes reads the clause at a parse error's offset, which is at
// `with` or, where a statement could start, at the brace after it.
func findImportAttributes(source string, offset int) (clause attributeClause, ok bool) {
	if offset < 0 || offset >= len(source) {
		return clause, false
	}
	clause.start = offset
	if source[offset] == '{' {
		clause.start = len(strings.TrimRight(source[:offset], jsSpace)) - len("with")
	}
	if clause.start < 0 {
		return clause, false
	}
	literal, at, ok := specifierBefore(source[:clause.start])
	if !ok {
		return clause, false
	}
	clause.literal = at
	if clause.specifier, ok = stringLiteral(literal); !ok {
		return clause, false
	}
	rest, ok := strings.CutPrefix(source[clause.start:], "with")
	if !ok {
		return clause, false
	}
	if clause.attributes, rest, ok = readAttributes(rest); !ok {
		return clause, false
	}
	clause.end = len(source) - len(rest)
	return clause, true
}

// specifierBefore returns the string literal that ends source, and where it
// starts, when the word `from` or `import` stands before it.
func specifierBefore(source string) (literal string, at int, ok bool) {
	source = strings.TrimRight(source, jsSpace)
	if source == "" {
		return "", 0, false
	}
	quote := source[len(source)-1]
	if quote != '"' && quote != '\'' {
		return "", 0, false
	}
	for i := len(source) - 2; i >= 0 && source[i] != '\n' && len(source)-i <= maxModuleSpecifier+2; i-- {
		if source[i] != quote {
			continue
		}
		escapes := 0
		for i-escapes > 0 && source[i-escapes-1] == '\\' {
			escapes++
		}
		if escapes%2 == 1 {
			continue
		}
		before := strings.TrimRight(source[:i], jsSpace)
		word := before[strings.LastIndexFunc(before, func(r rune) bool { return r != '.' && !nameRune(r) })+1:]
		return source[i:], i, word == "from" || word == "import"
	}
	return "", 0, false
}

// readAttributes reads `{ key: "value", ... }` and returns what follows it.
func readAttributes(text string) (pairs [][2]string, rest string, ok bool) {
	next := func(prefix string) bool {
		trimmed, found := strings.CutPrefix(strings.TrimLeft(text, jsSpace), prefix)
		if found {
			text = trimmed
		}
		return found
	}
	if !next("{") {
		return nil, "", false
	}
	for !next("}") {
		key, after, ok := readQuoted(text)
		if !ok {
			key, after, ok = readName(text)
		}
		if !ok {
			return nil, "", false
		}
		if text = after; !next(":") {
			return nil, "", false
		}
		value, after, ok := readQuoted(text)
		if !ok {
			return nil, "", false
		}
		text = after
		pairs = append(pairs, [2]string{key, value})
		if !next(",") && !strings.HasPrefix(strings.TrimLeft(text, jsSpace), "}") {
			return nil, "", false
		}
	}
	return pairs, text, true
}

func readQuoted(text string) (value, rest string, ok bool) {
	text = strings.TrimLeft(text, jsSpace)
	if text == "" || text[0] != '"' && text[0] != '\'' {
		return "", "", false
	}
	value, rest, ok = strings.Cut(text[1:], text[:1])
	return value, rest, ok && !strings.ContainsAny(value, "\\\n")
}

func readName(text string) (name, rest string, ok bool) {
	text = strings.TrimLeft(text, jsSpace)
	end := strings.IndexFunc(text, func(r rune) bool { return !nameRune(r) })
	if end <= 0 || text[0] >= '0' && text[0] <= '9' {
		return "", "", false
	}
	return text[:end], text[end:], true
}

func nameRune(r rune) bool {
	return r == '_' || r == '$' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
}

// stringLiteral decodes a JavaScript string literal.
func stringLiteral(literal string) (string, bool) {
	if !strings.Contains(literal, `\`) {
		return literal[1 : len(literal)-1], true
	}
	program, err := sobek.Parse("ntbrowser:specifier", "("+literal+")", sandboxParserOptions()...)
	if err != nil || len(program.Body) != 1 {
		return "", false
	}
	statement, ok := program.Body[0].(*sobekast.ExpressionStatement)
	if !ok {
		return "", false
	}
	value, ok := statement.Expression.(*sobekast.StringLiteral)
	if !ok {
		return "", false
	}
	return value.Value.String(), true
}

// importType accepts no attributes, or type "json" alone.
func importType(attributes [][2]string) (isJSON bool, err error) {
	for _, attribute := range attributes {
		key, value := attribute[0], attribute[1]
		switch {
		case key != "type":
			return false, fmt.Errorf("SyntaxError: import attribute %q is not supported", key)
		case isJSON:
			return false, errors.New("SyntaxError: duplicate import attribute \"type\"")
		case value != "json":
			return false, fmt.Errorf("TypeError: import attribute type %q is not supported", value)
		}
		isJSON = true
	}
	return isJSON, nil
}

func blank(text string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' {
			return r
		}
		return ' '
	}, text)
}

// compileJSONModule makes the record of a JSON module: one default export
// with the parsed value.
func (s *Sandbox) compileJSONModule(url, text string) (*sobek.SourceTextModuleRecord, error) {
	text = strings.TrimPrefix(text, "\ufeff")
	if !json.Valid([]byte(text)) {
		return nil, fmt.Errorf("SyntaxError: %s is not valid JSON", url)
	}
	record, err := s.parseModuleSafe(url, jsonModuleSource)
	if err != nil {
		return nil, err
	}
	if s.jsonTexts == nil {
		s.jsonTexts = map[sobek.ModuleRecord]string{}
	}
	s.jsonTexts[record] = text
	return record, nil
}

// jsonModuleValue parses a JSON module's text with the engine's own
// JSON.parse, taken before page code could replace it.
func (s *Sandbox) jsonModuleValue(m sobek.ModuleRecord) (sobek.Value, bool) {
	text, ok := s.jsonTexts[m]
	if !ok {
		return nil, false
	}
	delete(s.jsonTexts, m) // evaluated once; the page holds the value now
	value, err := s.jsonParse(sobek.Undefined(), s.vm.ToValue(text))
	if err != nil {
		panic(err)
	}
	return value, true
}
