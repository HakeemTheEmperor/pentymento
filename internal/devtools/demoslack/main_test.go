// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandler(t *testing.T) {
	path := filepath.Join(t.TempDir(), "slack.txt")
	srv := httptest.NewServer(handler(path))
	defer srv.Close()
	post := func(body string) int {
		resp, err := http.Post(srv.URL, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if c := post(`{"text": "first"}`); c != http.StatusOK {
		t.Errorf("status %d", c)
	}
	if c := post(`{"text": "second"}`); c != http.StatusOK {
		t.Errorf("status %d", c)
	}
	if c := post(`not json`); c != http.StatusBadRequest {
		t.Errorf("not JSON: status %d", c)
	}
	b, err := os.ReadFile(path) // #nosec G304 -- the test's own file
	if err != nil || string(b) != "first\n\nsecond\n\n" {
		t.Errorf("file = %q, %v", b, err)
	}
}
