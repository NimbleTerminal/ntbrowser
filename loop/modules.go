// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package loop

import (
	"errors"
	"fmt"

	"nimbleterminal.dev/ntbrowser/dom"
	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/netpolicy"
	"nimbleterminal.dev/ntbrowser/profile"
)

type moduleLoad struct {
	done      bool
	canonical string
	requested []string
	err       error
	waiters   []func(canonical string, requested []string, err error)
}

type deferredModule struct {
	id         dom.NodeID
	hasSrc     bool
	name       string
	key        string
	ready      bool
	evaluating bool
	done       bool
	loadErr    error
}

// startRootModule compiles an inline module or fetches an external root module,
// recursively loads its static import graph through fetchScript, and invokes
// done(moduleKey, loadErr) on the VM goroutine.
func (l *Loop) startRootModule(page *Page, generation uint64, id dom.NodeID, hasSrc bool, rawSrc, inline, integrity, cors string, done func(key string, name string, err error)) {
	if l.page != page || page.killed || l.navGen.Load() != generation {
		return
	}
	if hasSrc {
		resolvedURL, err := page.Sandbox.ResolveScriptURL(rawSrc, page.Base)
		if err != nil {
			go l.post(func() {
				if l.page == page && !page.killed && l.navGen.Load() == generation {
					done("", rawSrc, err)
				}
			})
			return
		}
		l.ensureModule(page, generation, resolvedURL, integrity, cors, func(canonical string, requested []string, err error) {
			if err != nil {
				done("", resolvedURL, err)
				return
			}
			l.loadModuleGraph(page, generation, canonical, canonical, requested, cors, func(graphErr error) {
				done(canonical, canonical, graphErr)
			})
		})
		return
	}

	key := fmt.Sprintf("%s#inline-module-%d", page.Base, id)
	requested, err := page.Sandbox.CompileModule(key, page.Base, inline)
	if err != nil {
		go l.post(func() {
			if l.page == page && !page.killed && l.navGen.Load() == generation {
				done(key, key, err)
			}
		})
		return
	}
	if len(requested) == 0 {
		go l.post(func() {
			if l.page == page && !page.killed && l.navGen.Load() == generation {
				done(key, key, nil)
			}
		})
		return
	}
	l.loadModuleGraph(page, generation, key, page.Base, requested, cors, func(graphErr error) {
		done(key, key, graphErr)
	})
}

// ensureModule deduplicates in-flight and completed module fetches per page on
// the VM goroutine. Every external fetch passes through fetchScript and
// netpolicy.Fetcher.Script, or JSONModule for a key that names a JSON module.
func (l *Loop) ensureModule(page *Page, generation uint64, moduleKey, integrity, cors string, cb func(canonical string, requested []string, err error)) {
	if l.page != page || page.killed || l.navGen.Load() != generation {
		return
	}
	if reqs, canon, ok, fail := page.Sandbox.HasModule(moduleKey); ok || fail != nil {
		cb(jsvm.ModuleKeyFor(moduleKey, canon), reqs, fail)
		return
	}
	if page.moduleLoads == nil {
		page.moduleLoads = map[string]*moduleLoad{}
	}
	if ml := page.moduleLoads[moduleKey]; ml != nil {
		if ml.done {
			cb(ml.canonical, ml.requested, ml.err)
		} else {
			ml.waiters = append(ml.waiters, cb)
		}
		return
	}
	if l.cfg.Profile.Scripts != profile.ScriptsExternal {
		moduleURL, _ := jsvm.ModuleURL(moduleKey)
		err := errors.New("external scripts disabled")
		l.send(LogMsg{"warn", fmt.Sprintf("blocked module: %s: %s", moduleURL, err.Error())})
		l.cfg.Trace.Record("script_request_denied", map[string]string{"source": page.Base, "url": moduleURL, "purpose": "module", "reason": err.Error()})
		page.Sandbox.RecordModuleFailure(moduleKey, err)
		cb("", nil, err)
		return
	}
	if cors == "" {
		cors = "anonymous"
	}
	ml := &moduleLoad{waiters: []func(string, []string, error){cb}}
	page.moduleLoads[moduleKey] = ml
	finish := func(canonical string, requested []string, err error) {
		ml.done = true
		ml.canonical = canonical
		ml.requested = requested
		ml.err = err
		waiters := ml.waiters
		ml.waiters = nil
		for _, w := range waiters {
			if l.page != page || page.killed || l.navGen.Load() != generation {
				return
			}
			w(canonical, requested, err)
		}
	}
	l.fetchModule(page, generation, moduleKey, integrity, cors, func(resp netpolicy.Response, err error) {
		if l.page != page || page.killed || l.navGen.Load() != generation {
			return
		}
		if err != nil {
			page.Sandbox.RecordModuleFailure(moduleKey, err)
			finish("", nil, err)
			return
		}
		canonical := moduleKey
		if resp.URL != "" {
			canonical = jsvm.ModuleKeyFor(moduleKey, resp.URL)
		}
		if canonical != moduleKey {
			if reqs, _, ok, fail := page.Sandbox.HasModule(canonical); ok || fail != nil {
				if ok {
					page.Sandbox.AliasModule(moduleKey, canonical)
				} else {
					page.Sandbox.RecordModuleFailure(moduleKey, fail)
				}
				finish(canonical, reqs, fail)
				return
			}
		}
		canonicalURL, _ := jsvm.ModuleURL(canonical)
		reqs, compErr := page.Sandbox.CompileModule(canonical, canonicalURL, resp.Body)
		if compErr != nil {
			if canonical != moduleKey {
				page.Sandbox.RecordModuleFailure(moduleKey, compErr)
			}
			finish("", nil, compErr)
			return
		}
		if canonical != moduleKey {
			page.Sandbox.AliasModule(moduleKey, canonical)
		}
		finish(canonical, reqs, nil)
	})
}

