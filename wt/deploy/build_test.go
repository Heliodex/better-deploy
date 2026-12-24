package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKeepRunningComponent(t *testing.T) {
	status := buildStatus{
		WasmDigest: "abc",
	}
	if !keepRunningComponent(false, status, "abc") {
		t.Error("matching digest should keep the running component")
	}

	if keepRunningComponent(true, status, "abc") {
		t.Error("force-build should upload the component")
	}

	if keepRunningComponent(false, status, "def") {
		t.Error("different digest should upload the component")
	}

	if keepRunningComponent(false, buildStatus{}, "") {
		t.Error("missing digest should upload the component")
	}
}

// fakeCompiler writes a fixed cwasm for compile calls, so a reuse path can prove it recompiled.
func fakeCompiler(t *testing.T, output string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "wasmtime")
	script := `#!/bin/sh
case "$1" in
--version)
  echo "wasmtime 50.0.0"
  ;;
compile)
  out=""
  while [ "$#" -gt 0 ]; do
    if [ "$1" = "-o" ]; then
      out="$2"
      shift
    fi
    shift
  done
  printf '%s' '` + output + `' > "$out"
  ;;
esac
`

	if err := os.WriteFile(path, []byte(script), privateDirMode); err != nil {
		t.Fatal(err)
	}

	return path
}

func fakeWasmtime(t *testing.T, dir string) string {
	t.Helper()

	path := filepath.Join(dir, "wasmtime")

	if err := os.WriteFile(path, []byte("#!/bin/sh\necho wasmtime 50.0.0\n"), privateDirMode); err != nil {
		t.Fatal(err)
	}

	return path
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), privateDirMode); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(body), privateFileMode); err != nil {
		t.Fatal(err)
	}
}

func TestComponentInputHashFindsParentModule(t *testing.T) {
	root := t.TempDir()
	module := filepath.Join(root, "example")
	app := filepath.Join(module, "app")

	writeTestFile(t, filepath.Join(module, "go.mod"), "module example\n\ngo 1.27.1\n\nreplace github.com/heliodex/better-deploy/wt/packages/v2 => ../packages\n")
	writeTestFile(t, filepath.Join(module, "go.sum"), "github.com/heliodex/better-deploy/wt/packages/v2 v0.0.0\n")
	writeTestFile(t, filepath.Join(app, "main.go"), "package main")
	writeTestFile(t, filepath.Join(module, "other", "main.go"), "package main")
	writeTestFile(t, filepath.Join(root, "packages", "app", "app.go"), "package app")

	first, _, err := componentInputHash(app, manifest{}, "build")
	if err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, filepath.Join(module, "other", "main.go"), "package main // sibling")

	afterSibling, _, err := componentInputHash(app, manifest{}, "build")
	if err != nil {
		t.Fatal(err)
	}

	if afterSibling != first {
		t.Error("sibling app change altered the component hash")
	}

	writeTestFile(t, filepath.Join(root, "packages", "app", "app.go"), "package app // changed")

	afterSDK, _, err := componentInputHash(app, manifest{}, "build")
	if err != nil {
		t.Fatal(err)
	}

	if afterSDK == first {
		t.Error("parent module replace target change did not alter the component hash")
	}

	writeTestFile(t, filepath.Join(module, "go.mod"), "module example\n\ngo 1.27.1\n\nreplace github.com/heliodex/better-deploy/wt/packages/v2 => ../packages\n// changed\n")

	afterModule, _, err := componentInputHash(app, manifest{}, "build")
	if err != nil {
		t.Fatal(err)
	}

	if afterModule == afterSDK {
		t.Error("parent go.mod change did not alter the component hash")
	}
}

func TestComponentInputHashIncludesExplicitInputs(t *testing.T) {
	dir := t.TempDir()

	writeTestFile(t, filepath.Join(dir, "main.go"), "package main")
	writeTestFile(t, filepath.Join(dir, "web", "src", "lib", "contract.ts"), "export const value = 1")

	m := manifest{
		ComponentInputs: []string{"web/src/lib/contract.ts"},
	}

	first, _, err := componentInputHash(dir, m, "build")
	if err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, filepath.Join(dir, "web", "src", "lib", "contract.ts"), "export const value = 2")

	after, _, err := componentInputHash(dir, m, "build")
	if err != nil {
		t.Fatal(err)
	}

	if after == first {
		t.Error("explicit component input change did not alter the hash")
	}

	if strings.Contains(first, " ") {
		t.Errorf("hash looks malformed: %q", first)
	}
}

