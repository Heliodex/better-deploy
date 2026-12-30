// Process and environment helpers shared by launching and deploying apps.

package main

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

type (
	// logRing keeps the tail of a process's output for failed-launch errors, so deploys report why wasmtime exited.
	logRing struct {
		mu sync.Mutex
		buf []byte
	}

	// portFinder watches a wasmtime process's output for the actual address it bound.
	portFinder struct {
		mu sync.Mutex
		scanner portScanner
		found bool
		port chan int
	}

	// portScanner looks for the serve address line across output chunks.
	portScanner struct {
		pending []byte
	}
)

const (
	// serveAddr lets wasmtime bind any free loopback port; the supervisor learns the chosen port from its startup line.
	serveAddr = "127.0.0.1:0"
	serveAddressPrefix = "Serving HTTP on http://127.0.0.1:"
	maxPortLineBytes = 8 << 10
	// maxLaunchLogBytes caps how much of a wasmtime process's output is kept for failed-launch errors.
	maxLaunchLogBytes = 8 << 10
)

func (r *logRing) String() string {
	r.mu.Lock()

	defer r.mu.Unlock()

	return strings.TrimSpace(string(r.buf))
}

func (r *logRing) Write(p []byte) (int, error) {
	r.mu.Lock()

	defer r.mu.Unlock()

	r.buf = append(r.buf, p...)

	if len(r.buf) > maxLaunchLogBytes {
		r.buf = append([]byte{}, r.buf[len(r.buf)-maxLaunchLogBytes:]...)
	}

	return len(p), nil
}

func minimalEnv() []string {
	keep := []string{"PATH", "HOME", "TMPDIR", "LANG", "LC_ALL"}
	env := make([]string, 0, len(keep))

	for _, key := range keep {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}

	return env
}

func newLogRing() *logRing {
	return &logRing{}
}

func newPortFinder() *portFinder {
	return &portFinder{
		port: make(chan int, 1),
	}
}

func parseServePort(line string) (int, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(line), serveAddressPrefix)
	if !ok {
		return 0, false
	}

	portText, _, _ := strings.Cut(rest, "/")
	port, err := strconv.Atoi(strings.TrimSpace(portText))

	if err != nil || port < 1 || port > 65_535 {
		return 0, false
	}

	return port, true
}

// scan adds a chunk of output and returns the first serve port in its completed lines, or 0.
func (s *portScanner) scan(data []byte) int {
	s.pending = append(s.pending, data...)

	for {
		line, rest, ok := bytes.Cut(s.pending, []byte("\n"))
		if !ok {
			break
		}

		s.pending = rest

		if port, ok := parseServePort(string(line)); ok {
			return port
		}
	}

	if len(s.pending) > maxPortLineBytes {
		s.pending = append([]byte{}, s.pending[len(s.pending)-maxPortLineBytes:]...)
	}

	return 0
}

func (f *portFinder) Write(data []byte) (int, error) {
	f.mu.Lock()

	defer f.mu.Unlock()

	if f.found {
		return len(data), nil
	}

	if port := f.scanner.scan(data); port != 0 {
		f.found = true
		f.scanner.pending = nil

		f.port <- port
	}

	return len(data), nil
}

func sortedKeys(values map[string]string) []string {
	return slices.Sorted(maps.Keys(values))
}

// mergeEnv combines base and override with override winning for duplicate keys.
// execve keeps duplicate entries, and libc getenv returns the first one, so passing minimalEnv and the app env as two slices would silently ignore an app's attempt to override PATH, HOME or TMPDIR.
func mergeEnv(base, override []string) []string {
	values := make(map[string]string, len(base)+len(override))

	for _, pair := range base {
		if key, value, ok := strings.Cut(pair, "="); ok {
			values[key] = value
		}
	}

	for _, pair := range override {
		if key, value, ok := strings.Cut(pair, "="); ok {
			values[key] = value
		}
	}

	merged := make([]string, 0, len(values))

	for _, key := range sortedKeys(values) {
		merged = append(merged, key+"="+values[key])
	}

	return merged
}

// stripEnv removes one key, used for the internal namespace plan before the app environment reaches wasmtime.
func stripEnv(env []string, key string) []string {
	out := env[:0]

	for _, pair := range env {
		if !strings.HasPrefix(pair, key+"=") {
			out = append(out, pair)
		}
	}

	return out
}

// withLaunchLog appends the tail of the failed process output to a launch error.
func withLaunchLog(source string, recent *logRing, err error) error {
	tail := recent.String()
	if tail == "" {
		return err
	}

	return fmt.Errorf("%w\n--- %s output ---\n%s", err, filepath.Base(source), tail)
}
