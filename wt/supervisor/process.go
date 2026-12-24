package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// beginRequest tracks a proxied request unless the app is already draining, so new requests cannot extend a drain.
// It also records activity for idle scale-to-zero.
func (a *app) beginRequest() bool {
	a.mu.Lock()

	defer a.mu.Unlock()

	if a.draining || a.retired {
		return false
	}

	a.requests.Add(1)

	a.inflight++
	a.lastRequest = time.Now().UTC()

	return true
}

// endRequest releases one proxied request and its idle-activity count.
func (a *app) endRequest() {
	a.mu.Lock()
	if a.inflight > 0 {
		a.inflight--
	}
	a.mu.Unlock()
	a.requests.Done()
}

// markDraining stops new proxied requests from entering the app before its in-flight requests are drained.
func (a *app) markDraining() {
	a.mu.Lock()

	a.draining = true
	a.ready = false

	a.mu.Unlock()
}

// cancelRestart stops a pending restart timer.
func (s *supervisor) cancelRestart(a *app) {
	a.mu.Lock()

	defer a.mu.Unlock()

	if a.timer != nil {
		a.timer.Stop()

		a.timer = nil
	}
}

// checkDependencyCycles returns the first app whose dependency chain loops back on itself.
func (s *supervisor) checkDependencyCycles() error {
	for _, a := range s.allApps() {
		a.mu.Lock()

		name := a.name
		deps := append([]string(nil), a.cfg.DependsOn...)

		a.mu.Unlock()

		if err := s.dependencyCycleError(name, deps); err != nil {
			return fmt.Errorf("app %s: %w", name, err)
		}
	}

	return nil
}

// kill sends SIGTERM and escalates to SIGKILL after the stop timeout.
func (s *supervisor) kill(a *app) {
	a.mu.Lock()

	cmd := a.cmd
	done := a.done

	a.mu.Unlock()

	if cmd == nil || cmd.Process == nil {
		return
	}

	log.Printf("app %s: stopping pid %d", a.name, cmd.Process.Pid)

	_ = cmd.Process.Signal(syscall.SIGTERM)

	select {
	case <-done:
	case <-time.After(stopTimeout):
		_ = cmd.Process.Kill()

		<-done
	}
}

// register installs the app in the routing tables and starts its job queue.
func (s *supervisor) register(a *app) {
	s.mu.Lock()
	if old := s.apps[a.name]; old != nil {
		s.removeAppHostsLocked(old, old.cfg)
	}

	s.apps[a.name] = a

	s.setAppHostsLocked(a, a.cfg, a.cfg)
	s.mu.Unlock()

	if s.jobs != nil {
		if err := s.jobs.start(a.name, a.cfg.JobConcurrency); err != nil {
			log.Printf("jobs %s: %v", a.name, err)
		}
	}

	s.broadcast()
}

// scheduleRestart runs restart after delay unless the app is retired or the supervisor is stopping.
func (s *supervisor) scheduleRestart(a *app, delay time.Duration) {
	a.mu.Lock()

	defer a.mu.Unlock()

	if a.retired || s.stopping.Load() {
		return
	}

	if a.timer != nil {
		a.timer.Stop()
	}

	a.timer = time.AfterFunc(delay, func() {
		if !s.stopping.Load() {
			s.restart(a)
		}
	})
}

// scheduleRetry uses the current backoff delay, with a one-second floor.
func (s *supervisor) scheduleRetry(a *app) {
	a.mu.Lock()

	delay := max(a.delay, time.Second)

	a.mu.Unlock()
	s.scheduleRestart(a, delay)
}

