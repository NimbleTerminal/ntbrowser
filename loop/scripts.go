// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
package loop

import (
	"fmt"

	"nimbleterminal.dev/ntbrowser/dom"
	"nimbleterminal.dev/ntbrowser/jsvm"
	"nimbleterminal.dev/ntbrowser/netpolicy"
	"nimbleterminal.dev/ntbrowser/profile"
)

type dynamicScript struct {
	request         jsvm.ScriptRequest
	ready           bool
	body, name, key string
	err             error
}

func (l *Loop) finishDynamicScript(page *Page, generation uint64, j *dynamicScript, after func()) {
	result := "ok"
	if j.err != nil {
		result = j.err.Error()
	}
	l.cfg.Trace.Record("dynamic_script", map[string]any{"url": j.name, "kind": j.request.Kind, "result": result, "async": j.request.Async})
	if j.request.Kind == dom.ScriptModule {
		page.Sandbox.CompleteModuleScript(j.request.ID, j.key, j.request.HasSrc, j.err, func() {
			page.dynamicPending--
			j.body = ""
			if after != nil {
				after()
			}
			l.afterTask()
		})
		return
	}
	page.Sandbox.CompleteScript(j.request.ID, j.name, j.body, j.err)
	page.dynamicPending--
	j.body = ""
	if after != nil {
		after()
	}
	l.afterTask()
}

func (l *Loop) drainDynamicOrdered(page *Page, generation uint64) {
	if page.dynamicOrderedBusy || l.page != page || page.killed || l.navGen.Load() != generation {
		return
	}
	for !page.killed && !page.Sandbox.Disabled() && len(page.dynamicOrdered) > 0 && page.dynamicOrdered[0].ready {
		next := page.dynamicOrdered[0]
		page.dynamicOrdered[0] = nil
		page.dynamicOrdered = page.dynamicOrdered[1:]
		doneSync := false
		returned := false
		page.dynamicOrderedBusy = true
		l.finishDynamicScript(page, generation, next, func() {
			doneSync = true
			page.dynamicOrderedBusy = false
			if returned {
				l.drainDynamicOrdered(page, generation)
			}
		})
		if !doneSync {
			returned = true
			return
		}
	}
}

func (l *Loop) loadDynamicScript(page *Page, generation uint64, request jsvm.ScriptRequest) {
	page.dynamicPending++
	job := &dynamicScript{request: request, name: request.URL}
	if !request.Async {
		page.dynamicOrdered = append(page.dynamicOrdered, job)
	}

	deliver := func() {
		if request.Async {
			l.finishDynamicScript(page, generation, job, nil)
			return
		}
		l.drainDynamicOrdered(page, generation)
	}

	if request.Kind == dom.ScriptModule {
		if request.HasSrc && request.URL == "" {
			go l.post(func() {
				if l.page != page || page.killed || l.navGen.Load() != generation {
					return
				}
				job.ready, job.err = true, fmt.Errorf("empty script src")
				deliver()
			})
			return
		}
		l.startRootModule(page, generation, request.ID, request.HasSrc, request.URL, request.Inline, request.Integrity, request.CrossOrigin, func(key, finalName string, err error) {
			if l.page != page || page.killed || l.navGen.Load() != generation {
				return
			}
			job.ready, job.key, job.err = true, key, err
			if finalName != "" {
				job.name = finalName
			}
			deliver()
		})
		return
	}

	// Classic dynamic script: admission and the pending cap are synchronous.
	// Workers carry plain data, never JS objects. Denials complete as tasks.
	var denied error
	if l.cfg.Profile.Scripts != profile.ScriptsExternal {
		denied = fmt.Errorf("external scripts disabled")
	}
	if request.URL == "" {
		denied = fmt.Errorf("empty script src")
	}
	complete := func(response netpolicy.Response, err error) {
		if l.page != page || page.killed || l.navGen.Load() != generation {
			return
		}
		job.ready, job.err, job.body = true, err, response.Body
		if response.URL != "" {
			job.name = response.URL
		}
		deliver()
	}
	if denied != nil {
		go l.post(func() { complete(netpolicy.Response{}, denied) })
		return
	}
	l.fetchScript(page, generation, request.URL, request.Integrity, request.CrossOrigin, complete)
}
