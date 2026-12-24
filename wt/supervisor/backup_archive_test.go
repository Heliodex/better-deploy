package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// readArchiveEntries returns each tar entry name and its contents from a gzip-compressed archive.
func readArchiveEntries(t *testing.T, path string) map[string]string {
	t.Helper()

	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}

	defer file.Close()

	gz, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}

	entries := map[string]string{}

	for tr := tar.NewReader(gz); ; {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return entries
		}

		if err != nil {
			t.Fatal(err)
		}

		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}

		entries[header.Name] = string(data)
	}
}

func TestArchiveDataMissingSourceIsEmpty(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "data.tar.gz")

	if err := archiveData(filepath.Join(t.TempDir(), "absent"), dst); err != nil {
		t.Fatalf("archiveData() error = %v", err)
	}

	if entries := readArchiveEntries(t, dst); len(entries) != 0 {
		t.Fatalf("archive entries = %v, want none", entries)
	}
}

func TestArchiveDataWritesRegularFilesAndDirectories(t *testing.T) {
	src := filepath.Join(t.TempDir(), "data")

	if err := os.MkdirAll(filepath.Join(src, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(src, "root.txt"), []byte("root"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(src, "nested", "inner.txt"), []byte("inner"), 0o600); err != nil {
		t.Fatal(err)
	}

	// A symlink is not a regular file, so the archive must skip it rather than follow it.
	if err := os.Symlink(filepath.Join(src, "root.txt"), filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(t.TempDir(), "data.tar.gz")

	if err := archiveData(src, dst); err != nil {
		t.Fatalf("archiveData() error = %v", err)
	}

	entries := readArchiveEntries(t, dst)
	if entries["root.txt"] != "root" || entries["nested/inner.txt"] != "inner" {
		t.Fatalf("archive entries = %v, want root.txt and nested/inner.txt", entries)
	}

	if _, ok := entries["nested/"]; !ok {
		t.Fatalf("archive entries = %v, want a nested/ directory entry", entries)
	}

	if _, ok := entries["link"]; ok {
		t.Fatalf("archive entries = %v, want the symlink skipped", entries)
	}
}

func TestArchiveDataSkipsVanishingFiles(t *testing.T) {
	dir := t.TempDir()
	out := t.TempDir()

	defer churnFiles(t, dir)()

	for i := range 20 {
		if err := archiveData(dir, filepath.Join(out, strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCopyDataFilePadsShrunkenFile keeps the archive valid when a file is truncated after its header was written.
func TestCopyDataFilePadsShrunkenFile(t *testing.T) {
	var out bytes.Buffer

	if err := copyPadded(&out, strings.NewReader("ab"), 4); err != nil {
		t.Fatal(err)
	}

	if got := out.String(); got != "ab\x00\x00" {
		t.Errorf("copied %q, want the content padded with zeros", got)
	}
}

// TestOversizedSnapshotRestores checks that the import limits do not make the supervisor's own large snapshots unusable.
func TestOversizedSnapshotRestores(t *testing.T) {
	old := maxBackupTarFiles
	maxBackupTarFiles = 2

	defer func() {
		maxBackupTarFiles = old
	}()

	_, m := testBackupManager(t)
	data := filepath.Join(m.dataDir, "demo")

	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}

	for i := range 3 {
		if err := os.WriteFile(filepath.Join(data, strconv.Itoa(i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	snapshot, err := m.create(t.Context(), "demo")
	if err != nil {
		t.Fatal(err)
	}

	staged, hasData, err := m.stageData("demo", snapshot.Name)
	if err != nil || !hasData {
		t.Fatalf("stage snapshot: hasData = %t, err = %v", hasData, err)
	}

	defer os.RemoveAll(staged)

	exported, err := m.exportSnapshot("demo", snapshot.Name)
	if err != nil {
		t.Fatal(err)
	}

	imported, err := m.importSnapshot("demo", exported)
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := m.stageData("demo", imported.Name); err == nil {
		t.Error("an imported archive over the limit was extracted")
	}
}
