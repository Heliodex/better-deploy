package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testAppName = "demo"
	testHostFlag = "--host"
	testTarget = "x86_64-test"
)

func TestBaseURL(t *testing.T) {
	for input, want := range map[string]string{
		"deploy.example": "https://deploy.example",
		"http://127.0.0.1:8080": "http://127.0.0.1:8080",
		"http://127.0.0.1:8080/": "http://127.0.0.1:8080",
		"https://deploy.example": "https://deploy.example",
	} {
		if got := baseURL(input); got != want {
			t.Errorf("baseURL(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestBundle(t *testing.T) {
	dir := t.TempDir()

	for name, body := range map[string]string{
		"app.json": `{"name":"hello"}`,
		"artefact.json": `{"wasmtime":"wasmtime-cli 50.0.0","target":"x86_64-unknown-linux-musl"}`,
		"main.cwasm": "cwasm",
		"main.wasm": "wasm",
		"static/index.html": "<html>hello</html>",
	} {
		path := filepath.Join(dir, name)

		if err := os.MkdirAll(filepath.Dir(path), privateDirMode); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(body), privateFileMode); err != nil {
			t.Fatal(err)
		}
	}

	data, err := bundle(dir, manifest{
		Name: "hello",
	}, true)
	if err != nil {
		t.Fatal(err)
	}

	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}

	defer gz.Close()

	entries := map[string]string{}

	for tr := tar.NewReader(gz); ; {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}

		entries[header.Name] = string(body)
	}

	if len(entries) != 5 {
		t.Errorf("entries = %v, want app.json, main.cwasm, main.wasm, artefact.json and static/index.html", entries)
	}

	if entries["static/index.html"] != "<html>hello</html>" {
		t.Errorf("static/index.html = %q", entries["static/index.html"])
	}

	if !strings.Contains(entries["app.json"], `"name": "hello"`) || entries["main.cwasm"] != "cwasm" || entries["main.wasm"] != "wasm" {
		t.Errorf("entries = %v", entries)
	}

	if !strings.Contains(entries["artefact.json"], "wasmtime-cli 50.0.0") {
		t.Errorf("artefact.json = %q", entries["artefact.json"])
	}
}

func TestBundleOmitsMissingCwasm(t *testing.T) {
	dir := t.TempDir()

	for name, body := range map[string]string{"app.json": `{"name":"hello"}`, "main.wasm": "wasm"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), privateFileMode); err != nil {
			t.Fatal(err)
		}
	}

	data, err := bundle(dir, manifest{
		Name: "hello",
	}, true)
	if err != nil {
		t.Fatal(err)
	}

	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}

	defer gz.Close()

	names := map[string]bool{}

	for tr := tar.NewReader(gz); ; {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		names[header.Name] = true
	}

	if !names["main.wasm"] {
		t.Error("bundle is missing main.wasm")
	}

	if names["main.cwasm"] {
		t.Error("bundle included an absent main.cwasm")
	}
}

func TestBundlePreservesUnknownManifestFields(t *testing.T) {
	const appJSON string = `{"name":"demo","host":"old.localhost","identity":"platform","allow_callers":["peer"],"job_concurrency":2,"future_field":{"keep":true}}`

	dir := t.TempDir()

	if err := os.WriteFile(filepath.Join(dir, "app.json"), []byte(appJSON), privateFileMode); err != nil {
		t.Fatal(err)
	}

	data, err := bundle(dir, manifest{
		Name: testAppName,
		Host: "new.localhost",
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}

	defer gz.Close()

	tr := tar.NewReader(gz)

	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			t.Fatal("bundle has no app.json")
		}

		if err != nil {
			t.Fatal(err)
		}

		if header.Name != "app.json" {
			continue
		}

		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}

		for _, want := range []string{
			`"identity": "platform"`,
			`"job_concurrency": 2`,
			`"future_field"`,
			`"host": "new.localhost"`,
		} {
			if !strings.Contains(string(body), want) {
				t.Errorf("app.json is missing %s:\n%s", want, body)
			}
		}

		return
	}
}