// restart ensures the artifact and launches a new process under the app lock.
func (s *supervisor) restart(a *app) {
	defer s.lockApp(a.name)()

	a.mu.Lock()
	if a.retired || s.stopping.Load() || a.cmd != nil {
		a.mu.Unlock()
		return
	}

	cfg := a.cfg
	dir := a.dir

	a.mu.Unlock()

	source, epoch, err := s.appSource(dir, cfg)
	if err != nil {
		log.Printf("app %s: restart: %v", a.name, err)
		s.scheduleRetry(a)

		return
	}

	a.mu.Lock()

	a.wasmEpoch = epoch
	a.digest = sourceDigest(dir, cfg.Runtime)

	a.mu.Unlock()

	if err := s.launch(a, source); err != nil {
		log.Printf("app %s: restart: %v", a.name, err)
		s.kill(a)
		s.cancelRestart(a)
		s.scheduleRetry(a)
	}
}

// finishExit resets the app after its process exits and schedules a restart unless it is retired or shutting down.
func (s *supervisor) finishExit(a *app, cmd *exec.Cmd, done chan struct{}, exitErr error, message string) {
	a.mu.Lock()
	if a.cmd != cmd {
		a.mu.Unlock()
		close(done)

		return
	}

	a.cmd = nil
	a.exited = true
	a.workPID = 0
	a.healthOK = false
	a.ready = false

	if exitErr != nil {
		a.lastError = exitErr.Error()
	}

	ran := time.Since(a.started)
	if ran > 30*time.Second {
		a.delay = time.Second
	} else {
		a.delay = min(max(a.delay*2, time.Second), 30*time.Second)
	}

	delay := a.delay
	retired := a.retired

	a.mu.Unlock()
	close(done)
	s.broadcast()

	if exitErr != nil {
		log.Printf(message, a.name, exitErr)
	}

	if retired || s.stopping.Load() {
		return
	}

	log.Printf("app %s: restarting in %s", a.name, delay)
	s.scheduleRestart(a, delay)
}

// finishRunnerExit clears the app's namespace root and runs the normal exit bookkeeping.
func (s *supervisor) finishRunnerExit(a *app, cmd *exec.Cmd, done chan struct{}, nsRoot string, event runnerEvent) {
	var exitErr error

	if event.Error != "" {
		exitErr = errors.New(event.Error)
	} else if event.Code != 0 {
		exitErr = fmt.Errorf("exited with code %d", event.Code)
	}

	if nsRoot != "" {
		_ = os.RemoveAll(nsRoot)
	}

	s.finishExit(a, cmd, done, exitErr, "app %s: exited: %v")
}

// handleRunnerEvent forwards one runner event into logs, PIDs and ports.
func (a *app) handleRunnerEvent(event runnerEvent, out io.Writer) {
	switch event.Op {
	case runnerOpOutput:
		if len(event.Data) > 0 {
			_, _ = out.Write(event.Data)
		}
	case runnerOpWork:
		a.mu.Lock()

		a.workPID = event.WorkPID

		a.mu.Unlock()
	case runnerOpPort:
		a.mu.Lock()
		if a.port == 0 {
			a.port = event.Port
		}
		a.mu.Unlock()
	}
}

// consumeRunnerStream handles one launch's events until it exits. Output buffered before the exit is written first.
func (s *supervisor) consumeRunnerStream(a *app, cmd *exec.Cmd, done chan struct{}, stream *runnerStream, out io.Writer, nsRoot string) {
	for {
		select {
		case event := <-stream.events:
			a.handleRunnerEvent(event, out)
		case exit := <-stream.exited:
			for len(stream.events) > 0 {
				a.handleRunnerEvent(<-stream.events, out)
			}

			s.finishRunnerExit(a, cmd, done, nsRoot, exit)

			return
		}
	}
}

