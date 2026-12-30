package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAdminHostReserved checks that an app can neither claim nor receive traffic for the supervisor's public name.
func TestAdminHostReserved(t *testing.T) {
	s := testSupervisor()
	s.cfg.adminHost = "wt.example.com, Ops.Example.com."

	for _, host := range []string{"wt.example.com", "ops.example.com"} {
		if err := s.hostConflictError(appConfig{
			Name: "evil",
			Host: host,
		}, ""); err == nil {
			t.Errorf("app claimed %s", host)
		}
	}

	if err := s.hostConflictError(appConfig{
		Name: "notes",
		Host: "notes.example.com",
	}, ""); err != nil {
		t.Errorf("ordinary host rejected: %v", err)
	}

	// A wildcard may cover the admin name, but the supervisor still answers there.
	a := &app{
		name: "wild",
	}
	s.hosts = map[string]*app{"*.example.com": a}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "http://wt.example.com/", nil)

	s.handler().ServeHTTP(w, r)

	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "no app for this host") {
		t.Errorf("admin host reached the app: status %d, body %q", w.Code, w.Body.String())
	}
}

func TestLoadAppsDropsReservedWildcard(t *testing.T) {
	s := testSupervisor()
	s.cfg.appsDir = t.TempDir()
	s.cfg.stateDir = t.TempDir()
	s.cfg.domain = "localhost"
	dir := filepath.Join(s.cfg.appsDir, "demo")

	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "main.cwasm"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "app.json"), []byte(`{"name":"demo","hosts":["*.0.0.1","*.demo.example.com"],"idle_timeout":"5m"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := s.loadApps(); err != nil {
		t.Fatalf("loadApps failed: %v", err)
	}

	a := s.lookup("demo")
	if a == nil {
		t.Fatal("app with a reserved wildcard was not loaded")
	}

	if s.hosts["*.0.0.1"] != nil {
		t.Error("reserved wildcard was routed")
	}

	if s.hosts["demo.localhost"] != a || s.hosts["*.demo.example.com"] != a {
		t.Errorf("remaining hosts were not routed: %v", s.hosts)
	}
}

func TestWildcardCannotCoverSupervisorHost(t *testing.T) {
	for _, tc := range []struct {
		wildcard, domain, listen, host string
	}{
		{
			wildcard: "*.0.0.1",
			domain: "localhost",
			listen: "127.0.0.1:8080",
			host: "127.0.0.1:8080",
		},
		{
			wildcard: "*.example.com",
			domain: "apps.example.com",
			listen: "127.0.0.1:8080",
			host: "apps.example.com",
		},
		{
			wildcard: "*.example.org",
			domain: "localhost",
			listen: "wt.example.org:8080",
			host: "wt.example.org:8080",
		},
	} {
		s := testSupervisor()
		s.cfg.domain = tc.domain
		s.cfg.listen = tc.listen
		cfg := appConfig{
			Host: "shadow.example.net",
			Hosts: []string{tc.wildcard},
		}

		if err := s.hostConflictError(cfg, "shadow"); err == nil {
			t.Errorf("wildcard %q covering %q was accepted", tc.wildcard, tc.host)
		}

		// Even a route that slipped in must not receive requests for the supervisor's own host.
		shadow := testApp(1)
		shadow.proxy = s.newProxy(shadow)
		s.hosts[tc.wildcard] = shadow
		req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/", nil)
		rec := httptest.NewRecorder()

		s.handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Errorf("%s with wildcard %q = %d, want 404 instead of the app", tc.host, tc.wildcard, rec.Code)
		}
	}

	s := testSupervisor()
	s.cfg.domain = "apps.example.com"

	if err := s.hostConflictError(appConfig{
		Host: "*.apps.example.com",
	}, "wild"); err != nil {
		t.Errorf("wildcard below the domain root was rejected: %v", err)
	}
}
