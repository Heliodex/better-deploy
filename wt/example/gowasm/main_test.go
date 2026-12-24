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

	if got := greet(shared.GreetRequest{
		Name: "   ",
	}); got.Name != "stranger" {
		t.Fatalf("name = %q, want stranger", got.Name)
	}
}

func TestGreetRejectsBadJSON(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest(http.MethodPost, "/api/"+shared.GreetFunc.Name, strings.NewReader(`{"name":`))
	rec := httptest.NewRecorder()

	route(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestGreetRejectsGet(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()

	route(rec, httptest.NewRequest(http.MethodGet, "/api/"+shared.GreetFunc.Name, nil))

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestGreetRejectsLongName(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("x", shared.MaxNameLength+1)
	req := httptest.NewRequest(http.MethodPost, "/api/"+shared.GreetFunc.Name, strings.NewReader(`{"name":"`+long+`"}`))
	rec := httptest.NewRecorder()

	route(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestGreetRoundTrip(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest(http.MethodPost, "/api/"+shared.GreetFunc.Name, strings.NewReader(`{"name":"Ada"}`))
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

func TestHealthz(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()

	route(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if rec.Code/100 != 2 {
		t.Fatalf("status = %d, want 2xx", rec.Code)
	}
}
