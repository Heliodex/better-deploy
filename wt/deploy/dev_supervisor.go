package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// devAddresses returns the loopback app and admin listener addresses.
func devAddresses(cfg *devConfig) (addr, adminAddr string) {
	return fmt.Sprintf("127.0.0.1:%d", cfg.port), fmt.Sprintf("127.0.0.1:%d", cfg.adminPort)
}

// devEnv overrides the supervisor settings for local development, keeping the rest of the environment.
func devEnv(appsDir, stateDir, addr, adminAddr, wasmtime, target string) []string {
	values := map[string]string{
		"WT_ADMIN_LISTEN": adminAddr,
		"WT_APPS_DIR": appsDir,
		"WT_APPS_DOMAIN": "localhost",
		"WT_LISTEN": addr,
		"WT_STATE_DIR": stateDir,
		"WT_TLS_CERT": "",
		"WT_TLS_KEY": "",
		"WT_TOKEN": "dev",
		"WT_WASMTIME": wasmtime,
		"WT_WASMTIME_TARGET": target,
	}
	out := make([]string, 0, len(os.Environ())+len(values))

	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")

		if _, skip := values[key]; skip {
			continue
		}

		out = append(out, entry)
	}

	for _, key := range slices.Sorted(maps.Keys(values)) {
		out = append(out, key+"="+values[key])
	}

	return out
}

func executable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}

	return info.Mode()&0o111 != 0
}

// findSupervisor locates the supervisor binary: --supervisor, WT_SUPERVISOR, PATH, then a monorepo sibling build.
func findSupervisor(cfg *devConfig, workDir string) (string, error) {
	if cfg.supervisor != "" {
		if !executable(cfg.supervisor) {
			return "", fmt.Errorf("supervisor %q is not executable", cfg.supervisor)
		}

		return cfg.supervisor, nil
	}

	value := strings.TrimSpace(os.Getenv("WT_SUPERVISOR"))
	if value != "" && !executable(value) {
		return "", fmt.Errorf("supervisor %q is not executable", value)
	}

	if value != "" {
		return value, nil
	}

	// Prefer the monorepo source over a possibly stale wt-supervisor earlier on PATH.
	src, err := filepath.Abs(filepath.Join(cfg.dir, "..", "..", "supervisor"))
	if err == nil && dirHasGoMod(src) {
		out := filepath.Join(workDir, "wt-supervisor")

		fmt.Fprintln(os.Stderr, "dev: building supervisor from", src)

		cmd := exec.CommandContext(context.Background(), "go", "build", "-o", out, ".")
		cmd.Dir = src
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr

		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("build supervisor: %w", err)
		}

		return out, nil
	}

	if path, err := exec.LookPath("wt-supervisor"); err == nil {
		return path, nil
	}

	return "", errors.New("no wt-supervisor in PATH; pass --supervisor or set WT_SUPERVISOR")
}

// prepareDevState creates the apps and state directories the dev supervisor uses.
func prepareDevState(workDir string) (appsDir, stateDir string, err error) {
	appsDir = filepath.Join(workDir, "apps")
	stateDir = filepath.Join(workDir, "state")

	for _, dir := range []string{appsDir, stateDir} {
		if err := os.MkdirAll(dir, privateDirMode); err != nil {
			return "", "", fmt.Errorf("create %s: %w", dir, err)
		}
	}

	return appsDir, stateDir, nil
}

// checkPortFree fails when another process, often an earlier wt dev, already serves the address and would answer the health check.
func checkPortFree(address string) error {
	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(context.Background(), "tcp", address)
	if err != nil {
		return fmt.Errorf("dev supervisor port: %w; stop the other process or pass --port", err)
	}

	return listener.Close()
}

// probeHealthy reports whether url answers with a success status.
func probeHealthy(client *http.Client, url string) bool {
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		return false
	}

	resp, err := client.Do(request)
	if err != nil {
		return false
	}

	defer resp.Body.Close()

	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// waitHealthy polls url until it is healthy, the supervisor exits or the timeout expires.
func waitHealthy(url string, timeout time.Duration, exited <-chan error) error {
	client := &http.Client{
		Timeout: 2 * time.Second,
	}

	for deadline := time.Now().Add(timeout); !probeHealthy(client, url); {
		if time.Now().After(deadline) {
			return fmt.Errorf("supervisor did not answer %s within %s", url, timeout)
		}

		select {
		case err := <-exited:
			return fmt.Errorf("supervisor exited during startup: %w", cmp.Or(err, errors.New("exit status 0")))
		case <-time.After(devRetryDelay):
		}
	}

	return nil
}

// startDevSupervisor starts the supervisor binary, waits for its health endpoint and returns a function that stops it.
func startDevSupervisor(supervisor string, cfg *devConfig, appsDir, stateDir, addr, adminAddr, target string) (func(), error) {
	for _, address := range []string{addr, adminAddr} {
		if err := checkPortFree(address); err != nil {
			return nil, err
		}
	}

	cmd := exec.CommandContext(context.Background(), supervisor)
	cmd.Env = devEnv(appsDir, stateDir, addr, adminAddr, cfg.wasmtime, target)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start supervisor: %w", err)
	}

	exited := make(chan error, 1)

	go func() {
		defer close(exited)

		exited <- cmd.Wait()
	}()

	stop := func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)

		// Drain the exit status, if startup has not already read it, and then wait for the close.
		for range exited {
			continue
		}
	}

	if err := waitHealthy("http://"+addr+"/healthz", devProbeTimeout, exited); err != nil {
		stop()

		return nil, err
	}

	return stop, nil
}