func TestComponentInputHashTracksSDKAndNotFrontend(t *testing.T) {
	root := t.TempDir()
	app := filepath.Join(root, "app")

	writeTestFile(t, filepath.Join(app, "go.mod"), "module demo\n\ngo 1.27.1\n\nreplace github.com/heliodex/better-deploy/wt/packages/v2 => ../packages\n")
	writeTestFile(t, filepath.Join(app, "main.go"), "package main")
	writeTestFile(t, filepath.Join(app, "web", "src", "+page.svelte"), "<h1>one</h1>")
	writeTestFile(t, filepath.Join(root, "packages", "go.mod"), "module github.com/heliodex/better-deploy/wt/packages/v2\n\ngo 1.27.1\n")
	writeTestFile(t, filepath.Join(root, "packages", "app", "app.go"), "package app")

	first, _, err := componentInputHash(app, manifest{}, "build")
	if err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, filepath.Join(app, "web", "src", "+page.svelte"), "<h1>two</h1>")

	afterFrontend, _, err := componentInputHash(app, manifest{}, "build")
	if err != nil {
		t.Fatal(err)
	}

	if afterFrontend != first {
		t.Error("frontend change altered the component hash")
	}

	writeTestFile(t, filepath.Join(root, "packages", "app", "app.go"), "package app // changed")

	afterSDK, _, err := componentInputHash(app, manifest{}, "build")
	if err != nil {
		t.Fatal(err)
	}

	if afterSDK == first {
		t.Error("SDK change did not alter the component hash")
	}

	writeTestFile(t, filepath.Join(app, "main.go"), "package main // changed")

	afterApp, _, err := componentInputHash(app, manifest{}, "build")
	if err != nil {
		t.Fatal(err)
	}

	if afterApp == afterSDK {
		t.Error("app Go change did not alter the component hash")
	}
}

func TestPrepareBuildsCrossCompilesNative(t *testing.T) {
	dir := t.TempDir()

	writeTestFile(t, filepath.Join(dir, "main.go"), "package main")

	cfg := &deployConfig{
		dir: dir,
	}
	m := manifest{
		Name: testAppName,
		Runtime: runtimeNative,
		BuildNative: `printf '%s/%s' "$GOOS" "$GOARCH" > main`,
	}

	for _, want := range []string{"plan9/arm", "plan9/amd64"} {
		cfg.nativeGoos, cfg.nativeGoarch, _ = strings.Cut(want, "/")

		if _, err := prepareBuilds(cfg, m); err != nil {
			t.Fatal(err)
		}

		if got := readTestFile(t, filepath.Join(dir, "main")); got != want {
			t.Errorf("native build ran for %q, want %q", got, want)
		}
	}
}

func TestPrepareBuildsRebuildsEditsSavedDuringBuild(t *testing.T) {
	dir := t.TempDir()

	writeTestFile(t, filepath.Join(dir, "main.go"), "one")

	cfg := &deployConfig{
		dir: dir,
	}
	m := manifest{
		Name: testAppName,
		Runtime: runtimeNative,
		BuildNative: "cp main.go main; if [ ! -f edited ]; then touch edited; printf two > main.go; fi",
	}

	for range 2 {
		if _, err := prepareBuilds(cfg, m); err != nil {
			t.Fatal(err)
		}
	}

	if got := readTestFile(t, filepath.Join(dir, "main")); got != "two" {
		t.Errorf("main = %q, want the edit saved during the first build", got)
	}

	status, err := prepareBuilds(cfg, m)
	if err != nil {
		t.Fatal(err)
	}

	if !status.ComponentReused {
		t.Errorf("prepareBuilds() = %+v, want the settled build reused", status)
	}
}

