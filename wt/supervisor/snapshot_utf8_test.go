package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSnapshotSurvivesInvalidErrorText(t *testing.T) {
	s := testSupervisor()
	s.apps["demo"] = &app{
		name: "demo",
		lastError: "bad \xff text",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)

	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/events", nil).WithContext(ctx)

	req.Header.Set("Authorization", "Bearer secret")

	rec := httptest.NewRecorder()

	s.handleEvents(rec, req)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"demo"`) {
		t.Errorf("events = %d %s, want a snapshot", rec.Code, rec.Body.String())
	}

	if got := s.info(s.apps["demo"]).LastError; !utf8.ValidString(got) {
		t.Errorf("last error %q is not valid UTF-8", got)
	}
}

func TestTrimMessageKeepsWholeRunes(t *testing.T) {
	if got := trimMessage([]byte("x" + strings.Repeat("é", 400))); !utf8.ValidString(got) || len(got) > 200 {
		t.Errorf("trimmed message = %q (%d bytes)", got, len(got))
	}
}
