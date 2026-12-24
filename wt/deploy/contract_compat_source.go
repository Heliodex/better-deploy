package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// compatRepoPath returns the app directory relative to the repository root, with a trailing slash.
func compatRepoPath(dir string) (string, error) {
	cmd := exec.CommandContext(context.Background(), "git", "-C", dir, "rev-parse", "--show-prefix")

	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("read repo prefix: %w", err)
	}

	return strings.TrimSpace(string(out)), nil
}

// compatSourceAtRef reads the tracked contract module at one ref, and reports false when the app had none.
func compatSourceAtRef(dir, ref, web string) (string, bool, error) {
	verify := exec.CommandContext(context.Background(), "git", "-C", dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}")

	if err := verify.Run(); err != nil {
		return "", false, fmt.Errorf("unknown git ref %s", ref)
	}

	prefix, err := compatRepoPath(dir)
	if err != nil {
		return "", false, err
	}

	path := prefix + filepath.ToSlash(filepath.Join(web, "src", "lib", "contract.ts"))
	exists := exec.CommandContext(context.Background(), "git", "-C", dir, "cat-file", "-e", ref+":"+path)

	if err := exists.Run(); err != nil {
		return "", false, nil
	}

	show := exec.CommandContext(context.Background(), "git", "-C", dir, "show", ref+":"+path)

	data, err := show.Output()
	if err != nil {
		return "", false, fmt.Errorf("read %s at %s: %w", path, ref, err)
	}

	return string(data), true, nil
}

// gitWorkTree reports whether dir sits inside a git work tree.
func gitWorkTree(dir string) bool {
	cmd := exec.CommandContext(context.Background(), "git", "-C", dir, "rev-parse", "--is-inside-work-tree")

	return cmd.Run() == nil
}

// loadCompatDocs parses every schema document in the generated tree.
func loadCompatDocs(generatedDir string) (map[string]map[string]any, error) {
	files, err := contractSchemaFiles(generatedDir)
	if err != nil {
		return nil, err
	}

	docs := make(map[string]map[string]any, len(files))

	for name, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}

		var doc map[string]any

		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}

		docs[name] = doc
	}

	return docs, nil
}

// generateCompatBaseline derives the schema documents at one ref from the tracked contract module,
// so the check works even though generated schemas are ignored by git.
func generateCompatBaseline(dir, web, appName, ref string) (map[string]map[string]any, error) {
	source, ok, err := compatSourceAtRef(dir, ref, web)
	if err != nil || !ok {
		return map[string]map[string]any{}, err
	}

	file, err := os.CreateTemp(filepath.Join(dir, web, "src", "lib"), ".wt-baseline-*.ts")
	if err != nil {
		return nil, err
	}

	sourcePath := file.Name()

	defer os.Remove(sourcePath)

	if _, err := file.WriteString(source); err != nil {
		file.Close()
		return nil, err
	}

	if err := file.Close(); err != nil {
		return nil, err
	}

	outDir, err := os.MkdirTemp(dir, ".wt-compat-baseline-*")
	if err != nil {
		return nil, err
	}

	defer os.RemoveAll(outDir)

	module := "./src/lib/" + strings.TrimSuffix(filepath.Base(sourcePath), ".ts")

	if err := runContractSchemas(filepath.Join(dir, web), appName, outDir, module, true); err != nil {
		return nil, err
	}

	return loadCompatDocs(outDir)
}
