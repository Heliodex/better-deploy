package main

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestCanceledJobRunCannotCompleteRetry cancels and retries a job while its first call is still in flight.
func TestCanceledJobRunCannotCompleteRetry(t *testing.T) {
	t.Parallel()

	calls := make(chan chan int)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		status := make(chan int)
		calls <- status

		w.WriteHeader(<-status)
	}))

	defer server.Close()

	manager := newJobManager(filepath.Join(t.TempDir(), "jobs"), &supervisor{
		apps: map[string]*app{
			"demo": {
				name: "demo",
				port: serverPort(t, server),
			},
		},
	})

	store, err := newJobStore(manager, "demo", manager.path("demo"), 2)
	if err != nil {
		t.Fatal(err)
	}

	defer store.close()

	job, _, err := store.enqueue(jobEnqueueRequest{
		Path: "/run",
		MaxAttempts: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	waitRunning := func(want int) {
		t.Helper()

		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			store.mu.Lock()

			running := store.running

			store.mu.Unlock()

			if running == want {
				return
			}

			if time.Now().After(deadline) {
				t.Fatalf("%d jobs running, want %d", running, want)
			}
		}
	}

	store.dispatch()

	first := <-calls

	if _, err := store.cancel(job.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := store.retry(job.ID); err != nil {
		t.Fatal(err)
	}

	store.dispatch()

	second := <-calls

	first <- http.StatusOK

	waitRunning(1)

	if got, _ := store.get(job.ID); got.Status != jobStatusRunning {
		t.Fatalf("the canceled call marked the retry %s", got.Status)
	}

	second <- http.StatusInternalServerError

	waitRunning(0)

	if got, _ := store.get(job.ID); got.Status != jobStatusDead {
		t.Fatalf("status %s, want dead", got.Status)
	}
}

// TestJobInterruptedByCloseIsRequeued checks that a shutdown does not spend a job's last attempt.
func TestJobInterruptedByCloseIsRequeued(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))

	defer server.Close()

	manager := newJobManager(filepath.Join(t.TempDir(), "jobs"), &supervisor{
		apps: map[string]*app{
			"demo": {
				name: "demo",
				port: serverPort(t, server),
			},
		},
	})

	store, err := newJobStore(manager, "demo", manager.path("demo"), 1)
	if err != nil {
		t.Fatal(err)
	}

	job, _, err := store.enqueue(jobEnqueueRequest{
		Path: "/run",
		MaxAttempts: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	store.dispatch()
	<-started
	store.close()

	for deadline := time.Now().Add(5 * time.Second); store.busy(); {
		if time.Now().After(deadline) {
			t.Fatal("job did not stop")
		}

		time.Sleep(5 * time.Millisecond)
	}

	reloaded, err := newJobStore(manager, "demo", manager.path("demo"), 1)
	if err != nil {
		t.Fatal(err)
	}

	if got, _ := reloaded.get(job.ID); got.Status != jobStatusPending || got.Attempts != 0 {
		t.Fatalf("status %s after %d attempts: %s", got.Status, got.Attempts, got.LastError)
	}
}

func TestPruneTerminalJobs(t *testing.T) {
	jobs := make([]appJob, 0, jobTerminalRetention+3)

	for index := range jobTerminalRetention + 2 {
		jobs = append(jobs, appJob{
			ID: fmt.Sprintf("done-%d", index),
			Status: jobStatusSucceeded,
		})
	}

	jobs = append(jobs, appJob{
		ID: "pending",
		Status: jobStatusPending,
	})
	pruned := pruneTerminalJobs(jobs)

	if len(pruned) != jobTerminalRetention+1 {
		t.Fatalf("pruned length = %d, want %d", len(pruned), jobTerminalRetention+1)
	}

	if pruned[len(pruned)-1].ID != "pending" {
		t.Errorf("pending job was not retained: %+v", pruned[len(pruned)-1])
	}

	if pruned[0].ID != "done-2" {
		t.Errorf("oldest retained job = %q, want done-2", pruned[0].ID)
	}
}

func jobTestSupervisor(t *testing.T, port int) (*supervisor, *jobManager) {
	t.Helper()

	s := testSupervisor()
	a := &app{
		name: "demo",
		port: port,
		cfg: appConfig{
			Host: "demo.localhost",
			JobConcurrency: 1,
		},
		cmd: &exec.Cmd{},
		ready: true,
	}
	s.apps["demo"] = a
	s.hosts["demo.localhost"] = a
	manager := newJobManager(t.TempDir(), s)
	s.jobs = manager

	t.Cleanup(manager.close)

	if err := manager.start("demo", 1); err != nil {
		t.Fatal(err)
	}

	return s, manager
}

func TestJobQueueCancelAndAPI(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	defer target.Close()

	address, ok := target.Listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("listener address = %T, want *net.TCPAddr", target.Listener.Addr())
	}

	s, manager := jobTestSupervisor(t, address.Port)
	store := manager.store("demo")

	job, _, err := store.enqueue(jobEnqueueRequest{
		Path: "/work",
		RunAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/apps/demo/jobs/"+job.ID+"/cancel", nil)

	req.Header.Set("Authorization", "Bearer secret")
	s.handleApp(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d: %s", rec.Code, rec.Body.String())
	}

	job, _ = store.get(job.ID)

	if job.Status != jobStatusCanceled {
		t.Errorf("canceled job = %+v", job)
	}
}

func waitJob(t *testing.T, store *jobStore, id, status string) appJob {
	t.Helper()

	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if job, ok := store.get(id); ok && job.Status == status {
			return job
		}

		time.Sleep(20 * time.Millisecond)
	}

	job, _ := store.get(id)

	t.Fatalf("job %s did not reach %s: %+v", id, status, job)

	return appJob{}
}

func TestJobQueueRetriesAndDeadLetters(t *testing.T) {
	var fail atomic.Bool

	fail.Store(true)

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			http.Error(w, "no", http.StatusServiceUnavailable)
			return
		}

		w.WriteHeader(http.StatusNoContent)
	}))

	defer target.Close()

	address, ok := target.Listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("listener address = %T, want *net.TCPAddr", target.Listener.Addr())
	}

	_, manager := jobTestSupervisor(t, address.Port)
	store := manager.store("demo")

	job, _, err := store.enqueue(jobEnqueueRequest{
		Path: "/work",
		MaxAttempts: 2,
	})
	if err != nil {
		t.Fatal(err)
	}

	if dead := waitJob(t, store, job.ID, jobStatusDead); dead.Attempts != 2 || dead.LastError == "" || dead.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("dead job = %+v", dead)
	}

	if _, err := store.retry(job.ID); err != nil {
		t.Fatal(err)
	}

	fail.Store(false)
	waitJob(t, store, job.ID, jobStatusSucceeded)
}

