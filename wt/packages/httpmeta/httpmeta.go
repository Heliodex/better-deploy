// Package httpmeta derives the standard net/http request view from the Spin and forwarded headers, and classifies request hosts.
package httpmeta

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// IncomingTarget returns the scheme, authority, path and client address a WASI HTTP request should expose to a net/http handler.
func IncomingTarget(pathWithQuery string, headers http.Header) (scheme, host, path, remote string) {
	scheme = headers.Get("X-Forwarded-Proto")
	host = headers.Get("Host")

	if host == "" {
		host = headers.Get("X-Forwarded-Host")
	}

	path = pathWithQuery

	if full := headers.Get("Spin-Full-Url"); full != "" {
		if parsed, err := url.Parse(full); err == nil {
			if parsed.Scheme != "" {
				scheme = parsed.Scheme
			}

			if parsed.Host != "" {
				host = parsed.Host
			}

			if parsed.Path != "" || parsed.RawQuery != "" {
				path = parsed.RequestURI()
			}
		}
	}

	if scheme == "" {
		scheme = "http"
	}

	remote = headers.Get("Spin-Client-Addr")

	if remote == "" {
		if forwarded := headers.Get("X-Forwarded-For"); forwarded != "" {
			remote = strings.TrimSpace(strings.Split(forwarded, ",")[0])
		}
	}

	return scheme, host, path, remote
}

// hostname strips a port from a Host or authority.
func hostname(host string) string {
	if name, _, err := net.SplitHostPort(host); err == nil {
		return name
	}

	return host
}

// LoopbackHost reports whether a host is a local development name.
func LoopbackHost(host string) bool {
	name := strings.Trim(strings.ToLower(hostname(host)), "[]")

	return name == "localhost" || strings.HasSuffix(name, ".localhost") || name == "127.0.0.1" || name == "::1"
}
