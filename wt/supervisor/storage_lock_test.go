package main

import (
	"context"
	"database/sql"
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
