// The app runner owns every wasmtime process.
// It is a separate process so a supervisor exec can replace the control plane without touching the apps.
// A liveness pipe from the supervisor keeps the current crash behaviour: if the supervisor disappears, the runner stops the apps and exits.

package main

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type (
	runnerProcess struct {
		mu sync.Mutex
		info runnerAppInfo
		cmd *exec.Cmd
		goWriter *os.File
		outputDone, setupDone chan struct{}
		scanner portScanner
		setupFailed bool
	}

	runnerServer struct {
		socket string
		listener net.Listener
		mu, writeMu sync.Mutex
		conn net.Conn
		apps map[string]*runnerProcess
		closing bool
	}
)

const (
	runnerArg = "--wt-runner"
	runnerLivenessEnv = "WT_RUNNER_LIVENESS_FD"
	runnerLivenessFD = 3
	runnerOutputBuffer = 1_024
	runnerRequestTimeout = 30 * time.Second
	runnerScanBytes = 8 << 20
	runnerSocketEnv = "WT_RUNNER_SOCKET"
)

func closeRunnerFiles(files ...*os.File) {
	for _, file := range files {
		if file != nil {
			_ = file.Close()
		}
	}
}

func closeRunnerCommandFiles(cmd *exec.Cmd) {
	closeRunnerFiles(cmd.ExtraFiles...)

	cmd.ExtraFiles = nil
}

func closeFailedRunnerStart(outputRead, outputWrite, goWriter, pidReader *os.File, cmd *exec.Cmd) {
	closeRunnerFiles(outputRead, outputWrite, goWriter, pidReader)
	closeRunnerCommandFiles(cmd)
}

// hostWorkPID maps a PID namespace child back to its host PID by matching the helper's parent pid and the NSpid field.
func hostWorkPID(parent, namespacePID int) int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}

	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}

		data, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "status"))
		if err != nil {
			continue
		}

		var (
			ppid int
			matched bool
		)

		for line := range strings.Lines(string(data)) {
			if value, ok := strings.CutPrefix(line, "PPid:"); ok {
				ppid, _ = strconv.Atoi(strings.TrimSpace(value))
				continue
			}

			if value, ok := strings.CutPrefix(line, "NSpid:"); ok {
				if fields := strings.Fields(value); len(fields) > 0 && fields[len(fields)-1] == strconv.Itoa(namespacePID) {
					matched = true
				}
			}
		}

		if ppid == parent && matched {
			return pid
		}
	}

	return 0
}

// newRunnerCommand builds the wasmtime or namespace-helper command and its pipes.
func newRunnerCommand(request runnerStartRequest, output *os.File) (*exec.Cmd, *os.File, *os.File, error) {
	if request.Namespaced {
		pidRead, pidWrite, err := os.Pipe()
		if err != nil {
			return nil, nil, nil, fmt.Errorf("pid pipe: %w", err)
		}

		goRead, goWrite, err := os.Pipe()
		if err != nil {
			closeRunnerFiles(pidRead, pidWrite)
			return nil, nil, nil, fmt.Errorf("start pipe: %w", err)
		}

		executable, err := os.Executable()
		if err != nil {
			closeRunnerFiles(pidRead, pidWrite, goRead, goWrite)
			return nil, nil, nil, fmt.Errorf("resolve supervisor executable: %w", err)
		}

		cmd := exec.CommandContext(context.Background(), executable, append([]string{nsInitArg}, request.Args...)...)
		cmd.Env = append(stripEnv(request.Env, nsPlanEnv), nsPlanEnv+"="+string(request.Plan))
		cmd.SysProcAttr = namespaceSysProcAttr(request.HostID, request.HostGID, request.AllowSetgroups)
		cmd.ExtraFiles = []*os.File{pidWrite, goRead}
		cmd.Stdout = output
		cmd.Stderr = output

		return cmd, goWrite, pidRead, nil
	}

	cmd := exec.CommandContext(context.Background(), request.Path, request.Args...)
	cmd.Dir = request.Dir
	cmd.Env = request.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Pdeathsig: syscall.SIGTERM,
	}
	cmd.Stdout = output
	cmd.Stderr = output

	return cmd, nil, nil, nil
}