func TestBundleRequiresWasm(t *testing.T) {
	dir := t.TempDir()

	if err := os.WriteFile(filepath.Join(dir, "app.json"), []byte(`{"name":"hello"}`), privateFileMode); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "main.cwasm"), []byte("cwasm"), privateFileMode); err != nil {
		t.Fatal(err)
	}

	if _, err := bundle(dir, manifest{
		Name: "hello",
	}, true); err == nil || !strings.Contains(err.Error(), "main.wasm") {
		t.Errorf("bundle error = %v, want a missing main.wasm error", err)
	}
}

func TestDevEnv(t *testing.T) {
	t.Setenv("WT_TOKEN", "prod-token")
	t.Setenv("WT_TLS_CERT", "/tmp/cert")

	env := devEnv("/apps", "/state", "127.0.0.1:8080", "127.0.0.1:8081", "/bin/wasmtime", "triple")
	got := map[string]string{}

	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		got[key] = value
	}

	for key, want := range map[string]string{
		"WT_ADMIN_LISTEN": "127.0.0.1:8081",
		"WT_APPS_DIR": "/apps",
		"WT_APPS_DOMAIN": "localhost",
		"WT_LISTEN": "127.0.0.1:8080",
		"WT_STATE_DIR": "/state",
		"WT_TOKEN": "dev",
		"WT_WASMTIME": "/bin/wasmtime",
		"WT_WASMTIME_TARGET": "triple",
	} {
		if got[key] != want {
			t.Errorf("%s = %q, want %q", key, got[key], want)
		}
	}

	for _, key := range []string{"WT_TLS_CERT", "WT_TLS_KEY"} {
		if got[key] != "" {
			t.Errorf("%s = %q, want empty", key, got[key])
		}
	}

	if got["WT_TOKEN"] == "prod-token" {
		t.Error("parent WT_TOKEN leaked into dev env")
	}
}

func TestFindSupervisor(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "wt-supervisor")

	if err := os.WriteFile(bin, []byte("x"), privateDirMode); err != nil {
		t.Fatal(err)
	}

	cfg := &devConfig{
		supervisor: bin,
	}

	if got, err := findSupervisor(cfg, t.TempDir()); err != nil || got != bin {
		t.Errorf("findSupervisor = %q, %v; want %q, nil", got, err, bin)
	}

	cfg = &devConfig{
		supervisor: filepath.Join(t.TempDir(), "missing"),
	}

	if _, err := findSupervisor(cfg, t.TempDir()); err == nil {
		t.Error("expected error for missing supervisor binary")
	}
}