// loadModuleGraph recursively resolves, fetches, compiles and binds all static
// dependencies of rootKey before invoking done on the VM goroutine.
func (l *Loop) loadModuleGraph(page *Page, generation uint64, rootKey, rootBaseURL string, rootRequested []string, cors string, done func(error)) {
	visited := map[string]bool{rootKey: true}
	pending := 0
	finished := false
	var firstErr error

	finishIfDone := func() {
		if !finished && pending == 0 {
			finished = true
			done(firstErr)
		}
	}

	var expand func(parentKey, parentBaseURL string, specs []string)
	expand = func(parentKey, parentBaseURL string, specs []string) {
		pending++
		for _, spec := range specs {
			spec := spec
			depURL, err := page.Sandbox.ResolveModuleSpecifier(spec, parentBaseURL)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			pending++
			l.ensureModule(page, generation, page.Sandbox.ImportKey(parentKey, spec, depURL), "", cors, func(canonical string, childSpecs []string, loadErr error) {
				pending--
				if loadErr != nil {
					if firstErr == nil {
						firstErr = loadErr
					}
					finishIfDone()
					return
				}
				if bindErr := page.Sandbox.BindModuleImport(parentKey, spec, canonical); bindErr != nil && firstErr == nil {
					firstErr = bindErr
				}
				if !visited[canonical] {
					visited[canonical] = true
					expand(canonical, canonical, childSpecs)
				}
				finishIfDone()
			})
		}
		pending--
		finishIfDone()
	}

	expand(rootKey, rootBaseURL, rootRequested)
}

func (l *Loop) loadDynamicImport(page *Page, generation uint64, req jsvm.DynamicImportRequest) {
	if l.page != page || page.killed || l.navGen.Load() != generation {
		return
	}
	l.ensureModule(page, generation, req.URL, "", "anonymous", func(canonical string, requested []string, err error) {
		if err != nil {
			go l.post(func() {
				if l.page == page && !page.killed && l.navGen.Load() == generation {
					l.report(page.Sandbox.CompleteDynamicImport(req.ID, req.URL, err))
					l.afterTask()
				}
			})
			return
		}
		l.loadModuleGraph(page, generation, canonical, canonical, requested, "anonymous", func(graphErr error) {
			go l.post(func() {
				if l.page == page && !page.killed && l.navGen.Load() == generation {
					l.report(page.Sandbox.CompleteDynamicImport(req.ID, canonical, graphErr))
					l.afterTask()
				}
			})
		})
	})
}

func (l *Loop) reportModuleResult(page *Page, name string, err error) {
	result := "ok"
	if err != nil {
		result = err.Error()
	}
	l.cfg.Trace.Record("script_result", map[string]string{"url": name, "result": result})
	if errors.Is(err, jsvm.ErrUnsupportedSyntax) {
		l.send(LogMsg{"warn", fmt.Sprintf("script skipped: %s uses %s", name, err)})
		return
	}
	l.report(err)
}

