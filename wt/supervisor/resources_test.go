package main

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestAppendHistoryTrims(t *testing.T) {
	stats := &appStats{}
	base := time.Now()

	for i := range resourceHistoryPoints + 10 {
		stats.appendHistory(base.Add(time.Duration(i)*resourceSampleInterval), float64(i), int64(i))
	}

	if len(stats.history) != resourceHistoryPoints {
		t.Fatalf("history length = %d, want %d", len(stats.history), resourceHistoryPoints)
	}

	if got := stats.history[0].CPUPercent; got != 10 {
		t.Errorf("oldest CPU = %v, want 10", got)
	}

	if got := stats.history[len(stats.history)-1].CPUPercent; got != float64(resourceHistoryPoints+9) {
		t.Errorf("newest CPU = %v, want %d", got, resourceHistoryPoints+9)
	}
}

func TestCPUPercent(t *testing.T) {
	cases := []struct {
		previous, current uint64
		elapsed time.Duration
		want float64
	}{
		{
			previous: 0,
			current: 100,
			elapsed: 10 * time.Second,
			want: 10,
		},
		{
			previous: 100,
			current: 100,
			elapsed: time.Second,
			want: 0,
		},
		{
			previous: 100,
			current: 50,
			elapsed: time.Second,
			want: 0,
		},
		{
			previous: 0,
			current: 100,
			elapsed: 0,
			want: 0,
		},
		{
			previous: 0,
			current: 100,
			elapsed: time.Second,
			want: 100,
		},
	}

	for _, tc := range cases {
		if got := cpuPercent(tc.previous, tc.current, tc.elapsed); got != tc.want {
			t.Errorf("cpuPercent(%d, %d, %s) = %v, want %v", tc.previous, tc.current, tc.elapsed, got, tc.want)
		}
	}
}

func TestHandleResourcesEmptyHistory(t *testing.T) {
	s := testSupervisor()
	s.apps["demo"] = &app{
		name: "demo",
	}
	req := httptest.NewRequest(http.MethodGet, "/apps/demo/resources", nil)

	req.Header.Set("Authorization", "Bearer secret")

	rec := httptest.NewRecorder()

	s.handleApp(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	var out resourceHistoryResponse

	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}

	if out.Samples == nil {
		t.Error("samples is nil; want an empty array")
	}

	if len(out.Samples) != 0 {
		t.Errorf("samples = %+v, want none", out.Samples)
	}
}

func TestHandleResourcesReturnsHistory(t *testing.T) {
	s := testSupervisor()
	a := &app{
		name: "demo",
		cfg: appConfig{
			Host: "demo.example",
		},
	}
	a.stats.history = []resourceSample{
		{
			At: time.Now().Add(-time.Second).UTC(),
			CPUPercent: 1.5,
			MemoryBytes: 1 << 20,
		},
	}
	a.stats.lastAppend = time.Now()
	s.apps["demo"] = a
	req := httptest.NewRequest(http.MethodGet, "/apps/demo/resources", nil)

	req.Header.Set("Authorization", "Bearer secret")

	rec := httptest.NewRecorder()

	s.handleApp(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	var out resourceHistoryResponse

	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}

	if len(out.Samples) != 1 || out.Samples[0].CPUPercent != 1.5 {
		t.Errorf("samples = %+v, want the seeded sample", out.Samples)
	}
}

