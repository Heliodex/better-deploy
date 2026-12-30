package main

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

func TestAppServeArgsSerialisesInstances(t *testing.T) {
	if args := appServeArgs("x86_64-test", appConfig{
		Network: "none",
	}, true); !slices.Contains(args, "--max-instance-concurrent-reuse-count=1") {
		t.Errorf("wasmtime args do not limit concurrent instance reuse: %v", args)
	}
}

func TestEpochMismatch(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		epoch, ok bool
	}{
		{
			name: "needs epoch",
			output: "Caused by:\n    Module was compiled with epoch interruption but it is not enabled for the host",
			epoch: true,
			ok: true,
		},
		{
			name: "needs no epoch",
			output: "Caused by:\n    Module was compiled without epoch interruption but it is enabled for the host",
			epoch: false,
			ok: true,
		},
		{
			name: "unrelated",
			output: "wasmtime exited before it reported a serve address",
			epoch: false,
			ok: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if epoch, ok := epochMismatch(tc.output); ok != tc.ok || epoch != tc.epoch {
				t.Errorf("epochMismatch() = %t, %t; want %t, %t", epoch, ok, tc.epoch, tc.ok)
			}
		})
	}
}

func TestNamespaceDeniedIgnoresAppOutput(t *testing.T) {
	output := newLogRing()

	fmt.Fprintln(output, "open /etc/thing: permission denied")

	exited := withLaunchLog("main", output, errors.New("app exited before it reported a serve address"))
	if namespaceDenied(exited) {
		t.Error("app output matched a namespace failure")
	}

	if !namespaceDenied(fmt.Errorf("%w: %w", errNamespaceSetup, exited)) {
		t.Error("a helper setup failure did not match")
	}

	if !namespaceDenied(fmt.Errorf("%w: fork/exec /x: permission denied", errAppStart)) {
		t.Error("a runner start failure did not match")
	}
}
