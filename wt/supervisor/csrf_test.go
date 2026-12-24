package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAdminCSRFGuardAllowsSameOriginFetch(t *testing.T) {
	s := testSupervisor()
	req := httptest.NewRequest(http.MethodPost, "http://supervisor.example.com/logout", nil)

	req.AddCookie(&http.Cookie{
		Name: authCookieName,
		Value: "secret",
	})
	req.Header.Set("Sec-Fetch-Site", "same-origin")

	res := httptest.NewRecorder()

	s.adminHandler().ServeHTTP(res, req)

	if res.Code != http.StatusNoContent {
		t.Errorf("same-origin fetch = %d, want 204", res.Code)
	}
}

func TestAdminCSRFGuardAllowsSameOriginRequest(t *testing.T) {
	s := testSupervisor()
	req := httptest.NewRequest(http.MethodPost, "http://supervisor.example.com/logout", nil)

	req.AddCookie(&http.Cookie{
		Name: authCookieName,
		Value: "secret",
	})
	req.Header.Set("Origin", "http://supervisor.example.com")

	res := httptest.NewRecorder()

	s.adminHandler().ServeHTTP(res, req)

	if res.Code != http.StatusNoContent {
		t.Fatalf("same-origin POST = %d: %s", res.Code, res.Body.String())
	}
}

func TestAdminCSRFGuardRejectsSameSiteFetch(t *testing.T) {
	s := testSupervisor()
	req := httptest.NewRequest(http.MethodPost, "http://supervisor.example.com/logout", nil)

	req.Header.Set("Sec-Fetch-Site", "same-site")

	res := httptest.NewRecorder()

	s.adminHandler().ServeHTTP(res, req)

	if res.Code != http.StatusForbidden {
		t.Errorf("same-site POST = %d, want 403", res.Code)
	}
}

func TestAdminCSRFGuardRejectsSiblingOrigin(t *testing.T) {
	s := testSupervisor()
	req := httptest.NewRequest(http.MethodPost, "http://supervisor.example.com/logout", nil)

	req.AddCookie(&http.Cookie{
		Name: authCookieName,
		Value: "secret",
	})
	req.Header.Set("Origin", "http://app.example.com")

	res := httptest.NewRecorder()

	s.adminHandler().ServeHTTP(res, req)

	if res.Code != http.StatusForbidden {
		t.Fatalf("sibling-origin POST = %d, want 403", res.Code)
	}

	if cookies := res.Result().Cookies(); len(cookies) != 0 {
		t.Errorf("blocked request changed cookies: %+v", cookies)
	}
}

func TestAdminCSRFGuardRequiresOriginForCookieMutation(t *testing.T) {
	s := testSupervisor()
	req := httptest.NewRequest(http.MethodPost, "http://supervisor.example.com/logout", nil)

	req.AddCookie(&http.Cookie{
		Name: authCookieName,
		Value: "secret",
	})

	res := httptest.NewRecorder()

	s.adminHandler().ServeHTTP(res, req)

	if res.Code != http.StatusForbidden {
		t.Errorf("cookie POST without origin = %d, want 403", res.Code)
	}
}

func TestTokenlessAdminAllowsLoopbackHost(t *testing.T) {
	s := testSupervisor()
	s.cfg.token = ""
	req := httptest.NewRequest(http.MethodPost, "http://localhost/logout", nil)

	req.Header.Set("Origin", "http://localhost")

	res := httptest.NewRecorder()

	s.adminHandler().ServeHTTP(res, req)

	if res.Code != http.StatusNoContent {
		t.Errorf("tokenless localhost request = %d, want 204", res.Code)
	}
}

func TestTokenlessAdminRejectsRebindingHost(t *testing.T) {
	s := testSupervisor()
	s.cfg.token = ""
	req := httptest.NewRequest(http.MethodPost, "http://attacker.example.com/logout", nil)

	req.Header.Set("Origin", "http://attacker.example.com")

	res := httptest.NewRecorder()

	s.adminHandler().ServeHTTP(res, req)

	if res.Code != http.StatusMisdirectedRequest {
		t.Errorf("tokenless request for attacker host = %d, want 421", res.Code)
	}
}
