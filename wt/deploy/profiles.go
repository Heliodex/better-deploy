package main

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type (
	// fileProfile is one named deploy target: its supervisor, token and optional app-host suffix.
	fileProfile struct {
		Host string `json:"host,omitempty"`
		Token string `json:"token,omitempty"`
		AppDomain string `json:"app_domain,omitempty"`
	}

	// fileConfig is the optional ~/.config/wt/config.json shared by CLI commands.
	fileConfig struct {
		Host string `json:"host,omitempty"`
		Token string `json:"token,omitempty"`
		Profile string `json:"profile,omitempty"`
		Profiles map[string]fileProfile `json:"profiles,omitempty"`
		Wasmtime string `json:"wasmtime,omitempty"`
		Target string `json:"target,omitempty"`
		AppHost string `json:"app_host,omitempty"`
		AppDomain string `json:"app_domain,omitempty"`
	}
)

// activeProfileName resolves the profile from a flag, WT_PROFILE and the config default.
func activeProfileName(flagValue string, cfg fileConfig) string {
	return firstNonEmpty(flagValue, os.Getenv("WT_PROFILE"), cfg.Profile)
}

// defaultConfigPath returns WT_CONFIG, then the XDG config path, then ~/.config/wt/config.json.
func defaultConfigPath() string {
	if value := strings.TrimSpace(os.Getenv("WT_CONFIG")); value != "" {
		return value
	}

	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "wt", "config.json")
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}

	return filepath.Join(home, ".config", "wt", "config.json")
}

// flagValueArg finds the last value of a global flag before parsing, matching the flag package's single- and double-dash forms and its repeated-flag behaviour.
func flagValueArg(args []string, name string) (value string) {
	for index := 0; index < len(args); index++ {
		if args[index] == "--" {
			break
		}

		key, inline, hasValue := strings.Cut(args[index], "=")
		if key != "-"+name && key != "--"+name {
			continue
		}

		if hasValue {
			value = inline
			continue
		}

		if index+1 < len(args) {
			index++
			value = args[index]
		}
	}

	return
}

// configArg finds --config before flag parsing so file defaults can seed the flag values.
func configArg(args []string) string {
	return flagValueArg(args, "config")
}

func loadFileConfig(explicit string) (fileConfig, error) {
	path := explicit
	if path == "" {
		path = defaultConfigPath()
	}

	if path == "" {
		return fileConfig{}, nil
	}

	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return fileConfig{}, nil
	}

	if err != nil {
		return fileConfig{}, fmt.Errorf("config %s: %w", path, err)
	}

	var cfg fileConfig

	if err := json.Unmarshal(data, &cfg); err != nil {
		return fileConfig{}, fmt.Errorf("config %s: %w", path, err)
	}

	warnInsecureConfig(path, cfg.Token)

	return cfg, nil
}

// profileArg finds --profile before flag parsing so a profile can seed the flag values.
func profileArg(args []string) string {
	return flagValueArg(args, "profile")
}

// profileNames lists the configured profiles in a stable order.
func profileNames(cfg fileConfig) []string {
	names := make([]string, 0, len(cfg.Profiles))

	for name := range cfg.Profiles {
		names = append(names, name)
	}

	slices.Sort(names)

	return names
}

// resolveProfile returns the selected profile, or the top-level host and token when no profile is selected.
func resolveProfile(cfg fileConfig, name string) (fileProfile, error) {
	if name == "" {
		return fileProfile{
			Host: cfg.Host,
			Token: cfg.Token,
			AppDomain: cfg.AppDomain,
		}, nil
	}

	profile, ok := cfg.Profiles[name]
	if !ok {
		names := profileNames(cfg)
		if len(names) == 0 {
			return fileProfile{}, fmt.Errorf("unknown profile %q; no profiles are configured", name)
		}

		return fileProfile{}, fmt.Errorf("unknown profile %q; configured profiles: %s", name, strings.Join(names, ", "))
	}

	return profile, nil
}
