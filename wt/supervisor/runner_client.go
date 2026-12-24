package main

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

type (
	// runnerStream carries one process's events. The exit has its own channel, so a full output buffer cannot drop it.
	runnerStream struct {
		name string
		events, started, exited chan runnerEvent
		claimed bool
		setupFailed atomic.Bool
	}

	runnerClient struct {
		conn net.Conn
		writeMu, mu sync.Mutex
		streams map[string]*runnerStream
		snapshot []runnerAppInfo
		runnerPID int
		snapshotOnce sync.Once
		snapshotCh, done chan struct{}
		closeOnce sync.Once
		closeErr error
	}
)

func newRunnerStream(id string) *runnerStream {
	return &runnerStream{
		name: id,
		events: make(chan runnerEvent, runnerOutputBuffer),
		started: make(chan runnerEvent, 1),
		exited: make(chan runnerEvent, 1),
	}
}

// exit records the process's only exit event.
func (s *runnerStream) exit(event runnerEvent) {
	s.setupFailed.Store(event.SetupFailed)

	select {
	case s.exited <- event:
	default:
	}
}

// fail closes the client once and turns every open stream into an exit event.
func (c *runnerClient) fail(err error) {
	c.closeOnce.Do(func() {
		c.mu.Lock()

		c.closeErr = err

		c.mu.Unlock()
		close(c.done)

		_ = c.conn.Close()

		c.mu.Lock()

		streams := make([]*runnerStream, 0, len(c.streams))

		for _, stream := range c.streams {
			streams = append(streams, stream)
		}

		c.streams = map[string]*runnerStream{}

		c.mu.Unlock()

		for _, stream := range streams {
			stream.exit(runnerEvent{
				Op: runnerOpExited,
				App: stream.name,
				Error: err.Error(),
			})
		}
	})
}

func (c *runnerClient) Close() {
	c.fail(errors.New("runner client closed"))
}

func (c *runnerClient) Err() error {
	c.mu.Lock()

	defer c.mu.Unlock()

	return c.closeErr
}

func (c *runnerClient) RunnerPID() int {
	c.mu.Lock()

	defer c.mu.Unlock()

	return c.runnerPID
}

func (c *runnerClient) Snapshot() []runnerAppInfo {
	c.mu.Lock()

	defer c.mu.Unlock()

	return append([]runnerAppInfo(nil), c.snapshot...)
}

// stream returns the open stream for one launch, or nil.
func (c *runnerClient) stream(id string) *runnerStream {
	c.mu.Lock()

	defer c.mu.Unlock()

	return c.streams[id]
}

// finish delivers a process's exit. The stream is forgotten once a consumer holds it; an unclaimed one waits for its app to be adopted.
func (c *runnerClient) finish(event runnerEvent) {
	c.mu.Lock()

	defer c.mu.Unlock()

	stream := c.streams[event.ID]
	if stream == nil {
		return
	}

	stream.exit(event)

	if stream.claimed {
		delete(c.streams, event.ID)
	}
}

// dispatch routes events to the matching app stream and records the initial snapshot.
func (c *runnerClient) dispatch(event runnerEvent) {
	switch event.Op {
	case runnerOpError, runnerOpStarted:
		stream := c.stream(event.ID)
		if stream == nil {
			return
		}

		select {
		case stream.started <- event:
		default:
		}
	case runnerOpExited:
		c.finish(event)
	case runnerOpSnapshot:
		c.mu.Lock()

		c.snapshot = append([]runnerAppInfo(nil), event.Snapshot...)
		c.runnerPID = event.RunnerPID

		for _, info := range event.Snapshot {
			if c.streams[info.ID] == nil {
				c.streams[info.ID] = newRunnerStream(info.ID)
			}
		}
		c.mu.Unlock()
		c.snapshotOnce.Do(func() {
			close(c.snapshotCh)
		})
	default:
		stream := c.stream(event.ID)
		if stream == nil {
			return
		}

		select {
		case stream.events <- event:
		default:
			// A slow supervisor loses log lines rather than blocking every app's output.
		}
	}
}

// Stream claims the events of a process from the runner snapshot. A process that is no longer known has already exited.
func (c *runnerClient) Stream(id string) *runnerStream {
	c.mu.Lock()

	defer c.mu.Unlock()

	stream := c.streams[id]
	if stream == nil {
		stream = newRunnerStream(id)

		stream.exit(runnerEvent{
			Op: runnerOpExited,
			ID: id,
			Error: "app is not running",
		})

		return stream
	}

	stream.claimed = true

	if len(stream.exited) > 0 {
		delete(c.streams, id)
	}

	return stream
}