// adoptApp rebuilds the in-memory app around a process the runner already owns.
// adoptApp rebuilds supervisor state around a process that survived handover in the runner.
func (s *supervisor) adoptApp(name, dir string, cfg appConfig, info runnerAppInfo) (*app, error) {
	if s.storage != nil {
		s.storage.setQuota(name, int64(cfg.DiskMB)<<20)
		s.storage.restoreToken(name, info.StorageToken)
	}

	logs, err := newAppLog(filepath.Join(s.cfg.stateDir, ".logs", name))
	if err != nil {
		return nil, fmt.Errorf("app logs: %w", err)
	}

	logs.setSecrets(s.appRedactionValues(name))

	var epoch bool

	if cfg.Runtime != runtimeNative {
		if artifact, err := readArtifact(dir); err == nil {
			epoch = artifact.Epoch
		}
	}

	a := &app{
		name: name,
		dir: dir,
		digest: sourceDigest(dir, cfg.Runtime),
		cfg: cfg,
		logs: logs,
		done: make(chan struct{}),
		started: info.Started,
		delay: time.Second,
		wasmEpoch: epoch,
		uid: info.UID,
		port: info.Port,
		workPID: info.WorkPID,
		ready: true,
		healthOK: true,
	}
	if a.started.IsZero() {
		a.started = time.Now().UTC()
	}

	a.lastHealthy = time.Now().UTC()
	a.nextHealth = time.Now().Add(cfg.probeInterval())

	if cfg.MaxConcurrent > 0 {
		a.slots = make(chan struct{}, cfg.MaxConcurrent)
	}

	cmd := &exec.Cmd{
		Process: &os.Process{
			Pid: info.PID,
		},
	}
	a.cmd = cmd
	a.exited = false

	s.loadResourceHistory(a)

	stream := s.runner.Stream(info.ID)
	logging := log.New(os.Stderr, "["+name+"] ", 0).Writer()

	go s.consumeRunnerStream(a, cmd, a.done, stream, io.MultiWriter(a.logs, logging), "")

	a.isolation = &isolationPlan{
		app: a,
		id: info.ID,
	}
	a.proxy = s.newProxy(a)

	s.startSchedule(a)

	return a, nil
}

// stop retires the app, cancels its restart timer and closes its isolation resources.
func (s *supervisor) stop(a *app) {
	if a == nil {
		return
	}

	a.mu.Lock()

	a.retired = true
	a.healthOK = false
	a.ready = false
	iso := a.isolation
	a.isolation = nil

	if a.timer != nil {
		a.timer.Stop()

		a.timer = nil
	}
	a.mu.Unlock()
	s.stopSchedule(a)
	s.kill(a)

	iso.close(s)
}

// createApp creates an app from a bundle and optionally leaves it asleep until its first request.
func (s *supervisor) createApp(name, dir string, cfg appConfig, asleep bool) (*app, error) {
	if err := os.MkdirAll(filepath.Join(s.cfg.stateDir, name), 0o755); err != nil {
		return nil, fmt.Errorf("state dir: %w", err)
	}

	if s.storage != nil {
		s.storage.setQuota(name, int64(cfg.DiskMB)<<20)
	}

	source, epoch, err := s.appSource(dir, cfg)
	if err != nil {
		return nil, err
	}

	logs, err := newAppLog(filepath.Join(s.cfg.stateDir, ".logs", name))
	if err != nil {
		return nil, fmt.Errorf("app logs: %w", err)
	}

	logs.setSecrets(s.appRedactionValues(name))

	a := &app{
		name: name,
		dir: dir,
		digest: sourceDigest(dir, cfg.Runtime),
		cfg: cfg,
		logs: logs,
		done: make(chan struct{}),
		started: time.Now().UTC(),
		delay: time.Second,
		wasmEpoch: epoch,
	}

	s.loadResourceHistory(a)

	// A boot-asleep app is created without a process or proxy. The first request or due job wakes it through startStopped.
	if asleep {
		a.idleStopped = true

		return a, nil
	}

	if err := s.launch(a, source); err != nil {
		s.stop(a)
		return nil, err
	}

	s.startSchedule(a)

	return a, nil
}

// drainAndStop stops routing new requests, waits for in-flight work, then stops the process.
func (s *supervisor) drainAndStop(a *app, action string) {
	if a == nil {
		return
	}

	a.markDraining()

	if !drainApp(a, drainTimeout) {
		log.Printf("%s %s: still handling requests after %s", action, a.name, drainTimeout)
	}

	s.stop(a)
}

// spawn creates an app from a bundle and starts its process and schedule.
func (s *supervisor) spawn(name, dir string, cfg appConfig) (*app, error) {
	return s.createApp(name, dir, cfg, false)
}

