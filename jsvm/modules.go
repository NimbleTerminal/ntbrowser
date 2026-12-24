// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package jsvm

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"

	"github.com/grafana/sobek"
	weburl "github.com/nlnwa/whatwg-url/url"
)

const (
	MaxModules          = 512
	MaxImportMapBytes   = 64 << 10
	MaxImportMapEntries = 512
	maxModuleSpecifier  = 2048
)

// DynamicImportRequest asks the host to fetch and compile the module graph
// rooted at URL (already resolved against Referrer) for a dynamic import()
// call, then complete it on the VM goroutine through CompleteDynamicImport.
type DynamicImportRequest struct {
	ID       uint64
	Referrer string
	URL      string
}

type dynamicImportState struct {
	referrer  any
	specifier sobek.Value
	pcap      any
}

type compiledModule struct {
	key     string
	url     string
	record  *sobek.SourceTextModuleRecord
	deps    []string
	linked  bool
	linkErr error
	evalErr error
	// jsonImports holds the specifiers imported with { type: "json" }.
	jsonImports map[string]bool
}

type importMap struct {
	imports map[string]string // normalized key -> resolved URL ("" = blocked/invalid address)
	scopes  []scopedMap       // kept sorted by scope prefix length descending
	entries int
}

type scopedMap struct {
	prefix   string
	mappings map[string]string
}

// moduleNoopProgram is immutable empty bytecode used to drain Sobek's Promise
// job queue under the watchdog after FinishLoadingImportModule.
var moduleNoopProgram = sync.OnceValue(func() *sobek.Program {
	ast, err := sobek.Parse("ntbrowser:noop", "", sandboxParserOptions()...)
	if err != nil {
		panic(err)
	}
	prg, err := sobek.CompileAST(ast, false)
	if err != nil {
		panic(err)
	}
	return prg
})

// moduleFields groups ES module and import-map state on Sandbox so Close
// releases every reference in one assignment.
type moduleFields struct {
	importMap       *importMap
	moduleMapLocked bool
	modules         map[string]*compiledModule
	moduleFailures  map[string]error
	moduleURLs      map[sobek.ModuleRecord]string
	moduleEdges     map[sobek.ModuleRecord]map[string]sobek.ModuleRecord
	programURLs     map[*sobek.Program]string
	pendingImports  map[uint64]dynamicImportState
	nextImportID    uint64
	promiseThen     sobek.Callable
	jsonTexts       map[sobek.ModuleRecord]string // JSON modules not yet evaluated
}

func (s *Sandbox) installModules() {
	vm := s.vm
	promiseProto := s.promiseCtor.Get("prototype").ToObject(vm)
	s.promiseThen, _ = sobek.AssertFunction(promiseProto.Get("then"))

	vm.SetGetImportMetaProperties(func(m sobek.ModuleRecord) []sobek.MetaProperty {
		if value, ok := s.jsonModuleValue(m); ok {
			return []sobek.MetaProperty{{Key: "value", Value: value}}
		}
		return []sobek.MetaProperty{
			{Key: "url", Value: vm.ToValue(s.moduleURLs[m])},
		}
	})
	vm.SetFinalImportMeta(func(meta *sobek.Object, m sobek.ModuleRecord) {
		base := s.moduleURLs[m]
		_ = meta.Set("resolve", vm.ToValue(func(call sobek.FunctionCall) sobek.Value {
			if len(call.Arguments) == 0 {
				panic(vm.NewTypeError("import.meta.resolve requires a specifier"))
			}
			resolved, err := s.ResolveModuleSpecifier(call.Argument(0).String(), base)
			if err != nil {
				panic(jsError(vm, err))
			}
			return vm.ToValue(resolved)
		}))
	})
	vm.SetImportModuleDynamically(s.importModuleDynamically)
}

// scriptBaseURL strips internal synthetic inline fragments (#inline-0,
// #dynamic-inline) while keeping real HTTP(S) base URLs for relative imports.
func scriptBaseURL(name, fallback string) string {
	if name == "" {
		return fallback
	}
	if u, err := weburl.Parse(name); err == nil {
		switch u.Scheme() {
		case "http", "https", "file":
			u.SetHash("")
			return u.Href(false)
		}
	}
	if base, _, ok := strings.Cut(name, "#"); ok && base != "" {
		if u, err := weburl.Parse(base); err == nil {
			return u.Href(false)
		}
	}
	return fallback
}

