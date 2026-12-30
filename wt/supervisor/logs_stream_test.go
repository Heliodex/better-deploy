package main

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestLogStampsSortAsText(t *testing.T) {
	t.Parallel()

	logs, err := newAppLog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	defer logs.close()

	for n := range 2_000 {
		if _, err := logs.Write([]byte(strconv.Itoa(n) + "\n")); err != nil {
			t.Fatal(err)
		}
	}

	entries, err := logs.tail(maxLogTail)
	if err != nil {
		t.Fatal(err)
	}

	for n, entry := range entries {
		if entry.Message != strconv.Itoa(n) || len(entry.Time) != len(entries[0].Time) {
			t.Fatalf("entry %d is %q stamped %s", n, entry.Message, entry.Time)
		}
	}
}

// streamBoundary opens a log stream and returns the numbers of the last backlog line and the first live line.
func streamBoundary(t *testing.T, target string) (backlog, live int) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())

	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	defer resp.Body.Close()

	scanner := bufio.NewScanner(resp.Body)

	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data: ")
		if !ok {
			continue
		}

		var message logStreamMessage

		if err := json.Unmarshal([]byte(data), &message); err != nil {
			t.Fatal(err)
		}

		if message.Type == "backlog" {
			backlog, _ = strconv.Atoi(message.Logs[len(message.Logs)-1].Message)
			continue
		}

		live, _ = strconv.Atoi(message.Log.Message)

		return backlog, live
	}

	t.Fatalf("stream ended: %v", scanner.Err())

	return 0, 0
}

// TestLogStreamHasNoHoleAfterBacklog streams a busy log and checks that live lines continue from the backlog.
func TestLogStreamHasNoHoleAfterBacklog(t *testing.T) {
	t.Parallel()

	logs, err := newAppLog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	defer logs.close()

	write := func(n int) {
		if _, err := logs.Write([]byte(strconv.Itoa(n) + "\n")); err != nil {
			t.Error(err)
		}
	}

	write(1)

	a := &app{
		name: "demo",
		logs: logs,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		(&supervisor{}).handleLogStream(w, r, a)
	}))

	defer server.Close()

	done := make(chan struct{})
	stop := make(chan struct{})

	go func() {
		defer close(done)

		for n := 2; ; n++ {
			select {
			case <-stop:
				return
			default:
				write(n)
			}
		}
	}()

	defer func() {
		close(stop)
		<-done
	}()

	for range 50 {
		if backlog, live := streamBoundary(t, server.URL); live != backlog+1 {
			t.Fatalf("line %d followed line %d", live, backlog)
		}
	}
}
