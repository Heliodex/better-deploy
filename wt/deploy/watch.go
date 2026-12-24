package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type devFileState struct {
	modified time.Time
	size int64
}

var (
	// devIgnoredDirs hold build output and dependency trees, so a rebuild does not immediately trigger another one.
	devIgnoredDirs = map[string]struct{}{
		".git": {},
		".svelte-kit": {},
		"build": {},
		"dist": {},
		"node_modules": {},
		"static": {},
		"target": {},
	}
	devIgnoredFiles = map[string]struct{}{"artefact.json": {}, "main": {}, "main.wasm": {}}
)

// devWatchInterval spaces the source scans. Tests stub it down.
var devWatchInterval = time.Second

// devIgnoredDir reports whether a directory holds dependencies or files that a build writes.
func devIgnoredDir(path string) bool {
	name := filepath.Base(path)
	_, ignored := devIgnoredDirs[name]

	return ignored || strings.HasPrefix(name, ".wt-") || name == "schemas" && filepath.Base(filepath.Dir(path)) == "contract"
}

// devIgnoredFile reports whether a file is written by a build, including the .wt- caches and temporary scripts.
func devIgnoredFile(name string) bool {
	if _, ignored := devIgnoredFiles[name]; ignored || strings.HasPrefix(name, ".wt-") {
		return true
	}

	return slices.ContainsFunc([]string{".cwasm", ".cwasm.stale", ".gen.go", ".gen.ts", ".tar.gz"}, func(suffix string) bool {
		return strings.HasSuffix(name, suffix)
	})
}

// addDevFile records one watched path when it is a regular file.
func addDevFile(state map[string]devFileState, path string) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return
	}

	state[path] = devFileState{
		modified: info.ModTime(),
		size: info.Size(),
	}
}

// addDevTree records the source files under root, ignoring build output, dependencies and any directory name in skip.
func addDevTree(state map[string]devFileState, root string, skip ...string) error {
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}

			return err
		}

		if entry.IsDir() {
			if path != root && (devIgnoredDir(path) || slices.Contains(skip, entry.Name())) {
				return filepath.SkipDir
			}

			return nil
		}

		if !devIgnoredFile(entry.Name()) {
			addDevFile(state, path)
		}

		return nil
	})
}

// componentSourceState tracks component inputs plus explicit dev.watch paths.
// The frontend directory is skipped because Vite owns those changes.
func componentSourceState(root string, extra []string) (map[string]devFileState, error) {
	state := map[string]devFileState{}

	if err := addDevTree(state, root, "web"); err != nil {
		return nil, err
	}

	for _, value := range extra {
		path := filepath.Join(root, value)

		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			addDevFile(state, path)
			continue
		}

		if err := addDevTree(state, path); err != nil {
			return nil, err
		}
	}

	return state, nil
}

// devSourceState records every source file under root.
func devSourceState(root string) (map[string]devFileState, error) {
	state := map[string]devFileState{}

	return state, addDevTree(state, root)
}

// devSourcesChanged reports whether any watched file changed size or modification time.
func devSourcesChanged(previous, next map[string]devFileState) bool {
	if len(previous) != len(next) {
		return true
	}

	for path, state := range next {
		if before, ok := previous[path]; !ok || !before.modified.Equal(state.modified) || before.size != state.size {
			return true
		}
	}

	return false
}

// watchSources rebuilds and redeploys the app when scan reports a change, until done closes. The label names the watched part in messages.
func watchSources(cfg *deployConfig, label string, scan func() (map[string]devFileState, error), done <-chan struct{}) {
	previous, err := scan()
	if err != nil {
		fmt.Fprintf(os.Stderr, "dev: %s watch: %v\n", label, err)
		return
	}

	ticker := time.NewTicker(devWatchInterval)

	defer ticker.Stop()

	for {
		select {
		case <-done:
			return
		case <-ticker.C:
		}

		next, err := scan()
		if err != nil {
			fmt.Fprintf(os.Stderr, "dev: %s watch: %v\n", label, err)
			continue
		}

		if !devSourcesChanged(previous, next) {
			continue
		}

		// Let a build tool that is still writing its source files settle before rebuilding.
		time.Sleep(devRebuildDelay)

		// The snapshot is taken before the build, so an edit saved while it runs triggers another one.
		previous, _ = scan()

		fmt.Fprintf(os.Stderr, "dev: %s change, rebuilding\n", label)

		m, data, status, err := buildBundle(cfg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "dev: %s rebuild failed: %v\n", label, err)
			continue
		}

		printBuildStatus(status)

		if err := upload(cfg, m, data); err != nil {
			fmt.Fprintf(os.Stderr, "dev: %s redeploy failed: %v\n", label, err)
			continue
		}

		fmt.Printf("dev: redeployed %s at %s/\n", m.Name, cfg.host)
	}
}

// watchComponent rebuilds only the wasm component and leaves the Vite dev server running.
func watchComponent(cfg *deployConfig, extra []string, done <-chan struct{}) {
	watchSources(cfg, "component", func() (map[string]devFileState, error) {
		return componentSourceState(cfg.dir, extra)
	}, done)
}

// watchDev rebuilds the whole app when any source file changes.
func watchDev(cfg *deployConfig, done <-chan struct{}) {
	watchSources(cfg, "app", func() (map[string]devFileState, error) {
		return devSourceState(cfg.dir)
	}, done)
}
