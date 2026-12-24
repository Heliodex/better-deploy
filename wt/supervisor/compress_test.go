package main

import (
	"bufio"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCompressibleMediaType(t *testing.T) {
	for mediaType, want := range map[string]bool{
		"application/json": true,
		"application/ld+json": true,
		"application/octet-stream": false,
		"application/x-ndjson": true,
		"image/png": false,
		"image/svg+xml": true,
		"text/csv": true,
		"text/event-stream": false,
		"text/html": true,
	} {
		if got := compressibleMediaType(mediaType); got != want {
			t.Errorf("compressibleMediaType(%q) = %v, want %v", mediaType, got, want)
		}
	}
}

func TestProxyCompressesJSON(t *testing.T) {
	payload := `{"data":"` + strings.Repeat("x", 1024) + `"}`

	var seenAccept string

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAccept = r.Header.Get("Accept-Encoding")

		w.Header().Set("Content-Type", "application/json")

		_, _ = w.Write([]byte(payload))
	}))

	defer backend.Close()

	parsed, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}

	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatal(err)
	}

	s := testSupervisor()
	proxy := s.newProxy(&app{
		name: "demo",
		port: port,
	})
	req := httptest.NewRequest(http.MethodGet, "http://demo.localhost/data", nil)
	req.Host = "demo.localhost"

	req.Header.Set("Accept-Encoding", "gzip")

	rec := httptest.NewRecorder()

	proxy.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("proxy = %d: %s", rec.Code, rec.Body.String())
	}

	if seenAccept != "identity" {
		t.Errorf("target Accept-Encoding = %q, want identity", seenAccept)
	}

	if rec.Header().Get("Content-Encoding") != "gzip" || rec.Header().Get("Content-Length") != "" {
		t.Errorf("compression headers = %v", rec.Header())
	}

	reader, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}

	body, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}

	if string(body) != payload {
		t.Errorf("decompressed body differs, got %d bytes want %d", len(body), len(payload))
	}
}

func TestProxyLeavesSSEAlone(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")

		_, _ = w.Write([]byte("data: hello\n\n"))
	}))

	defer backend.Close()

	parsed, _ := url.Parse(backend.URL)
	port, _ := strconv.Atoi(parsed.Port())
	s := testSupervisor()
	proxy := s.newProxy(&app{
		name: "demo",
		port: port,
	})
	req := httptest.NewRequest(http.MethodGet, "http://demo.localhost/events", nil)

	req.Header.Set("Accept-Encoding", "gzip")

	rec := httptest.NewRecorder()

	proxy.ServeHTTP(rec, req)

	if rec.Header().Get("Content-Encoding") != "" {
		t.Errorf("SSE was compressed: %v", rec.Header())
	}

	if rec.Body.String() != "data: hello\n\n" {
		t.Errorf("SSE body = %q", rec.Body.String())
	}
}

// testProxyPort returns the port of a test backend.
func testProxyPort(t *testing.T, backend *httptest.Server) int {
	t.Helper()

	parsed, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}

	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatal(err)
	}

	return port
}

func TestProxyCompressesText(t *testing.T) {
	payload := strings.Repeat("plain text ", 100)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")

		_, _ = io.WriteString(w, payload)
	}))

	defer backend.Close()

	s := testSupervisor()
	proxy := s.newProxy(&app{
		name: "demo",
		port: testProxyPort(t, backend),
	})
	req := httptest.NewRequest(http.MethodGet, "http://demo.localhost/text", nil)

	req.Header.Set("Accept-Encoding", "gzip")

	rec := httptest.NewRecorder()

	proxy.ServeHTTP(rec, req)

	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Errorf("text was not compressed: %v", rec.Header())
	}
}

// TestProxyStreamsCompressedNDJSON checks that a compressed stream still delivers each flushed line before the app finishes.
func TestProxyStreamsCompressedNDJSON(t *testing.T) {
	release := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")

		_, _ = io.WriteString(w, `{"line":1}`+"\n")
		_ = http.NewResponseController(w).Flush()

		<-release

		_, _ = io.WriteString(w, `{"line":2}`+"\n")
	}))

	defer backend.Close()
	defer close(release)

	s := testSupervisor()
	proxy := s.newProxy(&app{
		name: "demo",
		port: testProxyPort(t, backend),
	})
	front := httptest.NewServer(proxy)

	defer front.Close()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, front.URL+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Accept-Encoding", "gzip")

	resp, err := (&http.Transport{
		DisableCompression: true,
	}).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	defer resp.Body.Close()

	if resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", resp.Header.Get("Content-Encoding"))
	}

	lines := make(chan string, 1)

	go func() {
		reader, err := gzip.NewReader(resp.Body)
		if err != nil {
			lines <- "error: " + err.Error()

			return
		}

		line, _ := bufio.NewReader(reader).ReadString('\n')
		lines <- line
	}()

	select {
	case line := <-lines:
		if line != `{"line":1}`+"\n" {
			t.Errorf("first line = %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first NDJSON line was held back by compression")
	}
}

func TestCompressResponseSkipsPartialContent(t *testing.T) {
	res := &http.Response{
		StatusCode: http.StatusPartialContent,
		Request: httptest.NewRequest(http.MethodGet, "/", nil),
		Header: http.Header{
			"Content-Type": {"text/plain"},
			"Content-Range": {"bytes 0-999/5000"},
		},
		ContentLength: 1000,
		Body: http.NoBody,
	}

	if err := compressResponse(res, "gzip"); err != nil {
		t.Fatal(err)
	}

	if got := res.Header.Get("Content-Encoding"); got != "" {
		t.Errorf("a partial response was encoded as %q", got)
	}
}

func TestAcceptsEncodingPrefersExactMatch(t *testing.T) {
	for header, want := range map[string]bool{
		"*;q=0, gzip": true,
		"*, gzip;q=0": false,
		"*": true,
		"br, *;q=0": false,
		"": false,
	} {
		if got := acceptsEncoding(header, "gzip"); got != want {
			t.Errorf("acceptsEncoding(%q) = %t, want %t", header, got, want)
		}
	}
}