// readLoop decodes events until the connection fails.
func (c *runnerClient) readLoop() {
	scanner := bufio.NewScanner(c.conn)

	scanner.Buffer(make([]byte, 64<<10), runnerScanBytes)

	for scanner.Scan() {
		var event runnerEvent

		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			c.fail(fmt.Errorf("runner event: %w", err))
			return
		}

		c.dispatch(event)
	}

	err := scanner.Err()
	if err == nil {
		err = errors.New("runner connection closed")
	}

	c.fail(err)
}

func newRunnerClient(conn net.Conn) *runnerClient {
	c := &runnerClient{
		conn: conn,
		streams: map[string]*runnerStream{},
		snapshotCh: make(chan struct{}),
		done: make(chan struct{}),
	}

	go c.readLoop()

	return c
}

// dialRunner retries the runner socket until it accepts and sends its snapshot.
func dialRunner(path string, timeout time.Duration) (*runnerClient, []runnerAppInfo, int, error) {
	deadline := time.Now().Add(timeout)

	var lastErr error

	for {
		dialer := net.Dialer{
			Timeout: 200 * time.Millisecond,
		}

		if conn, err := dialer.DialContext(context.Background(), "unix", path); err == nil {
			client := newRunnerClient(conn)

			select {
			case <-client.snapshotCh:
				return client, client.Snapshot(), client.RunnerPID(), nil
			case <-client.done:
				lastErr = client.Err()

				client.Close()
			case <-time.After(2 * time.Second):
				lastErr = errors.New("timed out waiting for the runner snapshot")

				client.Close()
			}
		} else {
			lastErr = err
		}

		if time.Now().After(deadline) {
			if lastErr == nil {
				lastErr = errors.New("runner did not accept a connection")
			}

			return nil, nil, 0, lastErr
		}

		time.Sleep(50 * time.Millisecond)
	}
}

// send writes one request to the runner connection.
func (c *runnerClient) send(request runnerRequest) error {
	data, err := json.Marshal(request)
	if err != nil {
		return err
	}

	data = append(data, '\n')

	c.writeMu.Lock()

	defer c.writeMu.Unlock()

	select {
	case <-c.done:
		return errors.New("runner connection closed")
	default:
	}

	_, err = c.conn.Write(data)

	return err
}

// Go releases a started app past its setup handshake.
func (c *runnerClient) Go(id string) error {
	return c.send(runnerRequest{
		Op: runnerOpGo,
		ID: id,
	})
}

// Shutdown asks the runner to exit and closes the client.
func (c *runnerClient) Shutdown() error {
	err := c.send(runnerRequest{
		Op: runnerOpShutdown,
	})

	c.Close()

	return err
}

// Stop asks the runner to terminate one app.
func (c *runnerClient) Stop(id string) error {
	return c.send(runnerRequest{
		Op: runnerOpStop,
		ID: id,
	})
}

// startStream registers the stream for a new launch before its start request is sent.
func (c *runnerClient) startStream(id string) *runnerStream {
	c.mu.Lock()

	defer c.mu.Unlock()

	stream := newRunnerStream(id)
	stream.claimed = true
	c.streams[id] = stream

	return stream
}

// dropStream forgets a launch that never started.
func (c *runnerClient) dropStream(id string) {
	c.mu.Lock()

	defer c.mu.Unlock()

	delete(c.streams, id)
}

// Start sends a start request and waits for the runner's started event.
func (c *runnerClient) Start(request runnerStartRequest) (_ *runnerStream, _ runnerEvent, err error) {
	stream := c.startStream(request.ID)

	defer func() {
		if err != nil {
			c.dropStream(request.ID)
		}
	}()

	if err := c.send(runnerRequest{
		Op: runnerOpStart,
		Start: &request,
	}); err != nil {
		return nil, runnerEvent{}, err
	}

	select {
	case event := <-stream.started:
		if event.Op == "error" || event.Error != "" {
			return nil, event, fmt.Errorf("%w: %s", errAppStart, event.Error)
		}

		return stream, event, nil
	case <-time.After(runnerRequestTimeout):
		_ = c.send(runnerRequest{
			Op: runnerOpStop,
			ID: stream.name,
		})

		return nil, runnerEvent{}, errors.New("timed out waiting for the runner to start the app")
	case <-c.done:
		return nil, runnerEvent{}, c.Err()
	}
}
