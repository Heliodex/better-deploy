package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// restoreFixture returns a running app with one snapshot that includes /data. Its directory has no component, so a restart attempt is visible as an error.
func restoreFixture(t *testing.T) (*supervisor, string) {
	t.Helper()

	storage, backups := testBackupManager(t)
	s := testSupervisor()
	s.storage, s.backups = storage, backups

	createItems(t, storage, storage.tokenFor("notes"))

	data := filepath.Join(backups.dataDir, "notes")

	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(data, "a.txt"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}

	info, err := backups.create(context.Background(), "notes")
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sleep", "60")

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	a := &app{
		name: "notes",
		dir: t.TempDir(),
		cmd: cmd,
		done: make(chan struct{}),
		ready: true,
	}
	s.apps["notes"] = a

	go func() {
		_ = cmd.Wait()

		a.mu.Lock()

		a.exited = true

		a.mu.Unlock()
		close(a.done)
	}()

	return s, info.Name
}

func TestRestoreIgnoresClientDisconnectAfterStop(t *testing.T) {
	s, name := restoreFixture(t)
	ctx, cancel := context.WithCancel(context.Background())

	cancel()

	rec := httptest.NewRecorder()

	s.restoreBackupLocked(ctx, rec, "notes", name)

	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "data restored but app did not restart") {
		t.Errorf("restore = %d %s, want a completed restore and a restart attempt", rec.Code, rec.Body.String())
	}
}

func TestRestoreFailureRestartsApp(t *testing.T) {
	s, name := restoreFixture(t)

	tree := s.backups.treePath("notes")

	if err := os.Remove(tree); err != nil {
		t.Fatal(err)
	}

	// A directory in place of the snapshot tree fails the restore after the app has stopped.
	if err := os.Mkdir(tree, 0o755); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()

	if s.restoreBackupLocked(context.Background(), rec, "notes", name) {
		t.Fatal("restore succeeded without a snapshot tree")
	}

	if !strings.Contains(rec.Body.String(), "app did not restart") {
		t.Errorf("restore = %d %s, want a restart attempt after the failure", rec.Code, rec.Body.String())
	}
}
