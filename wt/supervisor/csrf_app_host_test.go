package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCSRFGuardCoversOnlyAdminHost(t *testing.T) {
	s := testSupervisor()

	backendApp(t, s, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), appConfig{})

	for _, tc := range []struct {
		url string
		want int
	}{
		{
			url: "http://demo.localhost/oauth/callback",
			want: http.StatusNoContent,
		},
		{
			url: "http://127.0.0.1/apps/demo/restart",
			want: http.StatusForbidden,
		},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.url, strings.NewReader("a=b"))

		req.Header.Set("Origin", "https://idp.example.org")

		rec := httptest.NewRecorder()

		s.handler().ServeHTTP(rec, req)

		if rec.Code != tc.want {
			t.Errorf("cross-origin POST %s = %d %s, want %d", tc.url, rec.Code, rec.Body.String(), tc.want)
		}
	}
}