func TestReadManifestValidatesIdleTimeout(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) {
		t.Helper()

		if err := os.WriteFile(filepath.Join(dir, "app.json"), []byte(body), privateFileMode); err != nil {
			t.Fatal(err)
		}
	}

	for _, body := range []string{
		`{"name":"demo","idle_timeout":"10s"}`,
		`{"name":"demo","idle_timeout":"15m"}`,
		`{"name":"demo","idle_timeout":"none"}`,
		`{"name":"demo"}`,
	} {
		write(body)

		if _, err := readManifest(dir); err != nil {
			t.Errorf("valid idle_timeout rejected for %s: %v", body, err)
		}
	}

	for name, body := range map[string]string{
		"not a time": `{"name":"demo","idle_timeout":"soon"}`,
		"too fast": `{"name":"demo","idle_timeout":"9s"}`,
		"too slow": `{"name":"demo","idle_timeout":"25h"}`,
	} {
		write(body)

		if _, err := readManifest(dir); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestReadManifestValidatesSchedule(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) {
		t.Helper()

		if err := os.WriteFile(filepath.Join(dir, "app.json"), []byte(body), privateFileMode); err != nil {
			t.Fatal(err)
		}
	}

	write(`{"name":"demo","schedule":[{"path":"/tick","every":"10s"}]}`)

	if _, err := readManifest(dir); err != nil {
		t.Errorf("valid schedule rejected: %v", err)
	}

	for name, body := range map[string]string{
		"bad interval": `{"name":"demo","schedule":[{"path":"/tick","every":"often"}]}`,
		"no path": `{"name":"demo","schedule":[{"every":"10s"}]}`,
		"relative path": `{"name":"demo","schedule":[{"path":"tick","every":"10s"}]}`,
		"too fast": `{"name":"demo","schedule":[{"path":"/tick","every":"100ms"}]}`,
		"too slow": `{"name":"demo","schedule":[{"path":"/tick","every":"48h"}]}`,
	} {
		write(body)

		if _, err := readManifest(dir); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestReadManifestValidatesServerPages(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) {
		t.Helper()

		if err := os.WriteFile(filepath.Join(dir, "app.json"), []byte(body), privateFileMode); err != nil {
			t.Fatal(err)
		}
	}

	write(`{"name":"demo","server_pages":["/","/home","/login"]}`)

	if _, err := readManifest(dir); err != nil {
		t.Errorf("valid server pages rejected: %v", err)
	}

	for name, body := range map[string]string{
		"backslash": `{"name":"demo","server_pages":["/a\\b"]}`,
		"empty": `{"name":"demo","server_pages":[""]}`,
		"query": `{"name":"demo","server_pages":["/home?x=1"]}`,
		"relative": `{"name":"demo","server_pages":["home"]}`,
		"unclean": `{"name":"demo","server_pages":["/a/../b"]}`,
	} {
		write(body)

		if _, err := readManifest(dir); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestReadManifestValidatesServerPaths(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) {
		t.Helper()

		if err := os.WriteFile(filepath.Join(dir, "app.json"), []byte(body), privateFileMode); err != nil {
			t.Fatal(err)
		}
	}

	write(`{"name":"demo","server_paths":["/auth","/api/v1"]}`)

	if _, err := readManifest(dir); err != nil {
		t.Errorf("valid server paths rejected: %v", err)
	}

	for name, body := range map[string]string{
		"backslash": `{"name":"demo","server_paths":["/a\\b"]}`,
		"empty": `{"name":"demo","server_paths":[""]}`,
		"query": `{"name":"demo","server_paths":["/auth?x=1"]}`,
		"relative": `{"name":"demo","server_paths":["auth"]}`,
		"unclean": `{"name":"demo","server_paths":["/a/../b"]}`,
	} {
		write(body)

		if _, err := readManifest(dir); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestResolveDevConfig(t *testing.T) {
	cfg, err := resolveDevConfig([]string{"--dir", "guestbook", "--port", "9000"})
	if err != nil {
		t.Fatal(err)
	}

	if cfg.dir != "guestbook" || cfg.port != 9_000 {
		t.Errorf("config = %+v, want dir guestbook port 9000", cfg)
	}

	if cfg.appHost != "" {
		t.Errorf("appHost = %q, want an app-specific default", cfg.appHost)
	}

	if cfg.adminPort != 9_001 {
		t.Errorf("adminPort = %d, want 9001", cfg.adminPort)
	}

	if !cfg.watch {
		t.Error("watch should default to true")
	}

	cfg, err = resolveDevConfig([]string{})
	if err != nil {
		t.Fatal(err)
	}

	if cfg.dir != "." || cfg.port != 8_080 {
		t.Errorf("defaults = %+v, want dir . port 8080", cfg)
	}

	t.Setenv("WT_DEV_PORT", "9001")

	cfg, err = resolveDevConfig([]string{})
	if err != nil {
		t.Fatal(err)
	}

	if cfg.port != 9_001 {
		t.Errorf("port = %d, want 9001 from WT_DEV_PORT", cfg.port)
	}

	t.Setenv("WT_DEV_PORT", "bogus")

	if _, err := resolveDevConfig([]string{}); err == nil {
		t.Error("expected error for invalid WT_DEV_PORT")
	}

	t.Setenv("WT_DEV_PORT", "")

	cfg, err = resolveDevConfig([]string{"--watch=false"})
	if err != nil {
		t.Fatal(err)
	}

	if cfg.watch {
		t.Error("--watch=false did not disable watching")
	}
}

func TestRunCompileKeepsOldCwasmOnFailure(t *testing.T) {
	dir := t.TempDir()

	if err := os.WriteFile(filepath.Join(dir, "main.wasm"), []byte("wasm"), privateFileMode); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "main.cwasm"), []byte("old"), privateFileMode); err != nil {
		t.Fatal(err)
	}

	compiler := filepath.Join(t.TempDir(), "wasmtime")

	if err := os.WriteFile(compiler, []byte("#!/bin/sh\nexit 1\n"), privateDirMode); err != nil {
		t.Fatal(err)
	}

	cfg := &deployConfig{
		dir: dir,
		wasmtime: compiler,
		target: testTarget,
	}

	if err := runCompile(cfg); err == nil {
		t.Fatal("expected a compile error")
	}

	cwasm, err := os.ReadFile(filepath.Join(dir, "main.cwasm"))
	if err != nil {
		t.Fatal(err)
	}

	if string(cwasm) != "old" {
		t.Errorf("main.cwasm = %q, want the previous artifact", cwasm)
	}
}

func TestWorkspaceAppDirs(t *testing.T) {
	root := t.TempDir()

	for _, name := range []string{"alpha", "beta", "not-an-app"} {
		dir := filepath.Join(root, name)

		if err := os.MkdirAll(dir, privateDirMode); err != nil {
			t.Fatal(err)
		}

		if name != "not-an-app" {
			if err := os.WriteFile(filepath.Join(dir, "app.json"), []byte(`{"name":"`+name+`"}`), privateFileMode); err != nil {
				t.Fatal(err)
			}
		}
	}

	dirs, err := workspaceAppDirs(root)
	if err != nil {
		t.Fatal(err)
	}

	if len(dirs) != 2 || filepath.Base(dirs[0]) != "alpha" || filepath.Base(dirs[1]) != "beta" {
		t.Errorf("dirs = %v", dirs)
	}

	if _, err := workspaceAppDirs(filepath.Join(root, "not-an-app")); err == nil {
		t.Error("empty workspace was accepted")
	}
}

func digestOf(body string) string {
	sum := sha256.Sum256([]byte(body))

	return hex.EncodeToString(sum[:])
}

func TestRunBundle(t *testing.T) {
	dir := t.TempDir()

	for name, body := range map[string]string{
		"app.json": `{"name":"hello"}`,
		"main.wasm": "wasm",
		"main.cwasm": "cwasm",
		"artefact.json": `{"wasmtime":"wasmtime-cli 50.0.0","target":"x86_64-unknown-linux-musl","wasm_sha256":"` + digestOf("wasm") + `"}`,
		"static/app.js": "console.log('hi')",
	} {
		path := filepath.Join(dir, name)

		if err := os.MkdirAll(filepath.Dir(path), privateDirMode); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(body), privateFileMode); err != nil {
			t.Fatal(err)
		}
	}

	out := filepath.Join(t.TempDir(), "hello.tar.gz")

	if err := runBundle([]string{"--dir", dir, "--out", out, "--skip-build", "--skip-compile"}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}

	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}

	defer gz.Close()

	names := map[string]bool{}

	for tr := tar.NewReader(gz); ; {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		names[header.Name] = true
	}

	for _, name := range []string{"app.json", "main.cwasm", "main.wasm", "artefact.json", "static/app.js"} {
		if !names[name] {
			t.Errorf("bundle entries = %v, missing %s", names, name)
		}
	}

	if len(names) != 5 {
		t.Errorf("bundle entries = %v, want 5", names)
	}
}

