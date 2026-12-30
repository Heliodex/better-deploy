package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestAppDomainForTarget(t *testing.T) {
	tests := []struct {
		name, profile, supervisor, domain, want string
	}{
		{
			name: "same remote target",
			profile: "https://wt.example.com",
			supervisor: "https://other.example.com",
			domain: "example.com",
			want: "example.com",
		},
		{
			name: "same local target",
			profile: "http://127.0.0.1:8080",
			supervisor: "http://localhost:8080",
			domain: "localhost",
			want: "localhost",
		},
		{
			name: "remote profile on local host",
			profile: "https://wt.example.com",
			supervisor: "http://127.0.0.1:8080",
			domain: "example.com",
			want: "",
		},
		{
			name: "local profile on remote host",
			profile: "http://127.0.0.1:8080",
			supervisor: "https://wt.example.com",
			domain: "localhost",
			want: "",
		},
		{
			name: "no domain",
			profile: "https://wt.example.com",
			supervisor: "http://127.0.0.1:8080",
			domain: "",
			want: "",
		},
	}

	for _, test := range tests {
		if got := appDomainForTarget(test.profile, test.supervisor, test.domain); got != test.want {
			t.Errorf("%s: domain = %q, want %q", test.name, got, test.want)
		}
	}
}

func TestApplyAppDomain(t *testing.T) {
	tests := []struct {
		name, host, app, domain, want string
	}{
		{
			name: "default local host",
			host: "notes.localhost",
			app: "notes",
			domain: "example.com",
			want: "notes.example.com",
		},
		{
			name: "empty host",
			host: "",
			app: "notes",
			domain: "example.com",
			want: "notes.example.com",
		},
		{
			name: "custom local prefix",
			host: "api.localhost",
			app: "notes",
			domain: "example.com",
			want: "api.example.com",
		},
		{
			name: "bare localhost",
			host: "localhost",
			app: "notes",
			domain: "example.com",
			want: "notes.example.com",
		},
		{
			name: "public host unchanged",
			host: "peaks.example.org",
			app: "notes",
			domain: "example.com",
			want: "peaks.example.org",
		},
		{
			name: "local domain",
			host: "notes.localhost",
			app: "notes",
			domain: "localhost",
			want: "notes.localhost",
		},
		{
			name: "no domain",
			host: "notes.localhost",
			app: "notes",
			domain: "",
			want: "notes.localhost",
		},
		{
			name: "trailing dot domain",
			host: "notes.localhost",
			app: "notes",
			domain: "example.com.",
			want: "notes.example.com",
		},
	}

	for _, test := range tests {
		m := manifest{
			Name: test.app,
			Host: test.host,
		}

		applyAppDomain(&m, test.domain)

		if m.Host != test.want {
			t.Errorf("%s: host = %q, want %q", test.name, m.Host, test.want)
		}
	}
}

func TestCheckAppHostTarget(t *testing.T) {
	tests := []struct {
		name, supervisor, appHost, appName string
		wantError bool
	}{
		{
			name: "remote public host",
			supervisor: "https://wt.example.com",
			appHost: "notes.example.com",
			appName: "notes",
			wantError: false,
		},
		{
			name: "remote localhost host",
			supervisor: "https://wt.example.com",
			appHost: "notes.localhost",
			appName: "notes",
			wantError: true,
		},
		{
			name: "remote empty app host",
			supervisor: "https://wt.example.com",
			appHost: "",
			appName: "notes",
			wantError: true,
		},
		{
			name: "local loopback supervisor",
			supervisor: "http://127.0.0.1:8080",
			appHost: "notes.localhost",
			appName: "notes",
			wantError: false,
		},
		{
			name: "local hostname supervisor",
			supervisor: "http://localhost:8080",
			appHost: "notes.localhost",
			appName: "notes",
			wantError: false,
		},
		{
			name: "local ipv6 supervisor",
			supervisor: "http://[::1]:8080",
			appHost: "notes.localhost",
			appName: "notes",
			wantError: false,
		},
		{
			name: "remote ipv4 supervisor",
			supervisor: "http://192.0.2.10:8080",
			appHost: "notes.localhost",
			appName: "notes",
			wantError: true,
		},
	}

	for _, test := range tests {
		err := checkAppHostTarget(test.supervisor, test.appHost, test.appName, "remote")
		if err != nil != test.wantError {
			t.Errorf("%s: error = %v, wantError %v", test.name, err, test.wantError)
		}

		if err != nil && !strings.Contains(err.Error(), "app_domain") {
			t.Errorf("%s: error does not point at app_domain: %v", test.name, err)
		}
	}
}

func TestDeployRefusesLocalAppHostOnRemoteSupervisor(t *testing.T) {
	dir := t.TempDir()

	writeTestFile(t, filepath.Join(dir, "app.json"), `{"name":"notes","host":"notes.localhost"}`)

	err := deploy([]string{
		"--dir",
		dir,
		"--host",
		"https://wt.example.com",
		"--config",
		filepath.Join(dir, "missing.json"),
	})
	if err == nil {
		t.Fatal("deploy accepted a local app host on a remote supervisor")
	}

	if !strings.Contains(err.Error(), "app host") || !strings.Contains(err.Error(), "app_domain") {
		t.Errorf("error = %v, want app host guidance", err)
	}
}

func TestLocalHost(t *testing.T) {
	for value, want := range map[string]bool{
		"": false,
		"*.localhost": true,
		"127.0.0.2": true,
		"::1": true,
		"LOCALHOST.": true,
		"example.com": false,
		"http://127.0.0.1:8080": true,
		"http://[::1]:8080": true,
		"https://wt.example.com": false,
		"passport.localhost": true,
	} {
		if got := localHost(value); got != want {
			t.Errorf("localHost(%q) = %v, want %v", value, got, want)
		}
	}
}

func TestPrepareManifestAppliesAppDomain(t *testing.T) {
	cfg := &deployConfig{
		appDomain: "example.com",
	}
	m := manifest{
		Name: "notes",
		Host: "notes.localhost",
	}

	if err := prepareManifest(&m, cfg); err != nil {
		t.Fatal(err)
	}

	if m.Host != "notes.example.com" {
		t.Errorf("host = %q, want notes.example.com", m.Host)
	}
}

func TestPrepareManifestExplicitAppHostWins(t *testing.T) {
	m := manifest{
		Name: "notes",
		Host: "notes.localhost",
	}
	m.Host = "notes.dev.example"
	cfg := &deployConfig{
		appHost: "notes.dev.example",
		appDomain: "example.com",
	}

	if err := prepareManifest(&m, cfg); err != nil {
		t.Fatal(err)
	}

	if m.Host != "notes.dev.example" {
		t.Errorf("host = %q, want the explicit app host", m.Host)
	}
}