func TestLoadResourceHistoryMissingAndCorrupt(t *testing.T) {
	dir := t.TempDir()
	s := testSupervisor()
	s.cfg.stateDir = dir
	a := &app{
		name: "demo",
	}

	s.loadResourceHistory(a)

	if len(a.resourceHistory()) != 0 {
		t.Fatalf("missing file loaded %+v, want none", a.resourceHistory())
	}

	if err := os.MkdirAll(s.resourcesDir(), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(s.resourcesDir(), "demo.json"), []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	s.loadResourceHistory(a)

	if len(a.resourceHistory()) != 0 {
		t.Errorf("corrupt file loaded %+v, want none", a.resourceHistory())
	}
}

func TestLoadResourceHistoryTrimsStale(t *testing.T) {
	dir := t.TempDir()
	s := testSupervisor()
	s.cfg.stateDir = dir
	now := time.Now().UTC()
	history := make([]resourceSample, 1, 1+resourceHistoryPoints+5)
	history[0] = resourceSample{
		At: now.Add(-resourceHistoryWindow - time.Minute),
		CPUPercent: 9_999,
		MemoryBytes: 9_999,
	}

	for i := range resourceHistoryPoints + 5 {
		// Tightly spaced so every fresh sample is inside the window; only the stale one is cut.
		history = append(history, resourceSample{
			At: now.Add(-time.Duration(resourceHistoryPoints+4-i) * 100 * time.Millisecond),
			CPUPercent: float64(i),
			MemoryBytes: int64(i),
		})
	}

	a := &app{
		name: "demo",
	}
	a.stats.history = history
	s.apps["demo"] = a

	s.persistResources()

	loaded := testSupervisor()
	loaded.cfg.stateDir = dir
	b := &app{
		name: "demo",
	}

	loaded.loadResourceHistory(b)

	got := b.resourceHistory()
	if len(got) != resourceHistoryPoints {
		t.Fatalf("samples = %d, want %d", len(got), resourceHistoryPoints)
	}

	for _, sample := range got {
		if sample.CPUPercent == 9_999 {
			t.Fatalf("stale sample survived the load: %+v", got)
		}
	}

	if last := got[len(got)-1]; last.CPUPercent != float64(resourceHistoryPoints+4) {
		t.Errorf("newest CPU = %v, want %d", last.CPUPercent, resourceHistoryPoints+4)
	}
}

func TestParseProcStat(t *testing.T) {
	// Fields after the closing parenthesis start at the state field, so utime and stime are fields 14 and 15.
	line := []byte("1234 (wasmtime) S 1 1234 1234 0 -1 4194560 100 0 0 0 12 34 0 0 20 0 1 0 12345 100000 100 18446744073709551615")

	ticks, err := parseProcStat(line)
	if err != nil {
		t.Fatal(err)
	}

	if ticks != 46 {
		t.Errorf("ticks = %d, want 46", ticks)
	}
}

func TestParseProcStatHandlesParensInCommand(t *testing.T) {
	line := []byte("1234 (wasm)time) S 1 1234 1234 0 -1 4194560 100 0 0 0 7 8 0 0 20 0 1 0 12345 100000 100 18446744073709551615")

	ticks, err := parseProcStat(line)
	if err != nil {
		t.Fatal(err)
	}

	if ticks != 15 {
		t.Errorf("ticks = %d, want 15", ticks)
	}
}

func TestParseProcStatRejectsMalformedLines(t *testing.T) {
	for _, line := range [][]byte{
		nil,
		[]byte("1234 (wasmtime S 1 2 3"),
		[]byte("1234 (wasmtime) S 1 2 3 4 5 6 7 8 9 10 11"),
		[]byte("1234 (wasmtime) S 1 1234 1234 0 -1 4194560 100 0 0 0 12 nope 0 0 20"),
	} {
		if _, err := parseProcStat(line); err == nil {
			t.Errorf("expected an error for %q", line)
		}
	}
}

func TestParseProcStatm(t *testing.T) {
	memory, err := parseProcStatm([]byte("1000 250 0 0 0 0 0"))
	if err != nil {
		t.Fatal(err)
	}

	if want := int64(250 * os.Getpagesize()); memory != want {
		t.Errorf("memory = %d, want %d", memory, want)
	}

	if _, err := parseProcStatm([]byte("1000")); err == nil {
		t.Error("expected an error for a short statm line")
	}

	if _, err := parseProcStatm([]byte("1000 nope")); err == nil {
		t.Error("expected an error for a non-numeric resident page count")
	}
}

func TestParseSmapsRollupPss(t *testing.T) {
	rollup := []byte("55f0d4a00000-7ffc0a1b0000 ---p 00000000 00:00 0 [rollup]\nRss:   12000 kB\nPss:    4321 kB\nPss_Anon: 4000 kB\n")

	memory, err := parseSmapsRollupPss(rollup)
	if err != nil {
		t.Fatal(err)
	}

	if memory != 4_321<<10 {
		t.Errorf("memory = %d, want %d", memory, 4_321<<10)
	}
}

func TestParseSmapsRollupPssRejectsMalformed(t *testing.T) {
	for _, data := range [][]byte{nil, []byte("Rss: 12000 kB\n"), []byte("Pss:\n"), []byte("Pss: nope kB\n")} {
		if _, err := parseSmapsRollupPss(data); err == nil {
			t.Errorf("expected an error for %q", data)
		}
	}
}

func TestPersistResourcesRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := testSupervisor()
	s.cfg.stateDir = dir
	base := time.Now().UTC().Truncate(time.Second)
	a := &app{
		name: "demo",
	}
	a.stats.history = []resourceSample{
		{
			At: base.Add(-2 * time.Second),
			CPUPercent: 1.5,
			MemoryBytes: 1 << 20,
		},
		{
			At: base.Add(-time.Second),
			CPUPercent: 2.5,
			MemoryBytes: 2 << 20,
		},
	}
	s.apps["demo"] = a

	s.persistResources()

	loaded := testSupervisor()
	loaded.cfg.stateDir = dir
	b := &app{
		name: "demo",
	}

	loaded.loadResourceHistory(b)

	got := b.resourceHistory()
	if len(got) != 2 {
		t.Fatalf("samples = %+v, want 2", got)
	}

	if got[0].CPUPercent != 1.5 || got[1].CPUPercent != 2.5 || got[1].MemoryBytes != 2<<20 {
		t.Errorf("samples = %+v, want the persisted values in order", got)
	}
}

func TestReadProcessMemoryReadsSelf(t *testing.T) {
	if _, err := os.Stat("/proc/self/smaps_rollup"); err != nil {
		t.Skip("procfs smaps_rollup is unavailable")
	}

	memory, err := readProcessMemory(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}

	if memory <= 0 {
		t.Errorf("memory = %d, want a positive PSS", memory)
	}
}

func TestSampleResourcesClearsStoppedApp(t *testing.T) {
	app := &app{}
	app.stats.cpuPercent = 42
	app.stats.memoryBytes = 1 << 20

	app.sampleResources(time.Now())

	if cpu, memory, _ := app.resourceStats(); cpu != 0 || memory != 0 {
		t.Errorf("stopped app stats = %v, %d; want 0, 0", cpu, memory)
	}
}

func TestSampleResourcesReadsSelf(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("procfs is unavailable")
	}

	app := &app{
		started: time.Now().Add(-2 * time.Second),
	}
	app.cmd = &exec.Cmd{
		Process: &os.Process{
			Pid: os.Getpid(),
		},
	}

	app.sampleResources(time.Now())

	cpu, memory, _ := app.resourceStats()
	if memory <= 0 {
		t.Errorf("memory = %d, want a positive PSS", memory)
	}

	if cpu < 0 {
		t.Errorf("cpu = %v, want a non-negative percentage", cpu)
	}
}
