package main

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestLogPathEscapesFilters(t *testing.T) {
	const want string = "/apps/demo/logs?q=a+b%26c%3D100%25&tail=40"

	if path := logPath("demo", logOptions{
		query: "a b&c=100%",
		tail: 40,
	}); path != want {
		t.Errorf("logPath() = %q, want %q", path, want)
	}
}

// captureStdout returns what fn prints. The output must fit in a pipe buffer.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	stdout := os.Stdout
	os.Stdout = writer

	fn()

	os.Stdout = stdout

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func TestFollowLogsPrintsJSON(t *testing.T) {
	const message string = "\x1b[31mred\x1b[0m"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `data: {"type":"line","log":{"level":"info","message":"\u001b[31mred\u001b[0m"}}`+"\n\n")
	}))

	defer server.Close()

	out := captureStdout(t, func() {
		if err := followLogs(clientOptions{
			host: server.URL,
			jsonOut: true,
		}, "/"); err != nil {
			t.Error(err)
		}
	})

	var entry logLine

	if err := json.Unmarshal([]byte(out), &entry); err != nil {
		t.Fatalf("output %q: %v", out, err)
	}

	if entry.Message != message {
		t.Errorf("message = %q, want %q", entry.Message, message)
	}
}

func TestFollowLogsReadsLargeBacklog(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// The padding makes the frame larger than a default bufio.Scanner token without filling the test's stdout pipe.
		fmt.Fprintf(w, `data: {"type":"backlog","padding":%q,"logs":[{"message":"last"}]}`+"\n\n", strings.Repeat("x", 100<<10))
	}))

	defer server.Close()

	if out := captureStdout(t, func() {
		if err := followLogs(clientOptions{
			host: server.URL,
		}, "/"); err != nil {
			t.Error(err)
		}
	}); !strings.Contains(out, "last") {
		t.Errorf("output = %q, want the backlog entry", out)
	}
}