func TestPrepareBuildsRecompilesWithoutArtifact(t *testing.T) {
	dir := t.TempDir()

	writeTestFile(t, filepath.Join(dir, "main.wasm"), "wasm")
	writeTestFile(t, filepath.Join(dir, "main.cwasm"), "stale")

	cfg := &deployConfig{
		dir: dir,
		wasmtime: fakeCompiler(t, "compiled"),
		target: testTarget,
	}

	status, err := prepareBuilds(cfg, manifest{
		Name: testAppName,
	})
	if err != nil {
		t.Fatal(err)
	}

	if !status.ComponentRecompiled || status.ComponentReused {
		t.Errorf("prepareBuilds() = %+v, want a recompiled component", status)
	}

	if got := readTestFile(t, filepath.Join(dir, "main.cwasm")); got != "compiled" {
		t.Errorf("main.cwasm = %q, want the compiler output", got)
	}

	info, err := readArtifactFile(dir)
	if err != nil {
		t.Fatal(err)
	}

	if info.WasmSHA256 != digestOf("wasm") || info.Target != testTarget || !info.Epoch {
		t.Errorf("artifact = %+v, want the wasm digest, target and epoch support", info)
	}
}

func TestPrepareBuildsRebuildsStaticAfterRegistryChange(t *testing.T) {
	dir := t.TempDir()
	bin := t.TempDir()

	// The fake bun copies the registry into the generated client, so the static output shows which registry it was built from.
	if err := os.WriteFile(filepath.Join(bin, "bun"), []byte("#!/bin/sh\ncp ../contract/endpoints.ts \"$WT_CLIENT_OUT\"\n"), privateDirMode); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	client := filepath.Join(dir, "web", "src", "lib", "api.gen.ts")

	writeTestFile(t, client, "")

	cfg := &deployConfig{
		dir: dir,
	}
	m := manifest{
		Name: testAppName,
		Runtime: runtimeNative,
		BuildNative: "touch main",
		BuildStatic: "mkdir -p static; cp web/src/lib/api.gen.ts static/client.js",
	}

	for _, registry := range []string{"one", "one", "two"} {
		writeTestFile(t, filepath.Join(dir, "contract", "endpoints.ts"), registry)

		if _, err := prepareBuilds(cfg, m); err != nil {
			t.Fatal(err)
		}

		if got := readTestFile(t, filepath.Join(dir, "static", "client.js")); got != registry {
			t.Errorf("static client = %q, want %q", got, registry)
		}
	}
}

func TestPrepareBuildsWithoutWasmtime(t *testing.T) {
	dir := t.TempDir()

	writeTestFile(t, filepath.Join(dir, "main.cwasm"), "stale")

	cfg := &deployConfig{
		dir: dir,
		wasmtime: filepath.Join(dir, "missing-wasmtime"),
		target: testTarget,
	}

	if _, err := prepareBuilds(cfg, manifest{
		Name: testAppName,
		BuildComponent: "printf wasm > main.wasm",
	}); err != nil {
		t.Fatal(err)
	}

	if fileExists(filepath.Join(dir, "main.cwasm")) {
		t.Error("stale main.cwasm was kept without a compiler")
	}

	info, err := readArtifactFile(dir)
	if err != nil {
		t.Fatal(err)
	}

	if info.WasmSHA256 != digestOf("wasm") || info.Epoch || info.Wasmtime != "" {
		t.Errorf("artifact = %+v, want only the wasm digest and size", info)
	}
}

func TestPrepareBuildsReusesMatchingArtifact(t *testing.T) {
	dir := t.TempDir()

	writeTestFile(t, filepath.Join(dir, "main.wasm"), "wasm")
	writeTestFile(t, filepath.Join(dir, "main.cwasm"), "cwasm")
	writeTestFile(t, filepath.Join(dir, artifactName), `{"wasmtime":"wasmtime 50.0.0","target":"`+testTarget+`","epoch_interruption":true,"wasm_sha256":"`+digestOf("wasm")+`"}`)

	cfg := &deployConfig{
		dir: dir,
		wasmtime: fakeCompiler(t, "compiled"),
		target: testTarget,
	}

	status, err := prepareBuilds(cfg, manifest{
		Name: testAppName,
	})
	if err != nil {
		t.Fatal(err)
	}

	if !status.ComponentReused || status.ComponentRecompiled {
		t.Errorf("prepareBuilds() = %+v, want the component reused", status)
	}

	if got := readTestFile(t, filepath.Join(dir, "main.cwasm")); got != "cwasm" {
		t.Errorf("main.cwasm = %q, want the existing artifact", got)
	}
}

