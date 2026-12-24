// Idle scale-to-zero: apps sleep after an idle timeout, default ten minutes, and start again on the next request.

package main

import (
	"errors"
	"log"
	"time"
)

const (
	// idleMonitorInterval is how often the supervisor checks whether an app has been idle long enough to stop.
	idleMonitorInterval = time.Second

	// wakeLockTimeout bounds how long a wake waits for a deploy, restart or other operation on the app.
	wakeLockTimeout = 2 * time.Second
)

// idleEligibleLocked reports whether the idle monitor may stop the app. The caller holds a.mu.
func (a *app) idleEligibleLocked() bool {
	if a.cfg.idleTimeout <= 0 || a.idleStopped || a.retired || a.starting || a.draining {
		return false
	}

	return len(a.cfg.Schedule) == 0 && a.cmd != nil && !a.exited && a.inflight == 0
}

// idleDue reports whether a running app has been idle long enough. The caller must not hold a.mu.
func (a *app) idleDue(now time.Time) bool {
	a.mu.Lock()

	defer a.mu.Unlock()

	if !a.idleEligibleLocked() {
		return false
	}

	last := a.lastRequest
	if last.IsZero() {
		last = a.started
	}

	return !last.IsZero() && now.Sub(last) >= a.cfg.idleTimeout
}

// idleState reports whether the app was stopped by the idle monitor rather than an operator.
func (a *app) idleState() bool {
	a.mu.Lock()

	defer a.mu.Unlock()

	return a.idleStopped
}

// markIdleStopped rechecks the idle state under the app lock and marks the app as idle-stopped so a concurrent request knows to start it.
func (a *app) markIdleStopped() bool {
	a.mu.Lock()

	defer a.mu.Unlock()

	if !a.idleEligibleLocked() {
		return false
	}

	a.idleStopped = true

	return true
}

// needsWake reports whether the idle monitor stopped the app and nothing has started it since.
func (a *app) needsWake() bool {
	a.mu.Lock()

	defer a.mu.Unlock()

	return a.idleStopped && (a.cmd == nil || a.exited)
}

// stopIdleApps checks every app once and stops those whose idle timeout has elapsed and that have no queued job work.
func (s *supervisor) stopIdleApps(now time.Time) {
	for _, a := range s.allApps() {
		if !a.idleDue(now) {
			continue
		}

		if s.jobs != nil && s.jobs.busy(a.name) {
			continue
		}

		if !a.markIdleStopped() {
			continue
		}

		log.Printf("app %s: stopping after idle", a.name)
		s.drainAndStop(a, "idle")
	}
}

// monitorIdle stops apps that have gone too long without client traffic.
func (s *supervisor) monitorIdle() {
	ticker := time.NewTicker(idleMonitorInterval)

	defer ticker.Stop()

	for range ticker.C {
		if s.stopping.Load() {
			return
		}

		s.stopIdleApps(time.Now())
	}
}

// wakeLocked starts an idle app. The caller holds a.startMu, so concurrent wakes share one launch.
// The app lock keeps a wake from reviving an app that is being stopped, deleted or replaced. It is only tried until the deadline, because its holder may be waiting for a request that needs this app: a deploy whose new version calls its own host while migrating, or two apps that call each other while starting.
func (s *supervisor) wakeLocked(a *app, deadline time.Time) error {
	if !a.needsWake() {
		return nil
	}

	unlock, ok := s.tryLockApp(a.name, deadline)
	if !ok {
		return errors.New("another operation on the app is in progress")
	}

	defer unlock()

	if s.stopping.Load() || s.lookup(a.name) != a {
		return errors.New("app is no longer registered")
	}

	// A stop that finished while this waited clears the idle mark.
	if !a.needsWake() {
		return nil
	}

	log.Printf("app %s: waking after idle", a.name)

	return s.startStopped(a)
}

// wakeIdleApp starts an app that the idle monitor stopped. It is safe to call for a running app, but not with the app lock held.
func (s *supervisor) wakeIdleApp(a *app) error {
	if !a.needsWake() {
		return nil
	}

	deadline := time.Now().Add(wakeLockTimeout)

	a.startMu.Lock()

	defer a.startMu.Unlock()

	return s.wakeLocked(a, deadline)
}

// wakeIdleAppAsync starts an app in the background unless a wake is already running.
func (s *supervisor) wakeIdleAppAsync(a *app) {
	go func() {
		if !a.startMu.TryLock() {
			return
		}

		defer a.startMu.Unlock()

		if err := s.wakeLocked(a, time.Now().Add(wakeLockTimeout)); err != nil {
			log.Printf("app %s: wake after idle: %v", a.name, err)
		}
	}()
}
