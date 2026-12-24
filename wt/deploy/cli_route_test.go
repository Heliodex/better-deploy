package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCheckDeployRouteSkipsLocal(t *testing.T) {
	cfg := &deployConfig{
		host: "http://127.0.0.1:8080",
	}

	if err := checkDeployRoute(cfg, manifest{
		Name: "demo",
		Host: "demo.localhost",
		Health: "/healthz",
	}); err != nil {
		t.Errorf("local route check = %v", err)
	}

	cfg = &deployConfig{
		host: "https://wt.example.com",
		skipRouteCheck: true,
	}

	if err := checkDeployRoute(cfg, manifest{
		Name: "demo",
		Host: "demo.example.com",
	}); err != nil {
		t.Errorf("skipped route check = %v", err)
	}
}

func TestLocalHost(t *testing.T) {
	for value, want := range map[string]bool{
		"example.com": false,
		"http://127.0.0.1:8080": true,
		"https://wt.example.com": false,
		"passport.localhost": true,
	} {
		if got := localHost(value); got != want {
			t.Errorf("localHost(%q) = %v, want %v", value, got, want)
		}
	}
}

func TestRunRouteCheck(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apps/demo":
			w.Header().Set("Content-Type", "application/json")

			_, _ = w.Write([]byte(`{"name":"demo","host":"127.0.0.1","status":"running","ready":true}`))
		case "/":
			w.Header().Set("X-Request-ID", "route-test")
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))

	defer server.Close()

	if err := runRoute([]string{"check", "demo", testHostFlag, server.URL}); err != nil {
		t.Fatal(err)
	}
}

func TestRunRouteCheckFlagsAfterApp(t *testing.T) {
	var probed string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apps/demo":
			_, _ = w.Write([]byte(`{"name":"demo","host":"127.0.0.1","status":"running","ready":true}`))
		case "/capabilities":
			_, _ = w.Write([]byte(`{}`))
		default:
			probed = r.URL.Path
		}
	}))

	defer server.Close()

	if err := runRoute([]string{"check", "demo", "--path", "/route", testHostFlag, server.URL}); err != nil || probed != "/route" {
		t.Errorf("route check probed %q: %v", probed, err)
	}

	if err := runDoctor([]string{"demo", "--path", "/doctor", testHostFlag, server.URL}); err != nil || probed != "/doctor" {
		t.Errorf("doctor probed %q: %v", probed, err)
	}
}

func TestRunRouteCheckUsesTimeoutFlag(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/apps/demo" {
			_, _ = w.Write([]byte(`{"name":"demo","host":"127.0.0.1","status":"running","ready":true}`))
			return
		}

		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))

	defer server.Close()

	if err := runRoute([]string{"check", "demo", "--timeout", "300ms", testHostFlag, server.URL}); err == nil || !strings.Contains(err.Error(), "is not routed") {
		t.Errorf("error = %v, want the probe to time out", err)
	}
}

func TestRunRouteCheckMissing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apps/demo":
			w.Header().Set("Content-Type", "application/json")

			_, _ = w.Write([]byte(`{"name":"demo","host":"127.0.0.1","status":"running","ready":true}`))
		default:
			http.Error(w, "Not Found", http.StatusNotFound)
		}
	}))

	defer server.Close()

	if err := runRoute([]string{"check", "demo", testHostFlag, server.URL}); err == nil || !strings.Contains(err.Error(), "is not routed") {
		t.Errorf("error = %v", err)
	}
}