// observePort scans a chunk for wasmtime's startup address and records the first port.
func (p *runnerProcess) observePort(data []byte) int {
	p.mu.Lock()

	defer p.mu.Unlock()

	if p.info.Port != 0 {
		return 0
	}

	p.info.Port = p.scanner.scan(data)

	if p.info.Port != 0 {
		p.scanner.pending = nil
	}

	return p.info.Port
}

// registerProcess records the started app before its output and exit watchers begin.
func (s *runnerServer) registerProcess(request runnerStartRequest, cmd *exec.Cmd, goWriter *os.File) *runnerProcess {
	app := &runnerProcess{
		info: runnerAppInfo{
			ID: request.ID,
			Name: request.Name,
			Dir: request.Dir,
			PID: cmd.Process.Pid,
			Started: time.Now().UTC(),
			UID: request.UID,
			StorageToken: request.StorageToken,
			Namespaced: request.Namespaced,
			Config: request.Config,
		},
		cmd: cmd,
		goWriter: goWriter,
		outputDone: make(chan struct{}),
		setupDone: make(chan struct{}),
	}

	if !request.Namespaced {
		app.info.WorkPID = cmd.Process.Pid
	}

	s.mu.Lock()

	s.apps[app.info.ID] = app

	s.mu.Unlock()

	return app
}

// release signals a namespaced start that setup succeeded, letting the helper exec the runtime.
func (s *runnerServer) release(id string) {
	s.mu.Lock()

	app := s.apps[id]

	s.mu.Unlock()

	if app == nil {
		return
	}

	app.mu.Lock()

	writer := app.goWriter
	app.goWriter = nil

	app.mu.Unlock()

	if writer != nil {
		_, _ = writer.Write([]byte{1})
		_ = writer.Close()
	}
}

// send writes one event to the current supervisor connection.
func (s *runnerServer) send(event runnerEvent) {
	s.mu.Lock()

	conn := s.conn

	s.mu.Unlock()

	if conn == nil {
		return
	}

	data, err := json.Marshal(event)
	if err != nil {
		log.Printf("runner: encode event: %v", err)
		return
	}

	data = append(data, '\n')

	s.writeMu.Lock()

	_, err = conn.Write(data)

	s.writeMu.Unlock()

	if err != nil {
		s.mu.Lock()
		if s.conn == conn {
			s.conn = nil
		}
		s.mu.Unlock()

		_ = conn.Close()
	}
}

// readOutput forwards process output and reports a detected serve port.
func (s *runnerServer) readOutput(app *runnerProcess, output *os.File) {
	defer output.Close()
	defer close(app.outputDone)

	buffer := make([]byte, 32<<10)

	for {
		n, err := output.Read(buffer)
		if n > 0 {
			data := append([]byte(nil), buffer[:n]...)

			s.send(runnerEvent{
				Op: runnerOpOutput,
				ID: app.info.ID,
				App: app.info.Name,
				Data: data,
			})

			if port := app.observePort(data); port != 0 {
				s.send(runnerEvent{
					Op: runnerOpPort,
					ID: app.info.ID,
					App: app.info.Name,
					Port: port,
				})
			}
		}

		if err != nil {
			return
		}
	}
}

// readWorkPID reads the namespace helper's work PID and announces it, or records that the helper failed before it ran the app.
func (s *runnerServer) readWorkPID(app *runnerProcess, reader *os.File) {
	defer close(app.setupDone)
	defer reader.Close()

	line, _ := bufio.NewReader(io.LimitReader(reader, 64)).ReadString('\n')
	if line == nsSetupFailed {
		app.mu.Lock()

		app.setupFailed = true

		app.mu.Unlock()

		return
	}

	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || pid <= 0 {
		return
	}

	if host := hostWorkPID(app.cmd.Process.Pid, pid); host > 0 {
		pid = host
	}

	app.mu.Lock()

	app.info.WorkPID = pid

	app.mu.Unlock()
	s.send(runnerEvent{
		Op: runnerOpWork,
		ID: app.info.ID,
		App: app.info.Name,
		WorkPID: pid,
	})
}