func TestJobQueueRunsAndPersists(t *testing.T) {
	received := make(chan string, 10)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, 64)
		count, _ := r.Body.Read(body)

		received <- r.Method + " " + r.Header.Get("X-Test") + " " + string(body[:count])

		w.WriteHeader(http.StatusNoContent)
	}))

	defer target.Close()

	address, ok := target.Listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("listener address = %T, want *net.TCPAddr", target.Listener.Addr())
	}

	s, manager := jobTestSupervisor(t, address.Port)
	store := manager.store("demo")
	job, created, err := store.enqueue(jobEnqueueRequest{
		Path: "/work",
		Body: `{"value":"one"}`,
		Headers: map[string]string{"X-Test": "yes"},
	})

	if err != nil || !created {
		t.Fatalf("enqueue = %+v, %v, %v", job, created, err)
	}

	duplicate, created, err := store.enqueue(jobEnqueueRequest{
		Path: "/work",
		IdempotencyKey: "",
	})
	if err != nil || !created || duplicate.ID == job.ID {
		t.Errorf("second enqueue = %+v, %v, %v", duplicate, created, err)
	}

	keyed, created, err := store.enqueue(jobEnqueueRequest{
		Path: "/other",
		IdempotencyKey: "same",
	})
	if err != nil || !created {
		t.Fatal(err)
	}

	same, created, err := store.enqueue(jobEnqueueRequest{
		Path: "/other",
		IdempotencyKey: "same",
	})
	if err != nil || created || same.ID != keyed.ID {
		t.Errorf("idempotent enqueue = %+v, %v, %v", same, created, err)
	}

	if done := waitJob(t, store, job.ID, jobStatusSucceeded); done.Attempts != 1 || done.StatusCode != http.StatusNoContent || done.FinishedAt.IsZero() {
		t.Errorf("succeeded job = %+v", done)
	}

	select {
	case got := <-received:
		if got != "POST yes {\"value\":\"one\"}" {
			t.Errorf("target got %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("target did not receive the job")
	}

	waitJob(t, store, duplicate.ID, jobStatusSucceeded)
	waitJob(t, store, keyed.ID, jobStatusSucceeded)

	data, err := os.ReadFile(filepath.Join(manager.dir, "demo.json"))
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(data), `"status":"running"`) {
		t.Errorf("persisted file still has a running job: %s", data)
	}

	info, err := os.Stat(filepath.Join(manager.dir, "demo.json"))
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode().Perm() != 0o600 {
		t.Errorf("jobs file mode = %o, want 600", info.Mode().Perm())
	}

	// A fresh manager reloads terminal jobs and pending work.
	manager.stop("demo")

	reloaded := newJobManager(manager.dir, s)
	s.jobs = reloaded

	t.Cleanup(reloaded.close)

	if err := reloaded.start("demo", 1); err != nil {
		t.Fatal(err)
	}

	waitJob(t, reloaded.store("demo"), keyed.ID, jobStatusSucceeded)
}
