package main

import (
	"encoding/json/v2"
	"net/http"
	"strings"
	"sync"
	"time"
)

type (
	loginAttempt struct {
		failures int
		firstFailure, blockedUntil time.Time
	}

	// loginLimiter rate-limits failed token attempts by remote host. The supervisor is normally single-operator, so an in-memory window is enough and resets on restart.
	loginLimiter struct {
		mu sync.Mutex
		attempts map[string]loginAttempt
		overflow loginAttempt
	}

	loginRequest struct {
		Token string `json:"token"`
	}
)

const (
	authCookieMaxAge = 365 * 24 * 60 * 60
	loginMaxFailures = 5
	loginWindow = time.Minute
	loginLockout = time.Minute

	// loginMaxTrackedAddresses triggers pruning so unauthenticated requests from many addresses cannot grow the limiter without bound.
	loginMaxTrackedAddresses = 10_000
)

func nextLoginAttempt(attempt loginAttempt, now time.Time) loginAttempt {
	if attempt.firstFailure.IsZero() || now.Sub(attempt.firstFailure) > loginWindow {
		attempt = loginAttempt{
			firstFailure: now,
		}
	}

	attempt.failures++

	if attempt.failures >= loginMaxFailures {
		attempt.blockedUntil = now.Add(loginLockout)
	}

	return attempt
}

// allow reports whether another attempt is permitted and how long to wait when it is not.
func (l *loginLimiter) allow(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()

	defer l.mu.Unlock()

	if len(l.attempts) >= loginMaxTrackedAddresses {
		l.pruneLocked(now)
	}

	attempt, tracked := l.attempts[key]
	usingOverflow := !tracked && !l.overflow.firstFailure.IsZero()

	if usingOverflow {
		attempt = l.overflow
	}

	if attempt.blockedUntil.After(now) {
		return false, attempt.blockedUntil.Sub(now)
	}

	if !attempt.firstFailure.IsZero() && now.Sub(attempt.firstFailure) > loginWindow {
		if usingOverflow {
			l.overflow = loginAttempt{}
		} else {
			delete(l.attempts, key)
		}
	}

	return true, 0
}

// pruneLocked drops windows that have expired without a live lockout, so one-off addresses do not accumulate. The caller holds the lock.
func (l *loginLimiter) pruneLocked(now time.Time) {
	for key, attempt := range l.attempts {
		if attempt.blockedUntil.After(now) || now.Sub(attempt.firstFailure) <= loginWindow {
			continue
		}

		delete(l.attempts, key)
	}

	if !l.overflow.blockedUntil.After(now) && now.Sub(l.overflow.firstFailure) > loginWindow {
		l.overflow = loginAttempt{}
	}
}

// fail records one failed attempt and starts a lockout at the threshold.
func (l *loginLimiter) fail(key string, now time.Time) {
	l.mu.Lock()

	defer l.mu.Unlock()

	_, tracked := l.attempts[key]

	if !tracked && len(l.attempts) >= loginMaxTrackedAddresses {
		l.pruneLocked(now)
	}

	if _, tracked = l.attempts[key]; !tracked && (len(l.attempts) >= loginMaxTrackedAddresses || !l.overflow.firstFailure.IsZero()) {
		l.overflow = nextLoginAttempt(l.overflow, now)
		return
	}

	l.attempts[key] = nextLoginAttempt(l.attempts[key], now)
}

// reset clears an address's failure window after a successful login.
func (l *loginLimiter) reset(key string) {
	l.mu.Lock()

	defer l.mu.Unlock()

	if _, tracked := l.attempts[key]; tracked {
		delete(l.attempts, key)
		return
	}

	l.overflow = loginAttempt{}
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{
		attempts: map[string]loginAttempt{},
	}
}

// handleLogin checks the token or scoped credential and issues the admin cookie. The panel still sends a bearer token for its own requests, but EventSource can only use the cookie.
func (s *supervisor) handleLogin(w http.ResponseWriter, r *http.Request) {
	limiter := s.loginGuard("operator")
	key := s.loginKey(r)
	now := time.Now()

	if allowed, wait := limiter.allow(key, now); !allowed {
		writeRetryAfter(w, wait)
		s.appendAudit(authIdentity{
			Name: "anonymous",
		}, r, "login.failed", "", http.StatusTooManyRequests, "too many attempts")
		writeError(w, http.StatusTooManyRequests, "too many login attempts; try again later")

		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxConfigRequestBytes)

	var req loginRequest

	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		limiter.fail(key, now)
		s.appendAudit(authIdentity{
			Name: "anonymous",
		}, r, "login.failed", "", http.StatusBadRequest, err.Error())
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())

		return
	}

	token := strings.TrimSpace(req.Token)
	identity := anonymousAdmin()

	if s.authRequired() {
		var ok bool

		identity, ok = s.identityForToken(token)

		if !ok {
			limiter.fail(key, now)
			s.appendAudit(authIdentity{
				Name: "anonymous",
			}, r, "login.failed", "", http.StatusUnauthorized, "invalid token")
			writeError(w, http.StatusUnauthorized, "invalid token")

			return
		}
	} else {
		token = ""
	}

	limiter.reset(key)
	w.Header().Set("Cache-Control", "no-store")
	s.setAuthCookie(w, r, token, authCookieMaxAge)
	s.appendAudit(identity, r, "login", "", http.StatusNoContent, "")
	w.WriteHeader(http.StatusNoContent)
}

// handleLogout clears the panel cookie.
func (s *supervisor) handleLogout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s.setAuthCookie(w, r, "", -1)
	w.WriteHeader(http.StatusNoContent)
}