func (s *Sandbox) activeImporterBaseURL(referrer any) string {
	if m, ok := referrer.(sobek.ModuleRecord); ok {
		if u := s.moduleURLs[m]; u != "" {
			return u
		}
	}
	if p, ok := referrer.(*sobek.Program); ok {
		if u := s.programURLs[p]; u != "" {
			return u
		}
	}
	for _, frame := range s.vm.CaptureCallStack(0, nil) {
		if src := frame.SrcName(); src != "" && !strings.HasPrefix(src, "ntbrowser:") {
			if u := scriptBaseURL(src, ""); u != "" {
				return u
			}
		}
	}
	return scriptBaseURL(s.cfg.Location, s.cfg.Location)
}

// AddImportMap parses and merges a <script type="importmap"> JSON payload
// against baseURL. Import maps are pure local specifier-to-URL mappings;
// every resulting URL still passes through the host's script network gates.
func (s *Sandbox) AddImportMap(rawJSON, baseURL string) error {
	if s.disabled {
		return ErrDisabled
	}
	if s.moduleMapLocked {
		return errors.New("import map rejected: module resolution has already started")
	}
	if len(rawJSON) > MaxImportMapBytes {
		return fmt.Errorf("import map exceeds %d bytes", MaxImportMapBytes)
	}
	if baseURL == "" {
		baseURL = s.cfg.Location
	}
	var raw any
	dec := json.NewDecoder(strings.NewReader(rawJSON))
	if err := dec.Decode(&raw); err != nil {
		return fmt.Errorf("SyntaxError: invalid import map JSON: %w", err)
	}
	var extra any
	if dec.Decode(&extra) == nil {
		return errors.New("SyntaxError: invalid import map JSON: trailing data")
	}
	top, ok := raw.(map[string]any)
	if !ok {
		return errors.New("TypeError: import map root must be a JSON object")
	}
	if s.importMap == nil {
		s.importMap = &importMap{imports: map[string]string{}}
	}
	if impVal, exists := top["imports"]; exists {
		impObj, ok := impVal.(map[string]any)
		if !ok {
			return errors.New("TypeError: import map \"imports\" must be a JSON object")
		}
		if err := s.mergeSpecifierMap(s.importMap.imports, impObj, baseURL); err != nil {
			return err
		}
	}
	if scopesVal, exists := top["scopes"]; exists {
		scopesObj, ok := scopesVal.(map[string]any)
		if !ok {
			return errors.New("TypeError: import map \"scopes\" must be a JSON object")
		}
		for scopeKey, scopeVal := range scopesObj {
			scopeMapObj, ok := scopeVal.(map[string]any)
			if !ok {
				return fmt.Errorf("TypeError: import map scope %q must be a JSON object", scopeKey)
			}
			scopeURL, err := parseURLRef(baseURL, scopeKey)
			if err != nil {
				s.host.Log("warn", fmt.Sprintf("import map scope %q ignored: invalid URL", scopeKey))
				continue
			}
			prefix := scopeURL.Href(false)
			var target map[string]string
			for i := range s.importMap.scopes {
				if s.importMap.scopes[i].prefix == prefix {
					target = s.importMap.scopes[i].mappings
					break
				}
			}
			if target == nil {
				target = map[string]string{}
				s.importMap.scopes = append(s.importMap.scopes, scopedMap{prefix: prefix, mappings: target})
			}
			if err := s.mergeSpecifierMap(target, scopeMapObj, baseURL); err != nil {
				return err
			}
		}
		sort.Slice(s.importMap.scopes, func(i, j int) bool {
			return len(s.importMap.scopes[i].prefix) > len(s.importMap.scopes[j].prefix)
		})
	}
	return nil
}

func (s *Sandbox) mergeSpecifierMap(dst map[string]string, src map[string]any, baseURL string) error {
	for rawKey, rawTarget := range src {
		if rawKey == "" {
			continue
		}
		if s.importMap.entries >= MaxImportMapEntries {
			return fmt.Errorf("import map exceeds %d entries", MaxImportMapEntries)
		}
		key := normalizeSpecifierKey(rawKey, baseURL)
		if _, exists := dst[key]; exists {
			continue // earlier import map definitions take precedence per HTML spec
		}
		s.importMap.entries++
		if rawTarget == nil {
			dst[key] = ""
			continue
		}
		targetStr, ok := rawTarget.(string)
		if !ok {
			dst[key] = ""
			continue
		}
		u, err := parseURLLikeSpecifier(targetStr, baseURL)
		if err != nil {
			dst[key] = ""
			continue
		}
		resolved := u.Href(false)
		if strings.HasSuffix(key, "/") && !strings.HasSuffix(resolved, "/") {
			dst[key] = ""
			continue
		}
		dst[key] = resolved
	}
	return nil
}

