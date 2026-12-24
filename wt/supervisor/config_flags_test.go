package main

import (
	"bytes"
	"flag"
	"strings"
	"testing"
)

// parseTestFlags binds the supervisor flags to a private flag set and returns the config, temp budget and usage output.
func parseTestFlags(t *testing.T, args ...string) (config, int64, string) {
	t.Helper()

	previous := flag.CommandLine

	defer func() {
		flag.CommandLine = previous
	}()

	var (
		cfg config
		diskBudgetMB, tempBudgetMB int64
		output bytes.Buffer
	)

	flag.CommandLine = flag.NewFlagSet("wt-supervisor", flag.ContinueOnError)

	flag.CommandLine.SetOutput(&output)
	bindConfigFlags(&cfg, &diskBudgetMB, &tempBudgetMB)

	_ = flag.CommandLine.Parse(args)

	return cfg, tempBudgetMB, output.String()
}

func TestUsageHidesToken(t *testing.T) {
	t.Setenv("WT_TOKEN", "super-secret-token")

	if _, _, usage := parseTestFlags(t, "-typo"); strings.Contains(usage, "super-secret-token") || !strings.Contains(usage, "-token") {
		t.Error("usage printed WT_TOKEN or lost the token flag")
	}

	if cfg, _, _ := parseTestFlags(t); cfg.token != "super-secret-token" {
		t.Errorf("token = %q, want the environment value", cfg.token)
	}
}

func TestZeroTempBudgetIsUnlimited(t *testing.T) {
	for value, want := range map[string]int64{
		"": defaultStorageTempBudgetMB,
		"0": 0,
		"64": 64,
		"-1": defaultStorageTempBudgetMB,
	} {
		t.Setenv("WT_STORAGE_TEMP_BUDGET_MB", value)

		if _, got, _ := parseTestFlags(t); got != want {
			t.Errorf("WT_STORAGE_TEMP_BUDGET_MB=%q gives %d, want %d", value, got, want)
		}
	}
}
