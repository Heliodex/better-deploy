package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBundleCanOmitComponent(t *testing.T) {
	dir := t.TempDir()

	if err := os.WriteFile(filepath.Join(dir, "app.json"), []byte(`{"name":"demo","host":"demo.localhost"}`), privateFileMode); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(dir, "static"), privateDirMode); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "static", "index.html"), []byte("spa"), privateFileMode); err != nil {
		t.Fatal(err)
	}

	data, err := bundle(dir, manifest{
		Name: testAppName,
		Host: "demo.localhost",
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}

	reader := tar.NewReader(gz)
	names := []string{}

	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		names = append(names, header.Name)
	}

	for _, name := range names {
		if name == "main.wasm" || name == "main.cwasm" {
			t.Errorf("static-only bundle contains %s", name)
		}
	}

	if len(names) != 2 {
		t.Errorf("bundle entries = %v, want app.json and static/index.html", names)
	}
}

func TestComponentInputHashCoversToolchainSources(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()

		path := filepath.Join(dir, name)

		if err := os.MkdirAll(filepath.Dir(path), privateDirMode); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(body), privateFileMode); err != nil {
			t.Fatal(err)
		}
	}

	write("main.go", "package main")

	first, count, err := componentInputHash(dir, manifest{}, "build")
	if err != nil {
		t.Fatal(err)
	}

	if count != 1 {
		t.Errorf("file count = %d, want the one Go file", count)
	}

	write("asm.s", "TEXT ·x(SB),$0")

	afterAsm, asmCount, err := componentInputHash(dir, manifest{}, "build")
	if err != nil {
		t.Fatal(err)
	}

	if afterAsm == first {
		t.Error("assembly change did not alter the component hash")
	}

	if asmCount != 2 {
		t.Errorf("file count = %d, want the Go and assembly files", asmCount)
	}

	write("bridge.c", "int x;")

	afterC, _, err := componentInputHash(dir, manifest{}, "build")
	if err != nil {
		t.Fatal(err)
	}

	if afterC == afterAsm {
		t.Error("cgo change did not alter the component hash")
	}
}

func TestComponentInputHashIgnoresStaticAndOutputs(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()

		path := filepath.Join(dir, name)

		if err := os.MkdirAll(filepath.Dir(path), privateDirMode); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(body), privateFileMode); err != nil {
			t.Fatal(err)
		}
	}

	write("main.go", "package main")
	write("static/index.html", "first")
	write("main.wasm", "wasm")

	first, _, err := componentInputHash(dir, manifest{}, "build")
	if err != nil {
		t.Fatal(err)
	}

	write("static/index.html", "second")

	afterStatic, _, err := componentInputHash(dir, manifest{}, "build")
	if err != nil {
		t.Fatal(err)
	}

	if afterStatic != first {
		t.Error("static change altered the component hash")
	}

	write("main.go", "package main // changed")

	afterGo, _, err := componentInputHash(dir, manifest{}, "build")
	if err != nil {
		t.Fatal(err)
	}

	if afterGo == first {
		t.Error("Go change did not alter the component hash")
	}
}

// bundledManifest returns the app.json packed for m.
func bundledManifest(t *testing.T, dir string, m manifest) string {
	t.Helper()

	data, err := bundle(dir, m, false)
	if err != nil {
		t.Fatal(err)
	}

	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}

	reader := tar.NewReader(gz)

	if _, err := reader.Next(); err != nil {
		t.Fatal(err)
	}

	packed, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}

	return string(packed)
}

func TestBundleCarriesEnvOverrides(t *testing.T) {
	dir := t.TempDir()

	writeTestFile(t, filepath.Join(dir, "app.json"), `{"name":"demo","env":{"FOO":"old","KEEP":"yes"}}`)

	m, err := readManifest(dir)
	if err != nil {
		t.Fatal(err)
	}

	applyDeployEnv(&m, map[string]string{"BAR": "added", "FOO": "new"})

	packed := bundledManifest(t, dir, m)

	for _, want := range []string{`"FOO": "new"`, `"BAR": "added"`, `"KEEP": "yes"`} {
		if !strings.Contains(packed, want) {
			t.Errorf("bundled app.json lacks %s: %s", want, packed)
		}
	}
}

func TestBundleManifestIsDeterministic(t *testing.T) {
	dir := t.TempDir()

	writeTestFile(t, filepath.Join(dir, "app.json"), `{"name":"demo","host":"demo.localhost","health":"/healthz","memory_mb":1,"network":"none"}`)

	m, err := readManifest(dir)
	if err != nil {
		t.Fatal(err)
	}

	first := bundledManifest(t, dir, m)

	for range 50 {
		if next := bundledManifest(t, dir, m); next != first {
			t.Fatalf("bundled app.json changed between runs:\n%s\n%s", first, next)
		}
	}
}