func parseURLRef(baseURL, input string) (*weburl.Url, error) {
	if baseURL != "" {
		return weburl.ParseRef(baseURL, input)
	}
	return weburl.Parse(input)
}

func isRelativePrefix(spec string) bool {
	return strings.HasPrefix(spec, "/") || strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../")
}

func parseURLLikeSpecifier(spec, baseURL string) (*weburl.Url, error) {
	if isRelativePrefix(spec) {
		if baseURL == "" {
			return nil, errors.New("missing base URL for relative module specifier")
		}
		return weburl.ParseRef(baseURL, spec)
	}
	return weburl.Parse(spec)
}

func normalizeSpecifierKey(key, baseURL string) string {
	if u, err := parseURLLikeSpecifier(key, baseURL); err == nil {
		return u.Href(false)
	}
	return key
}

// ResolveScriptURL resolves a <script src> attribute against baseURL using the
// WHATWG URL parser so <script type="module" src="a.mjs"> and `import "./a.mjs"`
// share the exact same canonical module-map key.
func (s *Sandbox) ResolveScriptURL(rawSrc, baseURL string) (string, error) {
	s.moduleMapLocked = true
	trimmed := strings.Trim(rawSrc, " \t\n\r\f")
	if trimmed == "" {
		return "", errors.New("empty script src")
	}
	if len(trimmed) > maxModuleSpecifier {
		return "", errors.New("script URL too long")
	}
	if baseURL == "" {
		baseURL = scriptBaseURL(s.cfg.Location, s.cfg.Location)
	}
	u, err := parseURLRef(baseURL, trimmed)
	if err != nil {
		return "", err
	}
	return u.Href(false), nil
}

// ResolveModuleSpecifier resolves an untrusted module specifier against
// baseURL using the document's import map (if any) and WHATWG URL rules.
func (s *Sandbox) ResolveModuleSpecifier(specifier, baseURL string) (string, error) {
	s.moduleMapLocked = true
	if specifier == "" {
		return "", errors.New("module specifier must not be empty")
	}
	if len(specifier) > maxModuleSpecifier {
		return "", errors.New("module specifier too long")
	}
	if baseURL == "" {
		baseURL = scriptBaseURL(s.cfg.Location, s.cfg.Location)
	}
	asURL, urlErr := parseURLLikeSpecifier(specifier, baseURL)
	normalized := specifier
	if urlErr == nil && asURL != nil {
		normalized = asURL.Href(false)
	}

	if s.importMap != nil {
		for _, sc := range s.importMap.scopes {
			if baseURL == sc.prefix || (strings.HasSuffix(sc.prefix, "/") && strings.HasPrefix(baseURL, sc.prefix)) {
				if resolved, matched, err := resolveInSpecifierMap(sc.mappings, normalized, asURL != nil); matched {
					return resolved, err
				}
			}
		}
		if resolved, matched, err := resolveInSpecifierMap(s.importMap.imports, normalized, asURL != nil); matched {
			return resolved, err
		}
	}

	if urlErr == nil && asURL != nil {
		return normalized, nil
	}
	return "", fmt.Errorf("failed to resolve module specifier %q: relative references must start with \"/\", \"./\", or \"../\"", specifier)
}

func resolveInSpecifierMap(m map[string]string, normalized string, isURL bool) (string, bool, error) {
	if target, ok := m[normalized]; ok {
		if target == "" {
			return "", true, fmt.Errorf("module specifier %q was blocked by a null import-map entry", normalized)
		}
		return target, true, nil
	}
	var bestKey, bestTarget string
	for k, target := range m {
		if strings.HasSuffix(k, "/") && strings.HasPrefix(normalized, k) && len(k) > len(bestKey) {
			bestKey, bestTarget = k, target
		}
	}
	if bestKey != "" {
		if bestTarget == "" {
			return "", true, fmt.Errorf("module specifier %q was blocked by a null import-map prefix", normalized)
		}
		after := normalized[len(bestKey):]
		u, err := weburl.ParseRef(bestTarget, after)
		if err != nil {
			return "", true, fmt.Errorf("module specifier %q failed prefix resolution", normalized)
		}
		resolved := u.Href(false)
		if !strings.HasPrefix(resolved, bestTarget) {
			return "", true, fmt.Errorf("module specifier %q backtracked above import-map prefix %q", normalized, bestKey)
		}
		return resolved, true, nil
	}
	_ = isURL
	return "", false, nil
}

