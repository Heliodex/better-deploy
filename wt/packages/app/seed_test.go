package app

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/heliodex/better-deploy/wt/packages/v2/storage"
)

func TestSeedOnce(t *testing.T) {
	cases := []struct {
		name string
		seeded, rows int64
		wantSeed bool
	}{
		{
			name: "empty table seeds",
			seeded: 0,
			rows: 0,
			wantSeed: true,
		},
		{
			name: "existing rows only mark seeded",
			seeded: 0,
			rows: 3,
			wantSeed: false,
		},
		{
			name: "seeded marker skips everything",
			seeded: 1,
			rows: 0,
			wantSeed: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var statements []string

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, _ := io.ReadAll(r.Body)

				var req struct {
					SQL string `json:"sql"`
				}

				_ = json.Unmarshal(data, &req)
				statements = append(statements, req.SQL)

				w.Header().Set("Content-Type", "application/json")

				switch {
				case strings.Contains(req.SQL, "from meta"):
					_, _ = fmt.Fprintf(w, `{"columns":["count"],"rows":[[%d]]}`, tc.seeded)
				case strings.Contains(req.SQL, "notes"):
					_, _ = fmt.Fprintf(w, `{"columns":["count"],"rows":[[%d]]}`, tc.rows)
				default:
					_, _ = io.WriteString(w, `{"rows_affected":1}`)
				}
			}))

			defer server.Close()

			t.Setenv("WT_STORAGE_URL", server.URL)
			t.Setenv("WT_STORAGE_TOKEN", "test")

			client, err := storage.New(server.Client())
			if err != nil {
				t.Fatal(err)
			}

			var calls int

			err = SeedOnce(context.Background(), client, "notes", func(context.Context) error {
				calls++

				return nil
			})
			if err != nil {
				t.Fatal(err)
			}

			if got := calls == 1; got != tc.wantSeed {
				t.Errorf("seed ran = %v, want %v", got, tc.wantSeed)
			}

			var marked bool

			for _, statement := range statements {
				if strings.Contains(statement, "insert or ignore into meta") {
					marked = true
				}
			}

			if want := tc.seeded == 0; marked != want {
				t.Errorf("marked seeded = %v, want %v", marked, want)
			}
		})
	}
}