func TestRunCompileSkipCompileMovesStaleCwasm(t *testing.T) {
	dir := t.TempDir()

	if err := os.WriteFile(filepath.Join(dir, "main.wasm"), []byte("new"), privateFileMode); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "main.cwasm"), []byte("old"), privateFileMode); err != nil {
		t.Fatal(err)
	}

	artifactJSON := `{"wasm_sha256":"` + digestOf("old") + `"}`

	if err := os.WriteFile(filepath.Join(dir, artifactName), []byte(artifactJSON), privateFileMode); err != nil {
		t.Fatal(err)
	}

	cfg := &deployConfig{
		dir: dir,
		wasmtime: filepath.Join(dir, "missing-wasmtime"),
		target: testTarget,
		skipCompile: true,
	}

	if err := runCompile(cfg); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(dir, "main.cwasm")); !os.IsNotExist(err) {
		t.Errorf("stale main.cwasm was kept: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "main.cwasm.stale")); err != nil {
		t.Errorf("stale main.cwasm was not moved aside: %v", err)
	}

	info, err := readArtifactFile(dir)
	if err != nil {
		t.Fatal(err)
	}

	if info.WasmSHA256 != digestOf("new") {
		t.Errorf("artifact digest = %q, want %q", info.WasmSHA256, digestOf("new"))
	}
}

