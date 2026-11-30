package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type appEnvBuilder struct {
	extraArgs []string
	env []string
	index map[string]int
}

func newAppEnvBuilder() *appEnvBuilder {
	return &appEnvBuilder{index: map[string]int{}}
}

func (b *appEnvBuilder) set(key, value string) {
	if i, ok := b.index[key]; ok {
		b.env[i] = key + "=" + value
		return
	}

	b.index[key] = len(b.env)
	b.extraArgs = append(b.extraArgs, "--env", key)
	b.env = append(b.env, key+"="+value)
}

// appEnv builds the --env pairs and process environment, resolving secret references first.
func (s *supervisor) appEnv(a *app, cfg appConfig, namespaced bool) (extraArgs, env []string, err error) {
	builder := newAppEnvBuilder()

	if namespaced {
		// These paths exist inside the minimal root. App config can override them below.
		builder.set("TMPDIR", "/tmp")
		builder.set("HOME", "/data")
	}

	if err := s.addConfiguredAppEnv(builder, a, cfg); err != nil {
		return nil, nil, err
	}

	if err := s.addRuntimeAppEnv(builder, a, cfg, namespaced); err != nil {
		return nil, nil, err
	}

	s.addPlatformAppEnv(builder, a, cfg)

	return builder.extraArgs, builder.env, nil
}

func (s *supervisor) addConfiguredAppEnv(builder *appEnvBuilder, a *app, cfg appConfig) error {
	for _, key := range sortedKeys(cfg.Env) {
		value := cfg.Env[key]

		if name, ok := strings.CutPrefix(value, secretRefPrefix); ok {
			secret, found := s.secrets.get(a.name, name)
			if !found {
				return fmt.Errorf("env %s: secret %q is not set for app %s", key, name, a.name)
			}

			value = secret
		}

		builder.set(key, value)
	}

	return nil
}

func (s *supervisor) addRuntimeAppEnv(builder *appEnvBuilder, a *app, cfg appConfig, namespaced bool) error {
	if cfg.MemoryMB > 0 {
		if cfg.Runtime == runtimeNative {
			builder.set("GOMEMLIMIT", fmt.Sprintf("%dMiB", cfg.MemoryMB))
		} else {
			builder.extraArgs = append(builder.extraArgs, "-W", fmt.Sprintf("max-memory-size=%d", cfg.MemoryMB<<20))
		}
	}

	if cfg.Runtime != runtimeNative {
		return nil
	}

	builder.set("WT_APP_LISTEN", serveAddr)

	if cfg.CPUMillicores > 0 {
		builder.set("GOMAXPROCS", strconv.Itoa(max(1, (cfg.CPUMillicores-1)/millicoresPerCPU+1)))
	}

	if namespaced {
		builder.set("WT_DATA_DIR", "/data")
		return nil
	}

	dataDir := filepath.Join(s.cfg.stateDir, a.name)
	tmpDir := filepath.Join(dataDir, ".tmp")

	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return fmt.Errorf("native app temp dir: %w", err)
	}

	builder.set("HOME", dataDir)
	builder.set("TMPDIR", tmpDir)
	builder.set("WT_DATA_DIR", dataDir)

	return nil
}

func (s *supervisor) addPlatformAppEnv(builder *appEnvBuilder, a *app, cfg appConfig) {
	if s.storage != nil {
		token := s.storage.tokenFor(a.name)

		builder.set("WT_STORAGE_URL", s.storage.url())
		builder.set("WT_STORAGE_TOKEN", token)
		builder.set(appTokenEnv, token)
	}

	if s.blobs != nil {
		builder.set(appNameEnv, a.name)
		builder.set(blobSecretEnv, s.blobs.secretFor(a.name))
		builder.set(blobPrefixEnv, blobPrefix)
	}

	if cfg.Identity == identityModePlatform {
		if secret := s.identitySecretFor(a.name); secret != "" {
			builder.set(identitySecretEnv, secret)
		}
	}

	if s.fetch == nil {
		return
	}

	builder.set(appNameEnv, a.name)
	builder.set(appFetchURLEnv, s.fetch.url())

	apps := s.allApps()
	names := make([]string, 0, len(apps))

	for _, other := range apps {
		if other.name != a.name {
			names = append(names, other.name)
		}
	}

	slices.Sort(names)

	for _, name := range names {
		builder.set(appURLEnvName(name), s.fetch.appURL(name))
	}
}
