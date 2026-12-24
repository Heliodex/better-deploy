package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// startTestWatch runs one watch loop against a fake supervisor with a short poll interval, and stops it with the test.
func startTestWatch(t *testing.T, dir string, watch func(*deployConfig, <-chan struct{})) {
	t.Helper()

	interval := devWatchInterval
	devWatchInterval = 20 * time.Millisecond

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	done := make(chan struct{})
	stopped := make(chan struct{})

	go func() {
		defer close(stopped)

		watch(&deployConfig{
			dir: dir,
			host: server.URL,
		}, done)
	}()

	t.Cleanup(func() {
		close(done)
		<-stopped
		server.Close()

		devWatchInterval = interval
	})

	// Give the loop time to take its first snapshot before the test edits anything.
	time.Sleep(500 * time.Millisecond)
}

func TestWatchBuildsOncePerSave(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(t.TempDir(), "log")

	// The build rewrites every kind of generated file and then fails, so the cache cannot hide a retrigger.
	writeTestFile(t, filepath.Join(dir, "app.json"), `{"name":"demo","runtime":"native","build_native":"echo built >> `+log+`; mkdir -p contract/schemas; for f in main contract/contract.gen.go contract/schemas/a.json api.gen.ts .wt-build.json; do date +%N > $f; done; exit 1"}`)
	writeTestFile(t, filepath.Join(dir, "main.go"), "one")
	startTestWatch(t, dir, watchDev)
	writeTestFile(t, filepath.Join(dir, "main.go"), "second")

	for deadline := time.Now().Add(20 * time.Second); !fileExists(log) && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
	}

	// Leave room for a second build to start.
	time.Sleep(4 * devRebuildDelay)

	if got := strings.Count(readTestFile(t, log), "built"); got != 1 {
		t.Errorf("one save ran %d builds, want 1", got)
	}
}


func TestWatchComponentKeepsEditsSavedDuringBuild(t *testing.T) {
	dir := t.TempDir()

	writeTestFile(t, filepath.Join(dir, "app.json"), `{"name":"demo","runtime":"native","build_native":"cp main.go main; if [ ! -f .wt-edited ]; then touch .wt-edited; echo saved-during-build > main.go; fi"}`)
	writeTestFile(t, filepath.Join(dir, "main.go"), "one")
	startTestWatch(t, dir, func(cfg *deployConfig, done <-chan struct{}) {
		watchComponent(cfg, nil, done)
	})
	writeTestFile(t, filepath.Join(dir, "main.go"), "second")

	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if data, err := os.ReadFile(filepath.Join(dir, "main")); err == nil && string(data) == "saved-during-build\n" {
			return
		}
	}

	if got := readTestFile(t, filepath.Join(dir, "main")); got != "saved-during-build\n" {
		t.Errorf("main = %q, want the edit saved during the build", got)
	}
}

func TestDevSourceStateIgnoresOutputs(t *testing.T) {
	dir := t.TempDir()
	write := func(name string) {
		t.Helper()

		path := filepath.Join(dir, name)

		if err := os.MkdirAll(filepath.Dir(path), privateDirMode); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(name), privateFileMode); err != nil {
			t.Fatal(err)
		}
	}

	write("main.go")
	write("main.wasm")
	write("main.cwasm")
	write("artefact.json")
	write("static/index.html")
	write("node_modules/pkg/index.js")

	state, err := devSourceState(dir)
	if err != nil {
		t.Fatal(err)
	}

	if len(state) != 1 {
		t.Fatalf("state = %v, want only main.go", state)
	}

	if _, ok := state[filepath.Join(dir, "main.go")]; !ok {
		t.Errorf("state missing main.go: %v", state)
	}

	write("main.go")

	next, err := devSourceState(dir)
	if err != nil {
		t.Fatal(err)
	}

	if !devSourcesChanged(state, next) {
		t.Error("editing a source file was not detected")
	}

	write("static/other.html")

	after, err := devSourceState(dir)
	if err != nil {
		t.Fatal(err)
	}

	if devSourcesChanged(next, after) {
		t.Error("static output triggered a rebuild")
	}
}
