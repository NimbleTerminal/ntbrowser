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

func TestJSONModuleTypes(t *testing.T) {
	for ct, want := range map[string]bool{
		"application/json": true, "text/json; charset=utf-8": true, "application/ld+json": true, "Application/JSON": true,
		"text/javascript": false, "text/plain": false, "text/html": false, "": false, "application/json+x": false,
	} {
		if err := acceptableFor(KindJSONModule, "/data.json", ct); (err == nil) != want {
			t.Errorf("content type %q: %v, want accepted %v", ct, err, want)
		}
	}
}

// A JSON module hands the page another site's data, so unlike a script it
// needs that site's consent whatever the script-origin grants say.
func TestJSONModuleNeedsCORSAcrossOrigins(t *testing.T) {
	const page = "http://page.test"
	for _, tc := range []struct {
		name  string
		allow []string
		want  bool
	}{
		{"none", nil, false},
		{"any", []string{"*"}, true},
		{"this origin", []string{page}, true},
		{"another origin", []string{"https://other.test"}, false},
		{"two headers", []string{page, "*"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent = r.Header.Get("Origin")
				w.Header().Set("Content-Type", "application/json")
				w.Header()["Access-Control-Allow-Origin"] = tc.allow
				fmt.Fprint(w, `{}`)
			}))
			defer server.Close()
			own, _ := url.Parse(page + "/index.html")
			f := New(Policy{Origin: own, AllowPrivate: true}).ForScriptSources(own.String(), nil, true)
			response, err := f.JSONModule(context.Background(), server.URL+"/data.json")
			if (err == nil) != tc.want {
				t.Fatalf("%v, want accepted %v", err, tc.want)
			}
			if tc.want && response.Body != `{}` {
				t.Errorf("body %q", response.Body)
			}
			if sent != page {
				t.Errorf("Origin header %q, want %q", sent, page)
			}
		})
	}
	t.Run("redirect to another origin", func(t *testing.T) {
		other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{}`)
		}))
		defer other.Close()
		same := httptest.NewServer(http.RedirectHandler(other.URL+"/data.json", http.StatusFound))
		defer same.Close()
		own, _ := url.Parse(same.URL)
		f := New(Policy{Origin: own, AllowPrivate: true}).ForScriptSources(own.String(), nil, true)
		if response, err := f.JSONModule(context.Background(), same.URL+"/data.json"); err == nil || !strings.Contains(err.Error(), "CORS") {
			t.Errorf("read %q from %q: %v, want a CORS refusal", response.Body, response.URL, err)
		}
	})
}