// HasModule reports whether key is already compiled or marked failed in this
// page's module map, returning its static RequestedModules when compiled.
func (s *Sandbox) HasModule(key string) (requested []string, moduleURL string, ok bool, failed error) {
	if err, bad := s.moduleFailures[key]; bad {
		return nil, "", false, err
	}
	if cm, exists := s.modules[key]; exists {
		return append([]string(nil), cm.record.RequestedModules()...), cm.url, true, nil
	}
	return nil, "", false, nil
}

// RecordModuleFailure negatively caches a failed module URL in the page's
// module map so subsequent imports fail deterministically without re-fetching.
func (s *Sandbox) RecordModuleFailure(key string, err error) {
	if s.disabled || err == nil || len(s.moduleFailures) >= MaxModules {
		return
	}
	if s.moduleFailures == nil {
		s.moduleFailures = map[string]error{}
	}
	if _, exists := s.moduleFailures[key]; !exists {
		s.moduleFailures[key] = err
	}
}

// AliasModule points aliasKey at an already-compiled targetKey (used when an
// HTTP module fetch redirects to a canonical URL).
func (s *Sandbox) AliasModule(aliasKey, targetKey string) {
	if s.disabled || aliasKey == targetKey {
		return
	}
	if cm, ok := s.modules[targetKey]; ok && len(s.modules) < MaxModules {
		s.modules[aliasKey] = cm
	}
}

// CompileModule parses an ES module under the sandbox's disabled-source-map
// options and stores it under key with canonical base/meta URL moduleURL.
func (s *Sandbox) CompileModule(key, moduleURL, source string) (requested []string, err error) {
	if s.disabled {
		return nil, ErrDisabled
	}
	s.moduleMapLocked = true
	if fail, bad := s.moduleFailures[key]; bad {
		return nil, fail
	}
	if cm, exists := s.modules[key]; exists {
		return append([]string(nil), cm.record.RequestedModules()...), nil
	}
	if len(source) > maxScriptBytes {
		err = fmt.Errorf("ntbrowser/jsvm: module %s over %d bytes", moduleURL, maxScriptBytes)
		s.RecordModuleFailure(key, err)
		return nil, err
	}
	if len(s.modules) >= MaxModules {
		return nil, fmt.Errorf("ntbrowser/jsvm: module limit (%d) exceeded", MaxModules)
	}
	displayName := moduleURL
	if strings.Contains(key, "#inline-module-") {
		displayName = key
	}
	var record *sobek.SourceTextModuleRecord
	var jsonImports map[string]bool
	var parseErr error
	if _, isJSON := ModuleURL(key); isJSON {
		record, parseErr = s.compileJSONModule(moduleURL, source)
	} else {
		record, jsonImports, parseErr = s.parseModuleSource(displayName, source)
	}
	if parseErr != nil {
		s.RecordModuleFailure(key, parseErr)
		return nil, parseErr
	}
	cm := &compiledModule{key: key, url: moduleURL, record: record, jsonImports: jsonImports}
	if s.modules == nil {
		s.modules = map[string]*compiledModule{}
		s.moduleURLs = map[sobek.ModuleRecord]string{}
	}
	s.modules[key] = cm
	s.moduleURLs[record] = moduleURL
	return append([]string(nil), record.RequestedModules()...), nil
}

func (s *Sandbox) parseModuleSafe(name, source string) (rec *sobek.SourceTextModuleRecord, err error) {
	defer func() {
		if r := recover(); r != nil {
			msg := fmt.Sprint(r)
			if strings.Contains(msg, "not supported") {
				err = fmt.Errorf("%w: %s", ErrUnsupportedSyntax, strings.TrimSuffix(msg, "."))
			} else {
				err = fmt.Errorf("ntbrowser/jsvm: module parse error: %s", msg)
			}
			rec = nil
		}
	}()
	rec, err = sobek.ParseModule(name, source, s.resolveLinkedModule, sandboxParserOptions()...)
	if err != nil {
		return nil, classifyCompileError(err)
	}
	return rec, nil
}