func TestPrepareBuildsSplitsPhases(t *testing.T) {
	dir := t.TempDir()

	writeTestFile(t, filepath.Join(dir, "main.go"), "package main")
	writeTestFile(t, filepath.Join(dir, "web", "src", "+page.svelte"), "<h1>one</h1>")

	m := manifest{
		Name: testAppName,
		BuildComponent: "printf 'component\\n' >> build.log; printf wasm > main.wasm",
		BuildStatic: "printf 'static\\n' >> build.log; mkdir -p static; printf html > static/index.html",
	}
	cfg := &deployConfig{
		dir: dir,
		skipCompile: true,
		wasmtime: fakeWasmtime(t, t.TempDir()),
		target: testTarget,
	}
	logPath := filepath.Join(dir, "build.log")

	first, err := prepareBuilds(cfg, m)
	if err != nil {
		t.Fatal(err)
	}

	if !first.ComponentBuilt || !first.StaticBuilt || first.ComponentReused || first.StaticReused {
		t.Errorf("first prepareBuilds() = %+v, want both phases built", first)
	}

	if got := readTestFile(t, logPath); got != "component\nstatic\n" {
		t.Errorf("first build log = %q", got)
	}

	second, err := prepareBuilds(cfg, m)
	if err != nil {
		t.Fatal(err)
	}

	if !second.ComponentReused || !second.StaticReused || second.ComponentBuilt || second.StaticBuilt {
		t.Errorf("second prepareBuilds() = %+v, want both phases reused", second)
	}

	if got := readTestFile(t, logPath); got != "component\nstatic\n" {
		t.Errorf("second build log = %q", got)
	}

	writeTestFile(t, filepath.Join(dir, "web", "src", "+page.svelte"), "<h1>two</h1>")

	afterFrontend, err := prepareBuilds(cfg, m)
	if err != nil {
		t.Fatal(err)
	}

	if !afterFrontend.ComponentReused || !afterFrontend.StaticBuilt {
		t.Errorf("frontend prepareBuilds() = %+v, want component reused and static built", afterFrontend)
	}

	if got := readTestFile(t, logPath); got != "component\nstatic\nstatic\n" {
		t.Errorf("frontend build log = %q", got)
	}

	writeTestFile(t, filepath.Join(dir, "main.go"), "package main // changed")

	afterGo, err := prepareBuilds(cfg, m)
	if err != nil {
		t.Fatal(err)
	}

	if !afterGo.ComponentBuilt || !afterGo.StaticReused {
		t.Errorf("Go prepareBuilds() = %+v, want component built and static reused", afterGo)
	}

	if got := readTestFile(t, logPath); got != "component\nstatic\nstatic\ncomponent\n" {
		t.Errorf("Go build log = %q", got)
	}
}

func TestReadManifestValidatesBuildInputs(t *testing.T) {
	dir := t.TempDir()

	writeTestFile(t, filepath.Join(dir, "app.json"), `{"name":"demo","component_inputs":["/absolute"]}`)

	if _, err := readManifest(dir); err == nil {
		t.Error("absolute component_inputs should fail")
	}

	writeTestFile(t, filepath.Join(dir, "app.json"), `{"name":"demo","static_inputs":["."]}`)

	if _, err := readManifest(dir); err == nil {
		t.Error("the app root as static_inputs should fail")
	}

	writeTestFile(t, filepath.Join(dir, "app.json"), `{"name":"demo","component_inputs":["../packages","web/src/lib/contract.ts"]}`)

	if _, err := readManifest(dir); err != nil {
		t.Errorf("relative component_inputs should pass: %v", err)
	}
}

func TestStaticInputHashTracksFrontendAndNotGo(t *testing.T) {
	dir := t.TempDir()

	writeTestFile(t, filepath.Join(dir, "main.go"), "package main")
	writeTestFile(t, filepath.Join(dir, "web", "package.json"), "{}")
	writeTestFile(t, filepath.Join(dir, "web", "src", "+page.svelte"), "<h1>one</h1>")

	m := manifest{
		BuildStatic: "build-static",
	}

	first, _, err := staticInputHash(dir, m, m.BuildStatic)
	if err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, filepath.Join(dir, "main.go"), "package main // changed")

	afterGo, _, err := staticInputHash(dir, m, m.BuildStatic)
	if err != nil {
		t.Fatal(err)
	}

	if afterGo != first {
		t.Error("Go change altered the static hash")
	}

	writeTestFile(t, filepath.Join(dir, "web", "src", "+page.svelte"), "<h1>two</h1>")

	afterFrontend, _, err := staticInputHash(dir, m, m.BuildStatic)
	if err != nil {
		t.Fatal(err)
	}

	if afterFrontend == first {
		t.Error("frontend change did not alter the static hash")
	}
}
