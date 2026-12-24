package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestIdentityChangeNeedsRestart(t *testing.T) {
	cfg := appConfig{
		Host: "demo.localhost",
	}
	next := cfg
	next.Identity = identityModePlatform
	a := &app{
		digest: "digest",
		cfg: cfg,
		cmd: &exec.Cmd{},
	}

	if canDeployStatic(a, "digest", next) {
		t.Error("an identity change was deployed without restarting the process")
	}

	if !configRestartRequired(cfg, next) {
		t.Error("an identity change did not report restart_required")
	}
}

func TestInstallStaticAppliesJobConcurrency(t *testing.T) {
	s := testSupervisor()
	s.jobs = newJobManager(t.TempDir(), s)

	defer s.jobs.close()

	source := t.TempDir()

	if err := os.WriteFile(filepath.Join(source, "app.json"), []byte(`{"name":"demo"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	a := &app{
		name: "demo",
		dir: t.TempDir(),
		cfg: appConfig{
			Name: "demo",
			Host: "demo.localhost",
			JobConcurrency: 1,
		},
	}

	s.register(a)

	next := a.cfg
	next.JobConcurrency = 3

	if err := s.installStatic(a, next, source); err != nil {
		t.Fatal(err)
	}

	store := s.jobs.stores["demo"]

	store.mu.Lock()

	defer store.mu.Unlock()

	if store.concurrency != 3 {
		t.Errorf("job concurrency = %d, want 3", store.concurrency)
	}
}