// BindModuleImport wires a static import edge from parentKey's rawSpecifier to
// childKey before Link/Evaluate runs.
func (s *Sandbox) BindModuleImport(parentKey, rawSpecifier, childKey string) error {
	parent, ok := s.modules[parentKey]
	if !ok {
		return fmt.Errorf("unknown parent module %q", parentKey)
	}
	child, ok := s.modules[childKey]
	if !ok {
		return fmt.Errorf("unknown imported module %q", childKey)
	}
	if s.moduleEdges == nil {
		s.moduleEdges = map[sobek.ModuleRecord]map[string]sobek.ModuleRecord{}
	}
	edges := s.moduleEdges[parent.record]
	if edges == nil {
		edges = map[string]sobek.ModuleRecord{}
		s.moduleEdges[parent.record] = edges
	}
	edges[rawSpecifier] = child.record
	found := false
	for _, d := range parent.deps {
		if d == childKey {
			found = true
			break
		}
	}
	if !found {
		parent.deps = append(parent.deps, childKey)
	}
	return nil
}

func (s *Sandbox) resolveLinkedModule(referencing any, specifier string) (sobek.ModuleRecord, error) {
	if m, ok := referencing.(sobek.ModuleRecord); ok {
		if rec := s.moduleEdges[m][specifier]; rec != nil {
			return rec, nil
		}
	}
	if cm := s.modules[specifier]; cm != nil {
		return cm.record, nil
	}
	return nil, fmt.Errorf("unresolved module %q", specifier)
}

func (s *Sandbox) linkModule(cm *compiledModule) (err error) {
	if cm.linked {
		return cm.linkErr
	}
	defer func() {
		if r := recover(); r != nil {
			msg := fmt.Sprint(r)
			if strings.Contains(msg, "not supported") {
				err = fmt.Errorf("%w: %s", ErrUnsupportedSyntax, strings.TrimSuffix(msg, "."))
			} else {
				err = fmt.Errorf("ntbrowser/jsvm: module link error: %s", msg)
			}
			cm.linked = true
			cm.linkErr = err
		}
	}()
	err = cm.record.Link()
	cm.linked = true
	cm.linkErr = err
	return err
}

func (s *Sandbox) graphEvalError(key string, visited map[string]bool) error {
	cm := s.modules[key]
	if cm == nil || visited[key] {
		return nil
	}
	visited[key] = true
	if cm.evalErr != nil {
		return cm.evalErr
	}
	for _, dep := range cm.deps {
		if err := s.graphEvalError(dep, visited); err != nil {
			return err
		}
	}
	return nil
}

func (s *Sandbox) recordEvalError(root *compiledModule, err error) {
	if err == nil || root == nil {
		return
	}
	var ex *sobek.Exception
	if errors.As(err, &ex) {
		for _, frame := range ex.Stack() {
			if src := frame.SrcName(); src != "" {
				for _, cm := range s.modules {
					if _, isJSON := ModuleURL(cm.key); isJSON {
						continue // no code; a script module may share its URL
					}
					if cm.url == src || cm.key == src {
						if cm.evalErr == nil {
							cm.evalErr = err
						}
						return
					}
				}
			}
		}
	}
	if root.evalErr == nil {
		root.evalErr = err
	}
}

func (s *Sandbox) dropPendingRejection(p *sobek.Promise) {
	for i, r := range s.pendingRejections {
		if r.promise == p {
			copy(s.pendingRejections[i:], s.pendingRejections[i+1:])
			s.pendingRejections[len(s.pendingRejections)-1] = pendingRejection{}
			s.pendingRejections = s.pendingRejections[:len(s.pendingRejections)-1]
			return
		}
	}
}

func promiseError(p *sobek.Promise) error {
	res := p.Result()
	if res == nil {
		return errors.New("module evaluation rejected")
	}
	if exported := res.Export(); exported != nil {
		if err, ok := exported.(error); ok {
			return err
		}
	}
	return fmt.Errorf("ntbrowser/jsvm: uncaught %s", safeString(res))
}

