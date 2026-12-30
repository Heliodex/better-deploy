package main

import "testing"

func TestParseServePort(t *testing.T) {
	cases := map[string]struct {
		port int
		ok bool
	}{
		" Serving HTTP on http://127.0.0.1:8080/": {
			port: 8_080,
			ok: true,
		},
		"Serving HTTP on http://0.0.0.0:8080/": {
			port: 0,
			ok: false,
		},
		"Serving HTTP on http://127.0.0.1:32773/": {
			port: 32_773,
			ok: true,
		},
		"Serving HTTP on http://127.0.0.1:8080": {
			port: 8_080,
			ok: true,
		},
		"Serving HTTP on http://127.0.0.1:nope/": {
			port: 0,
			ok: false,
		},
		"unrelated output": {
			port: 0,
			ok: false,
		},
	}

	for line, want := range cases {
		if port, ok := parseServePort(line); port != want.port || ok != want.ok {
			t.Errorf("parseServePort(%q) = %d, %v; want %d, %v", line, port, ok, want.port, want.ok)
		}
	}
}
