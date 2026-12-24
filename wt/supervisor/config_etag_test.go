package main

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// TestConfigETagStable checks that map iteration order never changes the fingerprint of an unchanged config.
func TestConfigETagStable(t *testing.T) {
	cfg := appConfig{
		Env: map[string]string{},
	}

	for i := range 32 {
		cfg.Env["KEY_"+strconv.Itoa(i)] = "value"
	}

	want := configETag(cfg)

	for range 50 {
		if got := configETag(cfg); got != want {
			t.Fatalf("configETag changed from %s to %s for the same config", want, got)
		}
	}
}

func TestWriteJSONInvalidUTF8(t *testing.T) {
	w := httptest.NewRecorder()

	writeJSON(w, http.StatusOK, map[string]string{"line": "bad \xff byte"})

	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "bad \ufffd byte") {
		t.Fatalf("status = %d, body = %q", w.Code, w.Body.String())
	}
}

func TestWriteJSONUnencodable(t *testing.T) {
	w := httptest.NewRecorder()

	writeJSON(w, http.StatusOK, math.NaN())

	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "error") {
		t.Fatalf("status = %d, body = %q", w.Code, w.Body.String())
	}
}
