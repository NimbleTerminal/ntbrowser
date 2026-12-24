// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package netpolicy

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const moduleBody = `"data"`

// moduleKinds fetches both kinds of module as a page at base may, whatever
// site they are on.
func moduleKinds(base string, opaque bool) map[string]func(src string) (Response, error) {
	own, _ := url.Parse(base)
	f := New(Policy{Origin: own, AllowPrivate: true, OpaqueOrigin: opaque}).ForScriptSources(base, nil, true)
	return map[string]func(string) (Response, error){
		"script": func(src string) (Response, error) { return f.Module(context.Background(), src, "", "none") },
		"json":   func(src string) (Response, error) { return f.JSONModule(context.Background(), src) },
	}
}

// moduleSite serves a module at any path. The query says who may read the
// answer (allow, any number of times), and where it moved (to).
func moduleSite(t *testing.T, sent *[]string) string {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sent != nil {
			*sent = append(*sent, r.Header.Get("Origin"))
		}
		w.Header()["Access-Control-Allow-Origin"] = r.URL.Query()["allow"]
		if to := r.URL.Query().Get("to"); to != "" {
			http.Redirect(w, r, to, http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/javascript")
		if strings.Contains(r.Header.Get("Accept"), "json") {
			w.Header().Set("Content-Type", "application/json")
		}
		fmt.Fprint(w, moduleBody)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func moduleURL(site string, to string, allow ...string) string {
	q := url.Values{"allow": allow}
	if to != "" {
		q.Set("to", to)
	}
	return site + "/m?" + q.Encode()
}

// A page can read a module by importing it, so unlike a classic script it
// needs the other site's consent whatever the script-origin grants say.
func TestModuleNeedsCORSAcrossOrigins(t *testing.T) {
	const page = "http://page.test"
	for _, tc := range []struct {
		name   string
		opaque bool
		allow  []string
		want   bool
	}{
		{"none", false, nil, false},
		{"any", false, []string{"*"}, true},
		{"this origin", false, []string{page}, true},
		{"another origin", false, []string{"https://other.test"}, false},
		{"two headers", false, []string{page, "*"}, false},
		{"frame, none", true, nil, false},
		{"frame, any", true, []string{"*"}, true},
		{"frame, its address", true, []string{page}, false},
		{"frame, null", true, []string{"null"}, false},
	} {
		for kind, fetch := range moduleKinds(page+"/index.html", tc.opaque) {
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				var sent []string
				response, err := fetch(moduleURL(moduleSite(t, &sent), "", tc.allow...))
				if (err == nil) != tc.want || err != nil && !strings.Contains(err.Error(), "CORS") {
					t.Fatalf("%v, want accepted %v", err, tc.want)
				}
				if tc.want && (response.Body != moduleBody || response.Muted) {
					t.Errorf("body %q, muted %v; want one that the page may read", response.Body, response.Muted)
				}
				if own := map[bool]string{false: page, true: "null"}[tc.opaque]; len(sent) != 1 || sent[0] != own {
					t.Errorf("Origin headers %q, want %q", sent, own)
				}
			})
		}
	}
}

// Every site on the way has to consent. One that another site leads to can't
// tell which page asks, so it has to consent to all.
func TestModuleRedirectsNeedCORSAtEveryHop(t *testing.T) {
	var sent []string
	own, other, third := moduleSite(t, &sent), moduleSite(t, &sent), moduleSite(t, &sent)
	for _, tc := range []struct {
		name, url string
		want      bool
		origins   []string
	}{
		{"own site", moduleURL(own, ""), true, []string{""}},
		{"own to own", moduleURL(own, moduleURL(own, "")), true, []string{"", ""}},
		{"own to other", moduleURL(own, moduleURL(other, "", own)), true, []string{"", own}},
		{"own to other without consent", moduleURL(own, moduleURL(other, "")), false, []string{"", own}},
		{"other to itself", moduleURL(other, moduleURL(other, "", own), own), true, []string{own, own}},
		{"other to itself, first without consent", moduleURL(other, moduleURL(other, "", own)), false, []string{own}},
		{"other to third", moduleURL(other, moduleURL(third, "", "*"), own), true, []string{own, "null"}},
		{"other to third, first without consent", moduleURL(other, moduleURL(third, "", "*")), false, []string{own}},
		{"other to third, which consents to this page", moduleURL(other, moduleURL(third, "", own), own), false, []string{own, "null"}},
		{"other and back", moduleURL(other, moduleURL(own, "", "*"), own), true, []string{own, "null"}},
		{"other and back without consent", moduleURL(other, moduleURL(own, ""), own), false, []string{own, "null"}},
	} {
		for kind, fetch := range moduleKinds(own+"/", false) {
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				sent = nil
				response, err := fetch(tc.url)
				if (err == nil) != tc.want || err != nil && !strings.Contains(err.Error(), "CORS") {
					t.Errorf("%v, want accepted %v", err, tc.want)
				}
				if tc.want && (response.Body != moduleBody || response.Muted) {
					t.Errorf("body %q, muted %v; want one that the page may read", response.Body, response.Muted)
				}
				if fmt.Sprintf("%q", sent) != fmt.Sprintf("%q", tc.origins) {
					t.Errorf("Origin headers %q, want %q", sent, tc.origins)
				}
			})
		}
	}
}

// Consent takes the place of the crossorigin attribute, which a classic
// script with integrity metadata needs. The other limits stay as they are.
func TestModuleIntegrity(t *testing.T) {
	own, other := moduleSite(t, nil), moduleSite(t, nil)
	page, _ := url.Parse(own)
	f := New(Policy{Origin: page, AllowPrivate: true}).ForScriptSources(own, nil, true)
	good, bad := testDigest("sha256", moduleBody), testDigest("sha256", "changed")
	for _, tc := range []struct {
		name, url, integrity, mode string
		want                       bool
	}{
		{"own site", moduleURL(own, ""), good, "none", true},
		{"own site, changed", moduleURL(own, ""), bad, "none", false},
		{"other site", moduleURL(other, "", "*"), good, "none", true},
		{"other site, changed", moduleURL(other, "", "*"), bad, "none", false},
		{"other site without consent", moduleURL(other, ""), good, "none", false},
		{"redirect to another site", moduleURL(own, moduleURL(other, "", "*")), good, "none", false},
		{"with credentials", moduleURL(own, ""), good, "use-credentials", false},
		{"malformed", moduleURL(own, ""), "sha256-bad", "none", false},
	} {
		response, err := f.Module(context.Background(), tc.url, tc.integrity, tc.mode)
		if (err == nil) != tc.want || err != nil && response.Body != "" {
			t.Errorf("%s: body %q, %v; want accepted %v", tc.name, response.Body, err, tc.want)
		}
	}
}