func (s *Sandbox) formatAsyncModuleRejection(cm *compiledModule, val sobek.Value) error {
	if val != nil && val.ExportType() == reflect.TypeOf(&sobek.Exception{}) {
		ex := val.Export().(*sobek.Exception)
		s.recordEvalError(cm, ex)
		location := scriptLocation(ex.Stack())
		if name := excludedGlobal(ex.Value()); name != "" {
			return fmt.Errorf("ntbrowser/jsvm: script uses %s, %w%s", name, ErrUnsupportedAPI, safeString(s.vm.ToValue(location)))
		}
		return fmt.Errorf("ntbrowser/jsvm: uncaught %s", safeString(s.vm.ToValue(safeString(ex.Value())+location)))
	}
	err := fmt.Errorf("ntbrowser/jsvm: uncaught %s", safeString(val))
	s.recordEvalError(cm, err)
	return err
}

// fireModuleRejection reports a module that failed after a top-level await.
func (s *Sandbox) fireModuleRejection(cm *compiledModule, val sobek.Value) (canceled bool, err error) {
	defer func(previous *compiledModule) { s.evaluating = previous }(s.evaluating)
	s.evaluating = cm
	if val != nil && val.ExportType() == reflect.TypeOf(&sobek.Exception{}) {
		return s.fireUncaught(val.Export().(*sobek.Exception))
	}
	return s.fireErrorEvent(safeString(val), cmp.Or(s.mutedInGraph(cm), cm.url), 0, 0, val)
}

// mutedInGraph returns a muted script among a module and its imports, or "".
// A module that throws something other than an Error leaves no stack to tell
// which of them did, so then one muted module mutes the graph's error.
func (s *Sandbox) mutedInGraph(root *compiledModule) string {
	visited := map[string]bool{}
	var find func(cm *compiledModule) string
	find = func(cm *compiledModule) string {
		if cm == nil || visited[cm.key] {
			return ""
		}
		visited[cm.key] = true
		if s.mutedScripts[cm.url] {
			return cm.url
		}
		for _, dep := range cm.deps {
			if url := find(s.modules[dep]); url != "" {
				return url
			}
		}
		return ""
	}
	return find(root)
}

// EvaluateModule links and evaluates a compiled module graph on the VM
// goroutine. For synchronous modules done runs before EvaluateModule returns;
// for top-level await modules done runs once the module's evaluation promise
// settles, as a task of its own: what follows a module enters the VM again.
func (s *Sandbox) EvaluateModule(key string, done func(error)) {
	settled := func(err error) { // once: an entry can fail after its module settled
		if call := done; call != nil {
			done = nil
			call(err)
		}
	}
	if s.disabled {
		settled(ErrDisabled)
		return
	}
	cm, ok := s.modules[key]
	if !ok {
		settled(fmt.Errorf("ntbrowser/jsvm: unknown module %q", key))
		return
	}
	defer func(previous *compiledModule) { s.evaluating = previous }(s.evaluating)
	s.evaluating = cm
	if prior := s.graphEvalError(key, map[string]bool{}); prior != nil {
		err := s.Run(func(*sobek.Runtime) error { return prior })
		settled(err)
		return
	}
	if linkErr := s.linkModule(cm); linkErr != nil {
		if errors.Is(linkErr, ErrUnsupportedSyntax) {
			cm.evalErr = linkErr
			settled(linkErr)
			return
		}
		formatted := fmt.Errorf("ntbrowser/jsvm: uncaught %s", safeString(s.vm.ToValue(linkErr.Error())))
		cm.evalErr = formatted
		settled(formatted)
		return
	}

	previousScript := s.currentScript
	s.currentScript = 0
	asyncPending := false
	err := s.Run(func(vm *sobek.Runtime) error {
		promise := cm.record.Evaluate(vm)
		switch promise.State() {
		case sobek.PromiseStateFulfilled:
			return nil
		case sobek.PromiseStateRejected:
			s.dropPendingRejection(promise)
			rawErr := promiseError(promise)
			s.recordEvalError(cm, rawErr)
			return rawErr
		default:
			asyncPending = true
			onFulfill := vm.ToValue(func(sobek.FunctionCall) sobek.Value {
				s.host.Later(0, func() { settled(nil) })
				return sobek.Undefined()
			})
			onReject := vm.ToValue(func(c sobek.FunctionCall) sobek.Value {
				result := s.formatAsyncModuleRejection(cm, c.Argument(0))
				s.host.Later(0, func() { settled(result) })
				canceled, fireErr := s.fireModuleRejection(cm, c.Argument(0))
				if fireErr != nil {
					panic(fireErr) // to Run's strike path
				}
				if canceled {
					result = nil
				}
				return sobek.Undefined()
			})
			_, thenErr := s.promiseThen(vm.ToValue(promise), onFulfill, onReject)
			return thenErr
		}
	})
	s.currentScript = previousScript
	if !asyncPending {
		settled(err)
	} else if err != nil {
		settled(err)
	}
}

