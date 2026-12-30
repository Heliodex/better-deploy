package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAppDiskUsageAndQuota(t *testing.T) {
	const want int64 = int64(2 * 600 << 10)

	s := testSupervisor()
	s.cfg.stateDir = t.TempDir()
	a := &app{
		name: "demo",
		cfg: appConfig{
			DiskMB: 1,
		},
	}
	s.apps["demo"] = a
	data := make([]byte, 600<<10)
	dataDir := filepath.Join(s.cfg.stateDir, "demo")
	storageDir := filepath.Join(s.cfg.stateDir, ".storage", "demo")

	for _, dir := range []string{dataDir, storageDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(filepath.Join(dataDir, "blob"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(storageDir, "storage.db"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(storageDir, "changes.log"), make([]byte, 1<<20), 0o644); err != nil {
		t.Fatal(err)
	}

	bytes, entries, err := s.appDataUsage("demo")
	if err != nil {
		t.Fatal(err)
	}

	if bytes != want {
		t.Errorf("app data bytes = %d, want %d (changes.log must be excluded)", bytes, want)
	}

	if entries != 2 {
		t.Errorf("app data entries = %d, want 2 (blob and storage.db; changes.log is excluded)", entries)
	}

	if bytesOnly, err := s.appDataBytes("demo"); err != nil || bytesOnly != bytes {
		t.Errorf("appDataBytes = %d, %v, want %d", bytesOnly, err, bytes)
	}

	info := s.info(a)
	if info.DiskBytes != bytes {
		t.Errorf("info disk bytes = %d, want %d", info.DiskBytes, bytes)
	}

	if info.DiskLimitBytes != 1<<20 || !info.OverQuota {
		t.Errorf("quota = %d over = %v, want 1 MiB and over", info.DiskLimitBytes, info.OverQuota)
	}
}

func TestTreeBytesCountsHardlinksOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "blob")

	if err := os.WriteFile(path, make([]byte, 1_000), 0o644); err != nil {
		t.Fatal(err)
	}

	for i := range 3 {
		if err := os.Link(path, filepath.Join(dir, fmt.Sprintf("link-%d", i))); err != nil {
			t.Fatal(err)
		}
	}

	bytes, err := treeBytes(dir)
	if err != nil {
		t.Fatal(err)
	}

	if bytes != 1_000 {
		t.Errorf("bytes = %d, want 1000", bytes)
	}
}

func TestTrustedDiskQuotaStaysSoft(t *testing.T) {
	s := testSupervisor()
	s.cfg.stateDir = t.TempDir()
	a := &app{
		name: "demo",
		cfg: appConfig{
			DiskMB: 1,
		},
	}
	s.apps["demo"] = a
	dataDir := filepath.Join(s.cfg.stateDir, "demo")

	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dataDir, "blob"), make([]byte, 2<<20), 0o644); err != nil {
		t.Fatal(err)
	}

	if s.enforceDiskQuota(a) {
		t.Error("trusted mode must not stop an app for disk usage")
	}

	a.mu.Lock()

	retired := a.retired

	a.mu.Unlock()

	if retired {
		t.Error("trusted app was retired")
	}
}

func TestTrustedEntryQuotaStaysSoft(t *testing.T) {
	old := maxAppEntries
	maxAppEntries = 1

	defer func() {
		maxAppEntries = old
	}()

	s := testSupervisor()
	s.cfg.stateDir = t.TempDir()
	a := &app{
		name: "demo",
		cfg: appConfig{
			DiskMB: 1,
		},
	}
	s.apps["demo"] = a
	dataDir := filepath.Join(s.cfg.stateDir, "demo")

	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"one", "two"} {
		if err := os.WriteFile(filepath.Join(dataDir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if s.enforceDiskQuota(a) {
		t.Error("trusted mode must not stop an app for file count")
	}

	a.mu.Lock()

	retired := a.retired

	a.mu.Unlock()

	if retired {
		t.Error("trusted app was retired")
	}
}

func TestUntrustedDiskQuotaStopsApp(t *testing.T) {
	s := testSupervisor()
	s.cfg.tenantMode = tenantUntrusted
	s.cfg.stateDir = t.TempDir()
	a := &app{
		name: "demo",
		cfg: appConfig{
			DiskMB: 1,
		},
	}
	s.apps["demo"] = a
	dataDir := filepath.Join(s.cfg.stateDir, "demo")

	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dataDir, "blob"), make([]byte, 2<<20), 0o644); err != nil {
		t.Fatal(err)
	}

	if !s.enforceDiskQuota(a) {
		t.Fatal("expected the quota check to stop the app")
	}

	a.mu.Lock()

	retired, lastError, timer := a.retired, a.lastError, a.timer

	a.mu.Unlock()

	if !retired {
		t.Error("over-quota app was not retired")
	}

	if !strings.Contains(lastError, "disk quota exceeded") {
		t.Errorf("lastError = %q, want a disk quota message", lastError)
	}

	if timer != nil {
		t.Error("over-quota app kept a restart timer")
	}
}

func TestUntrustedEntryQuotaStopsApp(t *testing.T) {
	old := maxAppEntries
	maxAppEntries = 2

	defer func() {
		maxAppEntries = old
	}()

	s := testSupervisor()
	s.cfg.tenantMode = tenantUntrusted
	s.cfg.stateDir = t.TempDir()
	a := &app{
		name: "demo",
		cfg: appConfig{
			DiskMB: 1,
		},
	}
	s.apps["demo"] = a
	dataDir := filepath.Join(s.cfg.stateDir, "demo")

	if err := os.MkdirAll(filepath.Join(dataDir, "empty-dir"), 0o755); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"one", "two", "three"} {
		if err := os.WriteFile(filepath.Join(dataDir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if !s.enforceDiskQuota(a) {
		t.Fatal("expected the entry quota check to stop the app")
	}

	a.mu.Lock()

	retired, lastError := a.retired, a.lastError

	a.mu.Unlock()

	if !retired {
		t.Error("over-entry-quota app was not retired")
	}

	if !strings.Contains(lastError, "file count quota exceeded") {
		t.Errorf("lastError = %q, want a file count quota message", lastError)
	}
}

// churnFiles creates and removes files in dir until stop is called, so directory walks see entries vanish.
func churnFiles(t *testing.T, dir string) (stop func()) {
	t.Helper()

	for i := range 1_000 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("kept-%d", i)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	quit := make(chan struct{})

	var wg sync.WaitGroup

	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-quit:
				return
			default:
			}

			_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("temp-%d", i%200)), nil, 0o644)
			_ = os.Remove(filepath.Join(dir, fmt.Sprintf("temp-%d", (i+100)%200)))
		}
	})

	return func() {
		close(quit)
		wg.Wait()
	}
}

func TestWalkUsageIgnoresVanishingFiles(t *testing.T) {
	dir := t.TempDir()

	defer churnFiles(t, dir)()

	for range 50 {
		var bytes, entries int64

		if err := walkUsage(dir, &bytes, &entries); err != nil {
			t.Fatal(err)
		}

		if bytes != 1_000 {
			t.Fatalf("bytes = %d, want 1000", bytes)
		}
	}
}
