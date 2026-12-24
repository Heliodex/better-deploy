package main

import (
	"context"
	"database/sql"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// holdStorageConn keeps a storage operation such as a long migration running for the app until the test ends.
func holdStorageConn(t *testing.T, s *storageServer, app string) {
	t.Helper()

	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})

	go func() {
		defer close(done)

		if err := s.withConn(context.Background(), app, func(*sql.Conn) error {
			close(started)
			<-release

			return nil
		}); err != nil {
			t.Error(err)
		}
	}()

	<-started

	t.Cleanup(func() {
		close(release)
		<-done
	})
}

func requireFinishes(t *testing.T, what string, fn func()) {
	t.Helper()

	done := make(chan struct{})

	go func() {
		defer close(done)

		fn()
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("%s is blocked", what)
	}
}

func TestUnchangedQuotaDoesNotWaitForQueries(t *testing.T) {
	t.Parallel()

	s := newTestStorage(t)
	s.setQuota("demo", 1<<20)

	holdStorageConn(t, s, "demo")
	requireFinishes(t, "setting the same quota", func() {
		s.setQuota("demo", 1<<20)
	})
}

// TestRestoreWithSessionsOpening restores repeatedly while other requests keep opening sessions.
func TestRestoreWithSessionsOpening(t *testing.T) {
	t.Parallel()

	s := newTestStorage(t)

	if status, body := storagePost(t, s, "demo", "/v1/exec", map[string]any{"sql": `create table items (value text)`}); status != http.StatusOK {
		t.Fatalf("create: %d %s", status, body)
	}

	snapshot := filepath.Join(t.TempDir(), "snapshot.db")

	if err := s.backupTo(t.Context(), "demo", snapshot); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})

	var wg sync.WaitGroup

	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					storagePost(t, s, "demo", "/v1/sessions", map[string]any{})
				}
			}
		})
	}

	for range 20 {
		if err := s.restoreFrom(t.Context(), "demo", snapshot); err != nil {
			t.Errorf("restore: %v", err)
			break
		}
	}

	close(stop)
	s.closeSessionsFor("demo")
	wg.Wait()
}

func TestDatabaseLocksArePerApp(t *testing.T) {
	t.Parallel()

	s := newTestStorage(t)
	snapshot := filepath.Join(t.TempDir(), "snapshot.db")

	if err := s.backupTo(t.Context(), "other", snapshot); err != nil {
		t.Fatal(err)
	}

	holdStorageConn(t, s, "busy")

	requireFinishes(t, "another app's quota change and restore", func() {
		s.setQuota("other", 1<<20)

		if err := s.restoreFrom(t.Context(), "other", snapshot); err != nil {
			t.Error(err)
		}

		if status, body := storagePost(t, s, "other", "/v1/query", map[string]any{"sql": `select 1`}); status != http.StatusOK {
			t.Errorf("query: %d %s", status, body)
		}
	})
}
