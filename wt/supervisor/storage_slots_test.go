package main

import (
	"fmt"
	"net"
	"net/http"
	"testing"
	"time"
)

// TestStalledRequestsBlockOnlyTheirApp opens enough stalled connections for one app to fill every global query slot.
func TestStalledRequestsBlockOnlyTheirApp(t *testing.T) {
	const large string = `{"sql":"with recursive n(i) as (select 1 union all select i + 1 from n where i < 15) select hex(zeroblob(250000)) from n"}`

	t.Parallel()

	for name, request := range map[string]string{
		"upload": "Content-Length: 100\r\n\r\n{",
		"download": fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(large), large),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newTestStorage(t)
			token := s.tokenFor("stalled")

			for range maxStorageConcurrentQueries + 4 {
				conn, err := net.Dial("tcp", s.listener.Addr().String())
				if err != nil {
					t.Fatal(err)
				}

				defer conn.Close()

				// A small receive buffer keeps the supervisor blocked on the response.
				if tcp, ok := conn.(*net.TCPConn); ok {
					if err := tcp.SetReadBuffer(4 << 10); err != nil {
						t.Fatal(err)
					}
				}

				if _, err := fmt.Fprintf(conn, "POST /v1/query HTTP/1.1\r\nHost: storage\r\nAuthorization: Bearer %s\r\n%s", token, request); err != nil {
					t.Fatal(err)
				}
			}

			time.Sleep(time.Second)

			if status, body := storagePost(t, s, "other", "/v1/query", map[string]any{"sql": "select 1"}); status != http.StatusOK {
				t.Fatalf("other app: %d %s", status, body)
			}
		})
	}
}