// shutdown stops every app and closes the runner listener.
func (s *runnerServer) shutdown() {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}

	s.closing = true
	apps := make([]*runnerProcess, 0, len(s.apps))

	for _, app := range s.apps {
		apps = append(apps, app)
	}
	s.mu.Unlock()

	if s.listener != nil {
		_ = s.listener.Close()
	}

	for _, app := range apps {
		app.mu.Lock()

		pid := app.info.PID

		app.mu.Unlock()

		_ = syscall.Kill(pid, syscall.SIGTERM)
	}

	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		s.mu.Lock()

		count := len(s.apps)

		s.mu.Unlock()

		if count == 0 {
			break
		}

		time.Sleep(100 * time.Millisecond)
	}

	for _, app := range apps {
		app.mu.Lock()

		pid := app.info.PID

		app.mu.Unlock()

		_ = syscall.Kill(pid, syscall.SIGKILL)
	}

	_ = os.Remove(s.socket)
}

// snapshotApps returns a name-sorted copy of every app the runner owns.
func (s *runnerServer) snapshotApps() []runnerAppInfo {
	s.mu.Lock()

	apps := make([]*runnerProcess, 0, len(s.apps))

	for _, app := range s.apps {
		apps = append(apps, app)
	}
	s.mu.Unlock()

	out := make([]runnerAppInfo, 0, len(apps))

	for _, app := range apps {
		app.mu.Lock()

		out = append(out, app.info)

		app.mu.Unlock()
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})

	return out
}

// stop asks one app to exit.
func (s *runnerServer) stop(id string) {
	s.mu.Lock()

	app := s.apps[id]

	s.mu.Unlock()

	if app == nil {
		return
	}

	app.mu.Lock()

	pid := app.info.PID

	app.mu.Unlock()

	_ = syscall.Kill(pid, syscall.SIGTERM)
}

// waitApp reaps one app process, closes its pipes and announces the exit.
func (s *runnerServer) waitApp(app *runnerProcess) {
	err := app.cmd.Wait()
	<-app.outputDone
	<-app.setupDone

	var (
		code int
		message string
	)

	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				code = 128 + int(status.Signal())
			} else {
				code = exitErr.ExitCode()
			}
		}

		message = err.Error()
	}

	app.mu.Lock()

	goWriter := app.goWriter
	id := app.info.ID
	name := app.info.Name
	app.goWriter = nil
	setupFailed := app.setupFailed

	app.mu.Unlock()

	if goWriter != nil {
		_ = goWriter.Close()
	}

	s.mu.Lock()
	delete(s.apps, id)
	s.mu.Unlock()
	s.send(runnerEvent{
		Op: runnerOpExited,
		ID: id,
		App: name,
		Code: code,
		Error: message,
		SetupFailed: setupFailed,
	})
}

// start launches one app process and begins streaming its output and exit.
func (s *runnerServer) start(request runnerStartRequest) {
	id := request.ID
	sendError := func(message string) {
		s.send(runnerEvent{
			Op: runnerOpError,
			ID: id,
			App: request.Name,
			Error: message,
		})
	}

	if request.Name == "" || request.Path == "" {
		sendError("name and path are required")
		return
	}

	outputRead, outputWrite, err := os.Pipe()
	if err != nil {
		sendError("output pipe: " + err.Error())
		return
	}

	cmd, goWriter, pidReader, err := newRunnerCommand(request, outputWrite)
	if err != nil {
		_ = outputRead.Close()
		_ = outputWrite.Close()

		sendError(err.Error())

		return
	}

	if err := cmd.Start(); err != nil {
		closeFailedRunnerStart(outputRead, outputWrite, goWriter, pidReader, cmd)
		sendError("start app: " + err.Error())

		return
	}

	closeRunnerFiles(outputWrite)
	closeRunnerCommandFiles(cmd)

	app := s.registerProcess(request, cmd, goWriter)

	s.send(runnerEvent{
		Op: runnerOpStarted,
		ID: app.info.ID,
		App: request.Name,
		PID: cmd.Process.Pid,
		WorkPID: app.info.WorkPID,
	})

	go s.readOutput(app, outputRead)
	go s.waitApp(app)

	if pidReader == nil {
		close(app.setupDone)
		return
	}

	go s.readWorkPID(app, pidReader)
}

