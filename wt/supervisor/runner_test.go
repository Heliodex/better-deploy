package main

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
)

// stopRecorder is a runner connection that only records which processes were stopped.
type stopRecorder struct {
	runnerConn

	stopped []string
}

func TestAdoptIsolationRestoresEgress(t *testing.T) {
	s := testSupervisor()
	s.cfg.appsDir = t.TempDir()
	s.cfg.tenantMode = tenantUntrusted
	s.egress = newEgressManager("iptables", "ip6tables", "127.0.0.1", 9_999, (&fakeRunner{}).run)
	dir := filepath.Join(s.cfg.appsDir, "demo")

	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "app.json"), []byte(`{"name":"demo","egress":[{"cidr":"203.0.113.0/24","port":443}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	broken := runnerAppInfo{
		ID: "gone-1",
		Name: "gone",
		Port: 8_082,
		UID: 20_002,
	}
	info := runnerAppInfo{
		ID: "demo-1",
		Name: "demo",
		Dir: dir,
		Port: 8_081,
		UID: 20_001,
	}
	s.runnerSnapshot = []runnerAppInfo{info, broken}

	if err := s.adoptIsolation(map[string]runnerAppInfo{"demo": info, "gone": broken}); err != nil {
		t.Fatal(err)
	}

	if rules := s.egress.rules["demo"]; rules == nil || !rules.v4.reject || len(rules.v4.accepts) != 3 {
		t.Errorf("demo rules = %+v", rules)
	}

	if rules := s.egress.rules["gone"]; rules == nil || !rules.v4.reject || len(rules.v4.accepts) != 0 {
		t.Errorf("an app without a config is not fully rejected: %+v", rules)
	}
}

// TestAdoptIsolationUsesTheLaunchConfig covers an app.json change that is waiting for a restart: the running process still has the network it was launched with.
func TestAdoptIsolationUsesTheLaunchConfig(t *testing.T) {
	s := testSupervisor()
	s.cfg.appsDir = t.TempDir()
	s.cfg.tenantMode = tenantUntrusted
	dir := filepath.Join(s.cfg.appsDir, "demo")

	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "app.json"), []byte(`{"name":"demo","network":"none"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	for config, accepts := range map[string]int{`{"name":`: 0, `{"name":"demo","host":"demo.localhost","network":"storage"}`: 2} {
		info := runnerAppInfo{
			ID: "demo-1",
			Name: "demo",
			Dir: dir,
			Port: 8_081,
			UID: 20_001,
			Config: []byte(config),
		}
		s.egress = newEgressManager("iptables", "ip6tables", "127.0.0.1", 9_999, (&fakeRunner{}).run)
		s.runnerSnapshot = []runnerAppInfo{info}

		if err := s.adoptIsolation(map[string]runnerAppInfo{"demo": info}); err != nil {
			t.Fatal(err)
		}

		if rules := s.egress.rules["demo"]; rules == nil || !rules.v4.reject || len(rules.v4.accepts) != accepts {
			t.Errorf("config %s: rules = %+v, want %d accepts and a reject", config, rules, accepts)
		}
	}
}

func TestAdoptableProcessesPicksTheInstalledVersion(t *testing.T) {
	s := testSupervisor()
	s.cfg.appsDir = t.TempDir()
	recorder := &stopRecorder{}
	s.runner = recorder
	staged := filepath.Join(s.cfg.appsDir, ".mid.upload-1")

	if err := os.Mkdir(staged, 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	s.runnerSnapshot = []runnerAppInfo{
		// The upload directory of an installed version has been renamed away.
		{
			ID: "demo-new",
			Name: "demo",
			Dir: filepath.Join(s.cfg.appsDir, ".demo.upload-1"),
			Port: 2,
			Started: now,
		},
		{
			ID: "demo-old",
			Name: "demo",
			Dir: filepath.Join(s.cfg.appsDir, "demo"),
			Port: 1,
			Started: now.Add(-time.Hour),
		},
		{
			ID: "mid-old",
			Name: "mid",
			Dir: filepath.Join(s.cfg.appsDir, "mid"),
			Port: 3,
			Started: now.Add(-time.Hour),
		},
		{
			ID: "mid-new",
			Name: "mid",
			Dir: staged,
			Port: 4,
			Started: now,
		},
		{
			ID: "slow-1",
			Name: "slow",
			Dir: filepath.Join(s.cfg.appsDir, "slow"),
			Started: now,
		},
	}

	if live := s.adoptableProcesses(); len(live) != 2 || live["demo"].ID != "demo-new" || live["mid"].ID != "mid-old" {
		t.Errorf("live = %+v", live)
	}

	if want := []string{"demo-old", "mid-new", "slow-1"}; !slices.Equal(recorder.stopped, want) {
		t.Errorf("stopped = %v, want %v", recorder.stopped, want)
	}
}

func TestCloseFailedRunnerStart(t *testing.T) {
	outputRead, outputWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	goRead, goWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	pidReader, pidWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	cmd := &exec.Cmd{
		ExtraFiles: []*os.File{goRead, pidWrite},
	}
	files := []*os.File{outputRead, outputWrite, goRead, goWriter, pidReader, pidWrite}

	closeFailedRunnerStart(outputRead, outputWrite, goWriter, pidReader, cmd)

	if cmd.ExtraFiles != nil {
		t.Errorf("ExtraFiles = %v, want nil after closing", cmd.ExtraFiles)
	}

	for _, file := range files {
		if _, err := file.Stat(); err == nil {
			t.Errorf("file %q is still open", file.Name())
		}
	}
}

func TestInheritedListenerKeepsAddress(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	defer listener.Close()

	file, err := listenerFile(listener)
	if err != nil {
		t.Fatal(err)
	}

	defer file.Close()

	fd, err := inheritFD(file)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv(storageFDEnv, strconv.Itoa(fd))

	inherited, ok, err := inheritedListener(storageFDEnv)
	if err != nil || !ok {
		t.Fatalf("inherited listener = %v, %t, %v", inherited, ok, err)
	}

	defer inherited.Close()

	if inherited.Addr().String() != listener.Addr().String() {
		t.Errorf("address = %s, want %s", inherited.Addr(), listener.Addr())
	}
}

func TestRunnerExitSurvivesFullBuffer(t *testing.T) {
	client := &runnerClient{
		streams: map[string]*runnerStream{},
	}
	stream := client.startStream("demo")

	for range runnerOutputBuffer + 1 {
		client.dispatch(runnerEvent{
			Op: runnerOpOutput,
			ID: "demo",
			Data: []byte("x"),
		})
	}

	client.dispatch(runnerEvent{
		Op: runnerOpExited,
		ID: "demo",
	})

	if len(stream.exited) != 1 {
		t.Error("the exit event was dropped")
	}

	if client.stream("demo") != nil {
		t.Error("the stream of an exited app is still held")
	}
}

func TestRunnerStreamReportsAnExitBeforeAdoption(t *testing.T) {
	client := &runnerClient{
		streams: map[string]*runnerStream{},
		snapshotCh: make(chan struct{}),
	}

	client.dispatch(runnerEvent{
		Op: runnerOpSnapshot,
		Snapshot: []runnerAppInfo{
			{
				ID: "demo-1",
				Name: "demo",
			},
		},
	})
	client.dispatch(runnerEvent{
		Op: runnerOpExited,
		ID: "demo-1",
	})

	if stream := client.Stream("demo-1"); len(stream.exited) != 1 {
		t.Error("an exit between the snapshot and adoption was lost")
	}

	if client.stream("demo-1") != nil {
		t.Error("the stream of an exited app is still held")
	}
}

// deployDemo installs one bundle and returns the mode it was installed in.
func deployDemo(t *testing.T, s *supervisor, config string) string {
	t.Helper()

	archive := writeTarGz(t, map[string]string{"app.json": config, "main.wasm": "wasm"})
	info := waitDeployment(t, s, "demo", deploymentID(t, postDeployment(t, s, "demo", archive)))

	if info.Status != deploymentStatusOK {
		t.Fatalf("deployment = %q: %s", info.Status, info.Error)
	}

	return info.Mode
}

// handOver adopts the runner's apps into a new supervisor, as an exec after SIGHUP does.
func handOver(t *testing.T, s *supervisor, socket string) *app {
	t.Helper()
	s.stopping.Store(true)

	client, snapshot, _, err := dialRunner(socket, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	next := testSupervisor()
	next.cfg = s.cfg
	next.runner = client
	next.runnerSnapshot = snapshot

	if err := next.loadApps(); err != nil {
		t.Fatal(err)
	}

	a := next.lookup("demo")
	if a == nil {
		t.Fatal("the app was not adopted")
	}

	t.Cleanup(func() {
		next.stopping.Store(true)
		next.stop(a)
		client.Close()
	})

	return a
}

func startTestRunner(t *testing.T) (*runnerClient, *os.File, string) {
	t.Helper()

	dir := t.TempDir()
	socket := filepath.Join(dir, "runner.sock")

	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], runnerArg)

	cmd.Env = append(minimalEnv(), runnerSocketEnv+"="+socket, runnerLivenessEnv+"=3")
	cmd.ExtraFiles = []*os.File{read}
	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	_ = read.Close()

	client, _, _, err := dialRunner(socket, 5*time.Second)
	if err != nil {
		_ = write.Close()
		_ = cmd.Process.Kill()

		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = write.Close()

		client.Close()

		_ = cmd.Wait()
	})

	return client, write, socket
}

