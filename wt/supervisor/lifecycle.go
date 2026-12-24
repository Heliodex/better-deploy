package main

import (
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

type deleteAppResponse struct {
	Name string `json:"name"`
	Purged bool `json:"purged"`
}

var errNoComponent = errors.New("app has no precompiled component")

// handleStop drains in-flight requests and stops an app without removing it; its host returns 503 until it is started again.
func (s *supervisor) handleStop(w http.ResponseWriter, r *http.Request, name string) {
	defer s.lockApp(name)()

	a, ok := s.requireApp(w, r, name)
	if !ok {
		return
	}

	a.mu.Lock()

	a.idleStopped = false

	a.mu.Unlock()
	s.drainAndStop(a, "stop")
	writeJSON(w, http.StatusOK, s.info(a))
}

// purgeAppState removes an app's database, snapshots, logs, resource history and /data files.
func (s *supervisor) purgeAppState(name string) error {
	// Hold this app's backup lock so its snapshot cannot start while its database and files disappear.
	if s.backups != nil {
		s.backups.lock(name)

		defer s.backups.unlock(name)
	}

	if s.storage != nil {
		s.storage.closeSessionsFor(name)
		s.storage.drop(name)
	}

	for _, dir := range []string{
		filepath.Join(s.cfg.stateDir, name),
		filepath.Join(s.cfg.stateDir, ".logs", name),
		filepath.Join(s.cfg.stateDir, ".storage", name),
		filepath.Join(s.cfg.stateDir, ".backups", name),
		filepath.Join(s.cfg.stateDir, ".deployments", name),
		filepath.Join(s.cfg.stateDir, ".blobs", name),
		filepath.Join(s.cfg.stateDir, ".jobs", name+".json"),
	} {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}

	resource := filepath.Join(s.cfg.stateDir, ".resources", name+".json")

	if err := os.Remove(resource); err != nil && !os.IsNotExist(err) {
		return err
	}

	if err := s.secrets.remove(name); err != nil {
		return err
	}

	return nil
}

// startStopped launches an app from its existing main.cwasm and starts its schedule. The caller holds the app lock.
func (s *supervisor) startStopped(a *app) error {
	a.mu.Lock()
	if a.cmd != nil && !a.exited && !a.retired {
		a.mu.Unlock()
		return nil
	}

	cfg := a.cfg
	dir := a.dir

	a.mu.Unlock()

	source, epoch, err := s.appSource(dir, cfg)
	if err != nil {
		return err
	}

	// A failed rollback drops the app's storage state, including its quota.
	if s.storage != nil {
		s.storage.setQuota(a.name, int64(cfg.DiskMB)<<20)
	}

	s.stopSchedule(a)
	a.mu.Lock()

	retired, idleStopped, done := a.retired, a.idleStopped, a.done
	a.retired = false
	a.draining = false
	a.idleStopped = false
	a.lastRequest = time.Now().UTC()
	a.delay = time.Second
	a.wasmEpoch = epoch
	a.digest = sourceDigest(dir, cfg.Runtime)

	a.mu.Unlock()

	if err := s.launch(a, source); err != nil {
		a.mu.Lock()
		// Without a process no exit schedules a retry, so the app goes back to how it was stopped and an idle one can be woken again.
		if a.done == done {
			a.retired = retired
			a.idleStopped = idleStopped
		}
		a.mu.Unlock()

		return err
	}

	s.startSchedule(a)

	if s.jobs != nil {
		if err := s.jobs.start(a.name, a.cfg.JobConcurrency); err != nil {
			log.Printf("jobs %s: %v", a.name, err)
		}
	}

	a.sampleResources(time.Now())

	return nil
}

// handleStart relaunches a stopped app from its existing main.cwasm.
func (s *supervisor) handleStart(w http.ResponseWriter, r *http.Request, name string) {
	defer s.lockApp(name)()

	a, ok := s.requireApp(w, r, name)
	if !ok {
		return
	}

	a.mu.Lock()

	running := a.cmd != nil && !a.exited

	a.mu.Unlock()

	if running {
		writeError(w, http.StatusConflict, "app is already running")
		return
	}

	s.cancelRestart(a)

	if err := s.startStopped(a); err != nil {
		log.Printf("start %s: %v", name, err)

		status := http.StatusBadGateway

		if errors.Is(err, errNoComponent) {
			status = http.StatusInternalServerError
		}

		writeError(w, status, "app did not start: "+err.Error())

		return
	}

	writeJSON(w, http.StatusOK, s.info(a))
}

// unregister removes an app from the live maps and notifies the panel. Its process and files are left to the caller.
func (s *supervisor) unregister(a *app) {
	s.mu.Lock()
	if s.apps[a.name] == a {
		delete(s.apps, a.name)
	}

	s.removeAppHostsLocked(a, a.cfg)
	s.mu.Unlock()

	if s.jobs != nil {
		s.jobs.stop(a.name)
	}

	s.broadcast()
}

// handleDelete removes an app's code and process. State is kept unless ?purge=1 is set.
func (s *supervisor) handleDelete(w http.ResponseWriter, r *http.Request, name string) {
	defer s.lockApp(name)()

	a, ok := s.requireApp(w, r, name)
	if !ok {
		return
	}

	var purge bool

	if value := r.URL.Query().Get("purge"); value != "" {
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			writeError(w, http.StatusBadRequest, "purge must be a boolean")
			return
		}

		purge = parsed
	}

	// Deploys waiting for the app lock would otherwise install the app again right after the delete.
	s.cancelDeploymentRuns(name)
	s.unregister(a)

	if s.bus != nil {
		s.bus.remove(name)
	}

	s.drainAndStop(a, "delete")

	// KV data is ephemeral, so it goes with the app even when durable state is kept.
	if s.storage != nil {
		s.storage.kv.drop(name)
	}

	if a.logs != nil {
		a.logs.close()
	}

	s.clearAppDataQuota(name, a)

	if err := os.RemoveAll(filepath.Join(s.cfg.appsDir, name)); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if purge {
		if err := s.purgeAppState(name); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	if s.deployments != nil {
		if err := s.deployments.clearReplay(name); err != nil {
			log.Printf("deploy replay %s: %v", name, err)
		}
	}

	writeJSON(w, http.StatusOK, deleteAppResponse{
		Name: name,
		Purged: purge,
	})
}
