package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestParallelLoginsShareTheFailureLimit(t *testing.T) {
	s, _, _ := testIdentitySupervisor(t)

	var (
		wg sync.WaitGroup
		checked atomic.Int64
	)

	for range 30 {
		wg.Go(func() {
			rec := httptest.NewRecorder()

			s.handleIdentityLogin(rec, httptest.NewRequest(http.MethodPost, identityAppPrefix+"/login", strings.NewReader(`{"email":"ada@example.com","password":"wrong password"}`)))

			if rec.Code == http.StatusUnauthorized {
				checked.Add(1)
			}
		})
	}

	wg.Wait()

	if got := checked.Load(); got != loginMaxFailures {
		t.Errorf("%d parallel guesses were checked, want %d", got, loginMaxFailures)
	}
}