// storedAppConfig prefers the config a running app was started with, when it still normalises for this supervisor.
func (s *supervisor) storedAppConfig(info runnerAppInfo, name string, cfg appConfig) appConfig {
	if len(info.Config) == 0 {
		return cfg
	}

	var stored appConfig

	if err := json.Unmarshal(info.Config, &stored); err != nil {
		return cfg
	}

	normalised, err := normaliseAppConfig(stored, name, s.cfg.domain, s.cfg.tenantMode)
	if err != nil {
		return cfg
	}

	return normalised
}

// loadedAppConfig reads an app's config, preferring the one its running process was started with.
func (s *supervisor) loadedAppConfig(name string, info runnerAppInfo) (appConfig, error) {
	cfg, err := readAppConfig(filepath.Join(s.cfg.appsDir, name), name, s.cfg.domain, s.cfg.tenantMode)
	if err != nil {
		return appConfig{}, err
	}

	return s.storedAppConfig(info, name, cfg), nil
}

// loadAppEntry adopts the running app with this name, or creates it from its directory. Invalid apps are logged and skipped.
// An adopted app is removed from snapshot, so whatever remains in snapshot afterwards has no app directory.
func (s *supervisor) loadAppEntry(name string, snapshot map[string]runnerAppInfo) {
	// The runner records the directory a process was launched from. After a deploy that is the upload directory, which has since been renamed to the live one.
	dir := filepath.Join(s.cfg.appsDir, name)
	info, running := snapshot[name]

	cfg, err := s.loadedAppConfig(name, info)
	if err != nil {
		log.Printf("app %s: %v (skipped)", name, err)
		return
	}

	cfg = s.withoutReservedWildcards(cfg)

	if err := s.hostConflictError(cfg, name); err != nil {
		log.Printf("app %s: %v; skipped", name, err)
		return
	}

	if !running {
		a, err := s.createApp(name, dir, cfg, cfg.idleTimeout > 0)
		if err != nil {
			log.Printf("app %s: %v (skipped)", name, err)
			return
		}

		s.register(a)

		return
	}

	delete(snapshot, name)

	a, err := s.adoptApp(name, dir, cfg, info)
	if err != nil {
		log.Printf("app %s: adopt: %v (skipped)", name, err)

		_ = s.runner.Stop(info.ID)

		return
	}

	s.register(a)
}

// adoptableProcesses picks the live process of each app from the runner snapshot and stops the rest.
// A handover during a deploy leaves two processes for one app, or one that never finished starting.
func (s *supervisor) adoptableProcesses() map[string]runnerAppInfo {
	live := map[string]runnerAppInfo{}

	discard := func(info runnerAppInfo, reason string) {
		log.Printf("app %s: %s; stopping pid %d", info.Name, reason, info.PID)

		_ = s.runner.Stop(info.ID)
	}

	for _, info := range s.runnerSnapshot {
		if info.Port == 0 {
			discard(info, "still starting at the handover")
			continue
		}

		// An upload directory that still exists was never installed.
		if info.Dir != filepath.Join(s.cfg.appsDir, info.Name) && existsPath(info.Dir) {
			discard(info, "not installed before the handover")
			continue
		}

		other, ok := live[info.Name]
		if !ok {
			live[info.Name] = info
			continue
		}

		if other.Started.After(info.Started) {
			info, other = other, info
		}

		live[info.Name] = info

		discard(other, "replaced by a newer version")
	}

	return live
}

