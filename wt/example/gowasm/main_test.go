package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"wt.example/gowasm/shared"
)

func TestGreetDefaultsBlankName(t *testing.T) {
	t.Parallel()

	got := greet("   ")
	if got.Name != "stranger" {
		t.Fatalf("name = %q, want stranger", got.Name)
	}
}

func TestGreetingRoute(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest(http.MethodGet, shared.GreetPath+"?name=Ada", nil)
	rec := httptest.NewRecorder()
	route(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	var got shared.Greeting
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if got.Name != "Ada" || !strings.Contains(got.Message, "Ada") {
		t.Fatalf("greeting = %+v, want it to mention Ada", got)
	}
}

func TestGreetingRejectsLongName(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("x", shared.MaxNameLength+1)
	req := httptest.NewRequest(http.MethodGet, shared.GreetPath+"?name="+long, nil)
	rec := httptest.NewRecorder()
	route(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestHealthz(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	route(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if rec.Code/100 != 2 {
		t.Fatalf("status = %d, want 2xx", rec.Code)
	}
}