// handleRequest dispatches one runner protocol request.
func (s *runnerServer) handleRequest(request runnerRequest) {
	id := request.ID

	switch request.Op {
	case runnerOpGo:
		s.release(id)
	case runnerOpShutdown:
		s.shutdown()
		os.Exit(0)
	case runnerOpSnapshot:
		s.send(runnerEvent{
			Op: runnerOpSnapshot,
			Snapshot: s.snapshotApps(),
			RunnerPID: os.Getpid(),
		})
	case runnerOpStart:
		if request.Start == nil {
			s.send(runnerEvent{
				Op: runnerOpError,
				ID: id,
				App: request.App,
				Error: "missing start request",
			})

			return
		}

		s.start(*request.Start)
	case runnerOpStop:
		s.stop(id)
	default:
		s.send(runnerEvent{
			Op: runnerOpError,
			ID: id,
			App: request.App,
			Error: "unknown request " + request.Op,
		})
	}
}

// handleConnection installs the newest supervisor connection, sends a snapshot and reads requests until it closes.
func (s *runnerServer) handleConnection(conn net.Conn) {
	s.mu.Lock()

	old := s.conn
	s.conn = conn

	s.mu.Unlock()

	if old != nil {
		_ = old.Close()
	}

	s.send(runnerEvent{
		Op: runnerOpSnapshot,
		Snapshot: s.snapshotApps(),
		RunnerPID: os.Getpid(),
	})

	scanner := bufio.NewScanner(conn)

	scanner.Buffer(make([]byte, 64<<10), runnerScanBytes)

	for scanner.Scan() {
		var request runnerRequest

		if err := json.Unmarshal(scanner.Bytes(), &request); err != nil {
			s.send(runnerEvent{
				Op: runnerOpError,
				Error: "invalid request: " + err.Error(),
			})

			continue
		}

		s.handleRequest(request)
	}

	if err := scanner.Err(); err != nil {
		log.Printf("runner: read request: %v", err)
	}

	s.mu.Lock()
	if s.conn == conn {
		s.conn = nil
	}
	s.mu.Unlock()

	_ = conn.Close()
}

// acceptLoop accepts supervisor connections until the listener closes.
func (s *runnerServer) acceptLoop() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}

		go s.handleConnection(conn)
	}
}

// watchLiveness shuts the runner down when the supervisor's liveness pipe closes.
func (s *runnerServer) watchLiveness(liveness *os.File) {
	var b [1]byte

	for {
		if _, err := liveness.Read(b[:]); err != nil {
			s.shutdown()
			os.Exit(0)
		}
	}
}

// runnerMain is the entry point for the --wt-runner process.
func runnerMain() {
	socket := os.Getenv(runnerSocketEnv)
	if socket == "" {
		fmt.Fprintln(os.Stderr, "wt runner: "+runnerSocketEnv+" is not set")
		os.Exit(2)
	}

	liveness := os.NewFile(runnerLivenessFD, "runner-liveness")
	if liveness == nil {
		fmt.Fprintln(os.Stderr, "wt runner: liveness pipe is missing")
		os.Exit(2)
	}

	syscall.CloseOnExec(runnerLivenessFD)

	_ = os.Remove(socket)

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(context.Background(), "unix", socket)
	if err != nil {
		fmt.Fprintf(os.Stderr, "wt runner: listen %s: %v\n", socket, err)
		os.Exit(1)
	}

	if err := os.Chmod(socket, 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "wt runner: chmod %s: %v\n", socket, err)
		os.Exit(1)
	}

	r := &runnerServer{
		socket: socket,
		listener: listener,
		apps: map[string]*runnerProcess{},
	}

	go r.watchLiveness(liveness)

	r.acceptLoop()
}

// runnerSocketPath is where the supervisor connects to the runner.
func runnerSocketPath(stateDir string) string {
	return filepath.Join(stateDir, ".runner.sock")
}