func TestRunCompileSkipCompileMovesUnverifiedCwasm(t *testing.T) {
	for name, artifactJSON := range map[string]string{
		"artifact no digest": `{"wasmtime":"wasmtime-cli 51.0.0","target":"x86_64-test"}`,
		"missing artifact": "",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()

			if err := os.WriteFile(filepath.Join(dir, "main.wasm"), []byte("wasm"), privateFileMode); err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(filepath.Join(dir, "main.cwasm"), []byte("unverified"), privateFileMode); err != nil {
				t.Fatal(err)
			}

			if artifactJSON != "" {
				if err := os.WriteFile(filepath.Join(dir, artifactName), []byte(artifactJSON), privateFileMode); err != nil {
					t.Fatal(err)
				}
			}

			cfg := &deployConfig{
				dir: dir,
				wasmtime: filepath.Join(dir, "missing-wasmtime"),
				target: testTarget,
				skipCompile: true,
			}

			if err := runCompile(cfg); err != nil {
				t.Fatal(err)
			}

			if _, err := os.Stat(filepath.Join(dir, "main.cwasm")); !os.IsNotExist(err) {
				t.Errorf("unverified main.cwasm was kept: %v", err)
			}

			if _, err := os.Stat(filepath.Join(dir, "main.cwasm.stale")); err != nil {
				t.Errorf("unverified main.cwasm was not moved aside: %v", err)
			}

			info, err := readArtifactFile(dir)
			if err != nil {
				t.Fatal(err)
			}

			if info.WasmSHA256 != digestOf("wasm") {
				t.Errorf("artifact digest = %q, want %q", info.WasmSHA256, digestOf("wasm"))
			}
		})
	}
}

func TestRunCompileSkipCompileWithoutCwasm(t *testing.T) {
	dir := t.TempDir()

	if err := os.WriteFile(filepath.Join(dir, "main.wasm"), []byte("wasm"), privateFileMode); err != nil {
		t.Fatal(err)
	}

	cfg := &deployConfig{
		dir: dir,
		wasmtime: filepath.Join(dir, "missing-wasmtime"),
		target: testTarget,
		skipCompile: true,
	}

	if err := runCompile(cfg); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(dir, "main.cwasm")); !os.IsNotExist(err) {
		t.Errorf("--skip-compile created main.cwasm: %v", err)
	}

	info, err := readArtifactFile(dir)
	if err != nil {
		t.Fatal(err)
	}

	if info.WasmSHA256 != digestOf("wasm") || info.WasmBytes != int64(len("wasm")) {
		t.Errorf("artifact = %+v, want metadata even without a cwasm", info)
	}
}

func TestWriteArtifactRecordsWasm(t *testing.T) {
	dir := t.TempDir()

	if err := os.WriteFile(filepath.Join(dir, "main.wasm"), []byte("wasm"), privateFileMode); err != nil {
		t.Fatal(err)
	}

	cfg := &deployConfig{
		dir: dir,
		wasmtime: filepath.Join(dir, "missing-wasmtime"),
		target: testTarget,
	}

	if err := writeArtifact(cfg, true); err != nil {
		t.Fatal(err)
	}

	info, err := readArtifactFile(dir)
	if err != nil {
		t.Fatal(err)
	}

	if info.WasmSHA256 != digestOf("wasm") || info.WasmBytes != int64(len("wasm")) {
		t.Errorf("artifact = %+v, want the wasm digest and size", info)
	}

	if info.Wasmtime != "" || info.Target != testTarget || !info.Epoch {
		t.Errorf("artifact = %+v, want the target and epoch without a runtime version", info)
	}
}