func TestRunnerLaunchServes(t *testing.T) {
	s := newLifecycleSupervisor(t)
	client, _, _ := startTestRunner(t)
	s.runner = client
	a := spawnTestApp(t, s, "demo")

	if a.port == 0 || !a.ready {
		t.Fatalf("port = %d, ready = %t", a.port, a.ready)
	}

	if a.cmd == nil || a.cmd.Process == nil || a.cmd.Process.Pid == 0 {
		t.Fatal("runner launch has no child pid")
	}

	if a.workPID != a.cmd.Process.Pid {
		t.Errorf("workPID = %d, want %d for a trusted app", a.workPID, a.cmd.Process.Pid)
	}
}

func TestRunnerLivenessStopsApps(t *testing.T) {
	client, write, socket := startTestRunner(t)

	_, _, err := client.Start(runnerStartRequest{
		ID: "demo",
		Name: "demo",
		Dir: t.TempDir(),
		Path: os.Args[0],
		Args: []string{"--addr", "127.0.0.1:0"},
		Env: minimalEnv(),
	})
	if err != nil {
		t.Fatal(err)
	}

	_ = write.Close()
	deadline := time.Now().Add(5 * time.Second)

	for time.Now().Before(deadline) {
		if _, err := os.Stat(socket); os.IsNotExist(err) {
			return
		}

		time.Sleep(50 * time.Millisecond)
	}

	t.Fatal("runner did not stop after its liveness pipe closed")
}