// adoptIsolation rebuilds the firewall for the adopted processes and removes cgroups no process uses.
func (s *supervisor) adoptIsolation(live map[string]runnerAppInfo) error {
	if s.cgroups != nil {
		keep := map[string]bool{}

		for _, info := range s.runnerSnapshot {
			keep[info.ID] = true
			// Supervisors before per-launch cgroups named them after the app.
			keep[info.Name] = true
		}

		s.cgroups.prune(keep)
	}

	if s.egress == nil || len(s.runnerSnapshot) == 0 {
		return nil
	}

	var launches []egressLaunch

	for _, info := range s.runnerSnapshot {
		if info.UID <= 0 {
			continue
		}

		launch := egressLaunch{
			app: info.Name,
			id: info.ID,
			uid: info.UID,
			port: info.Port,
		}

		// A process that is about to be stopped may reach nothing in the meantime.
		cfg, err := s.loadedAppConfig(info.Name, info)
		launch.rejectAll = err != nil || live[info.Name].ID != info.ID || !existsPath(filepath.Join(s.cfg.appsDir, info.Name))

		if err == nil && cfg.Network != "storage" {
			continue
		}

		launch.extra = cfg.Egress
		launches = append(launches, launch)
	}

	return s.egress.adopt(launches)
}

// loadApps reads the apps directory, adopts runner processes and creates the rest, asleep when they have an idle timeout.
func (s *supervisor) loadApps() error {
	snapshot := s.adoptableProcesses()

	if err := s.adoptIsolation(snapshot); err != nil {
		return fmt.Errorf("restore egress rules: %w", err)
	}

	entries, err := os.ReadDir(s.cfg.appsDir)
	if os.IsNotExist(err) {
		return os.MkdirAll(s.cfg.appsDir, 0o755)
	}

	if err != nil {
		return err
	}

	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || !validName(name) {
			continue
		}

		s.loadAppEntry(name, snapshot)
	}

	for name, info := range snapshot {
		log.Printf("app %s: running without a valid app directory; stopping it", name)

		_ = s.runner.Stop(info.ID)
	}

	return s.checkDependencyCycles()
}

// waitForPort waits for the app process to report its serve port and stores it on the app.
func (s *supervisor) waitForPort(a *app, finder *portFinder, done <-chan struct{}, deadline time.Time) error {
	timer := time.NewTimer(time.Until(deadline))

	defer timer.Stop()

	select {
	case port := <-finder.port:
		a.mu.Lock()

		a.port = port

		a.mu.Unlock()

		return nil
	case <-done:
		return errors.New("app exited before it reported a serve address")
	case <-timer.C:
		return errors.New("app did not report a serve address within the startup timeout")
	}
}

// waitReadyUntil polls the health path with exponential backoff until the deadline or process exit.
func (s *supervisor) waitReadyUntil(a *app, done <-chan struct{}, deadline time.Time) error {
	a.mu.Lock()

	health := a.cfg.Health
	port := a.port
	limit := a.cfg.startupLimit()

	a.mu.Unlock()

	target := fmt.Sprintf("http://127.0.0.1:%d%s", port, health)

	var lastFailure string

	for wait := 50 * time.Millisecond; ; {
		select {
		case <-done:
			return fmt.Errorf("app exited before %s answered", target)
		default:
		}

		timeout := min(healthCheckTimeout, max(time.Until(deadline), time.Millisecond))
		ctx, cancel := context.WithTimeout(context.Background(), timeout)

		request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			cancel()
			return err
		}

		response, err := healthClient.Do(request)

		cancel()

		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(response.Body, 512))
			_ = response.Body.Close()

			if response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices {
				return nil
			}

			lastFailure = fmt.Sprintf("status %s: %s", response.Status, strings.TrimSpace(string(body)))
		} else {
			lastFailure = err.Error()
		}

		if time.Now().After(deadline) {
			if lastFailure != "" {
				return fmt.Errorf("no healthy response on %s within %s (last: %s)", target, limit, lastFailure)
			}

			return fmt.Errorf("no response on %s within %s", target, limit)
		}

		time.Sleep(wait)

		wait = min(wait*2, time.Second)
	}
}

// waitReady applies the app's startup limit to waitReadyUntil.
func (s *supervisor) waitReady(a *app, done <-chan struct{}) error {
	a.mu.Lock()

	limit := a.cfg.startupLimit()

	a.mu.Unlock()

	return s.waitReadyUntil(a, done, time.Now().Add(limit))
}
