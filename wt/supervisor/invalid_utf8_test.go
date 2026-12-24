package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestInvalidUTF8IsRecorded covers app- and client-controlled bytes that JSON encoding rejects by default.
func TestInvalidUTF8IsRecorded(t *testing.T) {
	t.Parallel()
	t.Run("logs", func(t *testing.T) {
		t.Parallel()

		logs, err := newAppLog(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}

		defer logs.close()

		if _, err := logs.Write([]byte("before \xff after\n")); err != nil {
			t.Fatal(err)
		}

		a := &app{
			name: "demo",
			logs: logs,
		}
		s := &supervisor{}
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)

		defer cancel()

		stream := httptest.NewRecorder()

		s.handleLogStream(stream, httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil), a)

		export := httptest.NewRecorder()

		s.handleLogExport(export, httptest.NewRequest(http.MethodGet, "/?format=jsonl", nil), a)

		for name, body := range map[string]string{"stream": stream.Body.String(), "export": export.Body.String()} {
			if !strings.Contains(body, "before") || !strings.Contains(body, "after") {
				t.Errorf("%s lost the line: %q", name, body)
			}
		}
	})
	t.Run("audit", func(t *testing.T) {
		t.Parallel()

		audit, err := newAuditStore(filepath.Join(t.TempDir(), "audit", "audit.log"))
		if err != nil {
			t.Fatal(err)
		}

		if err := audit.append(auditEntry{
			Action: "delete",
			RequestID: "\xff",
		}); err != nil {
			t.Fatal(err)
		}

		if entries, err := audit.tail(1); err != nil || len(entries) != 1 {
			t.Fatalf("entries %v, err %v", entries, err)
		}
	})
	t.Run("changes", func(t *testing.T) {
		t.Parallel()

		s := &storageServer{
			dir: t.TempDir(),
		}

		s.logChanges("demo", []storageChange{
			{
				SQL: "insert into notes values (1)",
				RequestID: "\xff",
			},
		})

		if changes, err := s.recentChanges("demo", 1); err != nil || len(changes) != 1 {
			t.Fatalf("changes %v, err %v", changes, err)
		}
	})
	t.Run("jobs", func(t *testing.T) {
		t.Parallel()

		store, err := newJobStore(newJobManager("", &supervisor{}), "demo", filepath.Join(t.TempDir(), "jobs", "demo.json"), 1)
		if err != nil {
			t.Fatal(err)
		}

		store.jobs = []appJob{
			{
				ID: "one",
				Path: "/",
				Status: jobStatusFailed,
				LastError: "500 \xff",
			},
		}

		if err := store.saveLocked(); err != nil {
			t.Fatal(err)
		}
	})
}