func (l *Loop) startParserModule(page *Page, generation uint64, index int, sc dom.Script) {
	name := sc.Src
	if !sc.HasSrc {
		name = fmt.Sprintf("%s#inline-module-%d", page.Base, index)
	}
	if sc.Async {
		page.dynamicPending++
		l.startRootModule(page, generation, sc.ID, sc.HasSrc, sc.Src, sc.Inline, sc.Integrity, sc.CrossOrigin, func(key, finalName string, err error) {
			if l.page != page || page.killed || l.navGen.Load() != generation {
				return
			}
			if finalName != "" {
				name = finalName
			}
			if err != nil {
				l.reportModuleResult(page, name, err)
				if sc.HasSrc && !page.killed && !page.Sandbox.Disabled() {
					_, evErr := page.Sandbox.Dispatch(jsvm.Event{Type: "error", Target: sc.ID, NoBubble: true, AllowDetached: true, NonCancelable: true})
					l.report(evErr)
				}
				page.dynamicPending--
				l.afterTask()
				return
			}
			page.Sandbox.EvaluateModule(key, func(evalErr error) {
				l.reportModuleResult(page, name, evalErr)
				if sc.HasSrc && !page.killed && !page.Sandbox.Disabled() {
					_, evErr := page.Sandbox.Dispatch(jsvm.Event{Type: "load", Target: sc.ID, NoBubble: true, AllowDetached: true, NonCancelable: true})
					l.report(evErr)
				}
				page.dynamicPending--
				l.afterTask()
			})
		})
		return
	}

	dm := &deferredModule{id: sc.ID, hasSrc: sc.HasSrc, name: name}
	page.deferredModules = append(page.deferredModules, dm)
	l.startRootModule(page, generation, sc.ID, sc.HasSrc, sc.Src, sc.Inline, sc.Integrity, sc.CrossOrigin, func(key, finalName string, err error) {
		if l.page != page || page.killed || l.navGen.Load() != generation {
			return
		}
		if finalName != "" {
			dm.name = finalName
		}
		dm.key = key
		dm.loadErr = err
		dm.ready = true
		l.drainDeferredModules(page, generation)
		l.afterTask()
	})
}

func (l *Loop) drainDeferredModules(page *Page, generation uint64) {
	if !page.classicDone || page.loaded || l.page != page || page.killed || l.navGen.Load() != generation {
		return
	}
	for len(page.deferredModules) > 0 && !page.killed && !page.Sandbox.Disabled() {
		dm := page.deferredModules[0]
		if dm.evaluating {
			return
		}
		if !dm.ready {
			return
		}
		if dm.loadErr != nil {
			page.deferredModules[0] = nil
			page.deferredModules = page.deferredModules[1:]
			l.reportModuleResult(page, dm.name, dm.loadErr)
			if dm.hasSrc && !page.killed && !page.Sandbox.Disabled() {
				_, evErr := page.Sandbox.Dispatch(jsvm.Event{Type: "error", Target: dm.id, NoBubble: true, AllowDetached: true, NonCancelable: true})
				l.report(evErr)
			}
			continue
		}
		dm.evaluating = true
		returned := false
		page.Sandbox.EvaluateModule(dm.key, func(evalErr error) {
			dm.done = true
			if len(page.deferredModules) > 0 && page.deferredModules[0] == dm {
				page.deferredModules[0] = nil
				page.deferredModules = page.deferredModules[1:]
			}
			l.reportModuleResult(page, dm.name, evalErr)
			if dm.hasSrc && !page.killed && !page.Sandbox.Disabled() {
				_, evErr := page.Sandbox.Dispatch(jsvm.Event{Type: "load", Target: dm.id, NoBubble: true, AllowDetached: true, NonCancelable: true})
				l.report(evErr)
			}
			if returned {
				l.drainDeferredModules(page, generation)
				l.afterTask()
			}
		})
		if !dm.done {
			returned = true
			return
		}
	}
	if len(page.deferredModules) == 0 && !page.loaded && !page.killed && !page.Sandbox.Disabled() {
		page.loaded = true
		_, err := page.Sandbox.Dispatch(jsvm.Event{Type: "DOMContentLoaded", NonCancelable: true})
		l.report(err)
	}
}
