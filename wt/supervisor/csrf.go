package main

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

func sameRequestOrigin(s *supervisor, r *http.Request, value string) bool {
	origin, err := url.Parse(value)
	if err != nil || origin.User != nil || origin.Opaque != "" || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" {
		return false
	}

	if origin.Scheme != "http" && origin.Scheme != "https" || origin.Host == "" {
		return false
	}

	info := s.forwardedInfo(r)

	return strings.EqualFold(origin.Scheme, info.Proto) && strings.EqualFold(origin.Host, info.Authority)
}

func safeRequestMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	default:
		return false
	}
}

func (s *supervisor) adminHostAllowed(r *http.Request) bool {
	if s.authRequired() {
		return true
	}

	host := s.effectiveHost(r)
	if host == "localhost" {
		return true
	}

	ip := net.ParseIP(strings.Trim(host, "[]"))

	return ip != nil && ip.IsLoopback()
}

func (s *supervisor) adminHostGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.adminHostAllowed(r) {
			http.Error(w, "admin host must be loopback when authentication is disabled", http.StatusMisdirectedRequest)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// adminCSRFGuard blocks unsafe browser requests from other origins, including sibling app hosts that are same-site.
func (s *supervisor) adminCSRFGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if safeRequestMethod(r.Method) {
			next.ServeHTTP(w, r)
			return
		}

		if origin := r.Header.Get("Origin"); origin != "" {
			if !sameRequestOrigin(s, r, origin) {
				http.Error(w, "cross-origin request blocked", http.StatusForbidden)
				return
			}

			next.ServeHTTP(w, r)

			return
		}

		if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
			if site != "same-origin" {
				http.Error(w, "cross-origin request blocked", http.StatusForbidden)
				return
			}

			next.ServeHTTP(w, r)

			return
		}

		if _, err := r.Cookie(authCookieName); err == nil && r.Header.Get("Authorization") == "" {
			http.Error(w, "origin required for cookie-authenticated request", http.StatusForbidden)
			return
		}

		next.ServeHTTP(w, r)
	})
}