// newRunnerDeploySupervisor returns a supervisor that compiles with a stub and launches apps through a test runner.
func newRunnerDeploySupervisor(t *testing.T) (s *supervisor, socket string) {
	t.Helper()

	s = newLifecycleSupervisor(t)
	s.cfg.domain = "localhost"
	s.cfg.wasmtimeTarget = "x86_64-test"
	s.cfg.cacheDir = t.TempDir()
	s.cfg.cacheMaxBytes = defaultCacheMaxBytes
	s.cfg.wasmtimeCompiler = writeCompiler(t, "wasmtime-cli 51.0.0", "cwasm", false)
	s.deployments = newDeploymentManager(filepath.Join(s.cfg.stateDir, ".deployments"))
	client, _, socket := startTestRunner(t)
	s.runner = client

	return s, socket
}

// TestHandoverAfterDeployUsesInstalledDir covers a process started from the upload directory, which the install then renames.
func TestHandoverAfterDeployUsesInstalledDir(t *testing.T) {
	s, socket := newRunnerDeploySupervisor(t)

	deployDemo(t, s, `{"name":"demo","host":"demo.localhost","health":"/"}`)

	a := handOver(t, s, socket)
	if want := filepath.Join(s.cfg.appsDir, "demo"); a.dir != want {
		t.Errorf("adopted dir = %s, want %s", a.dir, want)
	}

	if a.digest == "" {
		t.Error("the adopted app has no digest")
	}
}

// TestHandoverKeepsLiveConfig covers a static-only deploy, which changes the config without starting a new process.
func TestHandoverKeepsLiveConfig(t *testing.T) {
	s, socket := newRunnerDeploySupervisor(t)

	deployDemo(t, s, `{"name":"demo","host":"demo.localhost","health":"/"}`)

	if mode := deployDemo(t, s, `{"name":"demo","host":"demo.localhost","hosts":["alias.localhost"],"health":"/"}`); mode != "static" {
		t.Fatalf("second deploy mode = %q, want static", mode)
	}

	if a := handOver(t, s, socket); len(a.cfg.Hosts) != 1 {
		t.Errorf("hosts after handover = %v, want the alias", a.cfg.Hosts)
	}
}

func (r *stopRecorder) Stop(id string) error {
	r.stopped = append(r.stopped, id)

	return nil
}