func (s *Sandbox) importModuleDynamically(referrer any, specifierVal sobek.Value, pcap any) {
	if s.disabled {
		return
	}
	baseURL := s.activeImporterBaseURL(referrer)
	resolved, err := s.ResolveModuleSpecifier(specifierVal.String(), baseURL)
	if err != nil {
		s.vm.FinishLoadingImportModule(referrer, specifierVal, pcap, nil, jsError(s.vm, err))
		return
	}
	if s.cfg.ImportModule == nil {
		s.vm.FinishLoadingImportModule(referrer, specifierVal, pcap, nil, jsError(s.vm, errors.New("dynamic module loading disabled")))
		return
	}
	if len(s.pendingImports) >= MaxPendingScripts {
		s.vm.FinishLoadingImportModule(referrer, specifierVal, pcap, nil, jsError(s.vm, errors.New("too many pending dynamic module imports")))
		return
	}
	if s.pendingImports == nil {
		s.pendingImports = map[uint64]dynamicImportState{}
	}
	s.nextImportID++
	id := s.nextImportID
	s.pendingImports[id] = dynamicImportState{
		referrer:  referrer,
		specifier: specifierVal,
		pcap:      pcap,
	}
	s.cfg.ImportModule(DynamicImportRequest{
		ID:       id,
		Referrer: baseURL,
		URL:      resolved,
	})
}

// CompleteDynamicImport settles a pending dynamic import() request on the
// owning VM goroutine under the normal watchdog.
func (s *Sandbox) CompleteDynamicImport(id uint64, key string, loadErr error) error {
	if s.disabled {
		return ErrDisabled
	}
	st, ok := s.pendingImports[id]
	if !ok {
		return nil
	}
	delete(s.pendingImports, id)

	rejectValue := func(vm *sobek.Runtime, err error) sobek.Value {
		var ex *sobek.Exception
		if errors.As(err, &ex) && ex.Value() != nil {
			return ex.Value()
		}
		return jsError(vm, err)
	}

	previousScript := s.currentScript
	s.currentScript = 0
	defer func() { s.currentScript = previousScript }()

	return s.Run(func(vm *sobek.Runtime) error {
		noop := moduleNoopProgram()
		if loadErr != nil {
			vm.FinishLoadingImportModule(st.referrer, st.specifier, st.pcap, nil, rejectValue(vm, loadErr))
			_, err := vm.RunProgram(noop)
			return err
		}
		cm, exists := s.modules[key]
		if !exists {
			vm.FinishLoadingImportModule(st.referrer, st.specifier, st.pcap, nil, jsError(vm, fmt.Errorf("unknown module %q", key)))
			_, err := vm.RunProgram(noop)
			return err
		}
		if prior := s.graphEvalError(key, map[string]bool{}); prior != nil {
			vm.FinishLoadingImportModule(st.referrer, st.specifier, st.pcap, nil, rejectValue(vm, prior))
			_, err := vm.RunProgram(noop)
			return err
		}
		if linkErr := s.linkModule(cm); linkErr != nil && errors.Is(linkErr, ErrUnsupportedSyntax) {
			cm.evalErr = linkErr
			vm.FinishLoadingImportModule(st.referrer, st.specifier, st.pcap, nil, jsError(vm, linkErr))
			_, err := vm.RunProgram(noop)
			return err
		}
		vm.FinishLoadingImportModule(st.referrer, st.specifier, st.pcap, cm.record, nil)
		_, err := vm.RunProgram(noop)
		// Inspect the record's evaluation promise (already cached by Sobek's
		// topLevelCapability) so transitive dependency failures stay sticky.
		if linkErr := cm.linkErr; linkErr == nil {
			p := cm.record.Evaluate(vm)
			if p.State() == sobek.PromiseStateRejected {
				s.dropPendingRejection(p)
				s.recordEvalError(cm, promiseError(p))
			}
		}
		return err
	})
}
