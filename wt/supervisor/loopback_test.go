package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func serverPort(t *testing.T, server *httptest.Server) int {
	t.Helper()

	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	port, err := strconv.Atoi(target.Port())
	if err != nil {
		t.Fatal(err)
	}

	return port
}

// TestLoopbackCallsDoNotFollowRedirects keeps an app from steering supervisor requests past its own egress rules.
func TestLoopbackCallsDoNotFollowRedirects(t *testing.T) {
	t.Parallel()

	var hits atomic.Int64

	victim := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		hits.Add(1)
	}))

	defer victim.Close()

	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, victim.URL, http.StatusTemporaryRedirect)
	}))

	defer redirecting.Close()

	a := &app{
		name: "demo",
		port: serverPort(t, redirecting),
		cfg: appConfig{
			Schedule: []scheduleConfig{
				{
					Every: "1s",
					Path: "/tick",
				},
			},
		},
	}
	s := &supervisor{
		apps: map[string]*app{"demo": a},
	}

	store, err := newJobStore(newJobManager("", s), "demo", filepath.Join(t.TempDir(), "jobs", "demo.json"), 1)
	if err != nil {
		t.Fatal(err)
	}

	job, _, err := store.enqueue(jobEnqueueRequest{
		Path: "/run",
		MaxAttempts: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	if !store.dispatch() {
		t.Fatal("job was not dispatched")
	}

	s.startSchedule(a)

	defer s.stopSchedule(a)

	for deadline := time.Now().Add(5 * time.Second); ; {
		got, _ := store.get(job.ID)

		a.mu.Lock()

		run := a.scheduleRunsLocked()[0]

		a.mu.Unlock()

		if got.Status == jobStatusDead && run.Failures > 0 {
			if got.StatusCode != http.StatusTemporaryRedirect || run.Status != http.StatusTemporaryRedirect {
				t.Fatalf("job status %d, schedule status %d", got.StatusCode, run.Status)
			}

			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("job %+v, schedule %+v", got, run)
		}

		time.Sleep(20 * time.Millisecond)
	}

	if hits.Load() != 0 {
		t.Fatalf("redirect target received %d requests", hits.Load())
	}
}
