// Per-process rlimits applied after the app process starts.

package main

import "golang.org/x/sys/unix"

type rlimitSpec struct {
	Resource int
	Name string
	Value uint64
}

// defaultNofileLimit leaves wasmtime room for its listener, proxy connections and storage sockets.
const defaultNofileLimit = 1_024

// rlimitPlan derives the app's per-process hard limits. disk_mb becomes a per-file backstop through RLIMIT_FSIZE.
func rlimitPlan(cfg appConfig) []rlimitSpec {
	plan := []rlimitSpec{
		{
			Resource: unix.RLIMIT_NOFILE,
			Name: "RLIMIT_NOFILE",
			Value: defaultNofileLimit,
		},
	}

	if cfg.DiskMB > 0 {
		plan = append(plan, rlimitSpec{
			Resource: unix.RLIMIT_FSIZE,
			Name: "RLIMIT_FSIZE",
			Value: uint64(cfg.DiskMB) << 20,
		})
	}

	return append(plan, rlimitSpec{
		Resource: unix.RLIMIT_CORE,
		Name: "RLIMIT_CORE",
		Value: 0,
	})
}