func waitRunnerEvent(t *testing.T, stream *runnerStream, op string) runnerEvent {
	t.Helper()

	for deadline := time.After(5 * time.Second); ; {
		select {
		case event := <-stream.events:
			if event.Op == op {
				return event
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s", op)
		}
	}
}

func TestAdoptAppFromRunner(t *testing.T) {
	const config string = `{"name":"demo","host":"demo.localhost","health":"/"}`

	client, _, socket := startTestRunner(t)
	appsDir := t.TempDir()
	upload := filepath.Join(appsDir, ".demo.upload-1")

	if err := os.MkdirAll(upload, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(upload, "app.json"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(upload, "main.cwasm"), []byte("cwasm"), 0o644); err != nil {
		t.Fatal(err)
	}

	stream, started, err := client.Start(runnerStartRequest{
		ID: "demo",
		Name: "demo",
		Dir: upload,
		Path: os.Args[0],
		Args: []string{"--addr", "127.0.0.1:0"},
		Env: minimalEnv(),
		Config: []byte(config),
	})
	if err != nil {
		t.Fatal(err)
	}

	port := waitRunnerEvent(t, stream, "port").Port

	// A deploy launches from its upload directory and renames it once the new version is ready.
	if err := os.Rename(upload, filepath.Join(appsDir, "demo")); err != nil {
		t.Fatal(err)
	}

	adopted, snapshot, _, err := dialRunner(socket, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	defer adopted.Close()

	if len(snapshot) != 1 || snapshot[0].PID != started.PID || snapshot[0].Port != port {
		t.Fatalf("snapshot = %+v", snapshot)
	}

	s := testSupervisor()
	s.cfg.appsDir = appsDir
	s.cfg.stateDir = t.TempDir()
	s.cfg.domain = "localhost"
	s.cfg.wasmtime = os.Args[0]
	s.cfg.wasmtimeTarget = "x86_64-test"
	s.runner = adopted
	s.runnerSnapshot = snapshot

	if err := s.loadApps(); err != nil {
		t.Fatal(err)
	}

	a := s.lookup("demo")
	if a == nil {
		t.Fatal("adopted app is not registered")
	}

	if a.port != port || !a.ready {
		t.Errorf("adopted port = %d, ready = %t", a.port, a.ready)
	}

	if a.cmd == nil || a.cmd.Process == nil || a.cmd.Process.Pid != started.PID {
		t.Errorf("adopted cmd = %+v", a.cmd)
	}

	if want := filepath.Join(appsDir, "demo"); a.dir != want {
		t.Errorf("adopted dir = %q, want the live directory %q", a.dir, want)
	}

	if a.proxy == nil {
		t.Error("adopted app has no proxy")
	}

	s.stopping.Store(true)
	s.drainAndStop(a, "test")

	select {
	case <-a.done:
	case <-time.After(5 * time.Second):
		t.Fatal("adopted app did not stop")
	}
}

func TestRunnerSnapshotSurvivesAReconnect(t *testing.T) {
	client, _, socket := startTestRunner(t)

	stream, _, err := client.Start(runnerStartRequest{
		ID: "demo",
		Name: "demo",
		Dir: t.TempDir(),
		Path: os.Args[0],
		Args: []string{"--addr", "127.0.0.1:0"},
		Env: minimalEnv(),
	})
	if err != nil {
		t.Fatal(err)
	}

	port := waitRunnerEvent(t, stream, "port").Port

	client.Close()

	restarted, snapshot, _, err := dialRunner(socket, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	defer restarted.Close()

	if len(snapshot) != 1 || snapshot[0].Name != "demo" || snapshot[0].Port != port {
		t.Fatalf("snapshot after reconnect = %+v", snapshot)
	}

	if err := restarted.Stop("demo"); err != nil {
		t.Fatal(err)
	}
}

func TestRunnerStartsStreamsAndStopsAnApp(t *testing.T) {
	client, _, _ := startTestRunner(t)

	stream, started, err := client.Start(runnerStartRequest{
		ID: "demo",
		Name: "demo",
		Dir: t.TempDir(),
		Path: os.Args[0],
		Args: []string{"--addr", "127.0.0.1:0"},
		Env: minimalEnv(),
	})
	if err != nil {
		t.Fatal(err)
	}

	if started.PID <= 0 {
		t.Fatalf("started pid = %d", started.PID)
	}

	if port := waitRunnerEvent(t, stream, "port").Port; port <= 0 {
		t.Fatalf("port = %d", port)
	}

	if err := client.Stop("demo"); err != nil {
		t.Fatal(err)
	}

	select {
	case <-stream.exited:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the exit")
	}

	if client.stream("demo") != nil {
		t.Error("the stream of an exited app is still held")
	}

	if len(client.Snapshot()) != 0 {
		t.Error("stopped app is still in the initial runner snapshot")
	}
}
