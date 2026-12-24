package main

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testDevSupervisor starts a fake supervisor script on addr and returns the start error.
func testDevSupervisor(t *testing.T, script, addr string) error {
	t.Helper()

	path := filepath.Join(t.TempDir(), "supervisor")

	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), privateDirMode); err != nil {
		t.Fatal(err)
	}

	stop, err := startDevSupervisor(path, &devConfig{}, "", "", addr, "127.0.0.1:0", "")
	if err == nil {
		stop()
	}

	return err
}

func TestStartDevSupervisorRejectsBusyPort(t *testing.T) {
	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	defer listener.Close()

	go func() {
		_ = http.Serve(listener, http.NotFoundHandler()) //nolint:gosec // A loopback test server needs no timeouts.
	}()

	if err := testDevSupervisor(t, "exit 1", listener.Addr().String()); err == nil || !strings.Contains(err.Error(), "address already in use") {
		t.Errorf("error = %v, want the busy port", err)
	}
}

func TestStartDevSupervisorReportsExit(t *testing.T) {
	port, err := freeLocalPort()
	if err != nil {
		t.Fatal(err)
	}

	addr := (&net.TCPAddr{
		IP: net.IPv4(127, 0, 0, 1),
		Port: port,
	}).String()

	if err := testDevSupervisor(t, "exit 3", addr); err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Errorf("error = %v, want the exit status", err)
	}
}
