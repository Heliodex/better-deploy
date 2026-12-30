package main

import (
	"encoding/json/v2"
	"net/http"
	"strings"
	"testing"
)

func newTestStorage(t *testing.T) *storageServer {
	t.Helper()

	s, err := newStorageServer(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(s.close)

	return s
}

// storagePost sends one request as the app and returns its status and body.
func storagePost(t *testing.T, s *storageServer, app, path string, body any) (int, string) {
	t.Helper()

	resp := storageSQL(t, s, s.tokenFor(app), path, body)

	defer resp.Body.Close()

	return resp.StatusCode, readBody(t, resp)
}

func TestMultiStatementWritesAreAtomic(t *testing.T) {
	t.Parallel()

	s := newTestStorage(t)

	if status, body := storagePost(t, s, "demo", "/v1/exec", map[string]any{"sql": "create table items (value text unique)"}); status != http.StatusOK {
		t.Fatalf("create: %d %s", status, body)
	}

	for _, path := range []string{"/v1/exec", "/v1/write"} {
		if status, body := storagePost(t, s, "demo", path, map[string]any{"sql": "insert into items values ('one'); insert into items values ('one')"}); status != http.StatusConflict {
			t.Fatalf("%s: %d %s", path, status, body)
		}

		result, err := s.databaseRows(t.Context(), "demo", "items", 10, 0)
		if err != nil {
			t.Fatal(err)
		}

		if result.Total != 0 {
			t.Fatalf("%s kept %d rows from a failed request", path, result.Total)
		}
	}
}

func TestSessionBoundsRecordedWrites(t *testing.T) {
	t.Parallel()

	s := newTestStorage(t)

	if status, body := storagePost(t, s, "demo", "/v1/exec", map[string]any{"sql": "create table items (value text)"}); status != http.StatusOK {
		t.Fatalf("create: %d %s", status, body)
	}

	status, body := storagePost(t, s, "demo", "/v1/sessions", map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("open: %d %s", status, body)
	}

	var opened storageSessionResponse

	if err := json.Unmarshal([]byte(body), &opened); err != nil {
		t.Fatal(err)
	}

	run := func(sql string, params ...any) {
		t.Helper()

		if status, body := storagePost(t, s, "demo", "/v1/sessions/"+opened.ID+"/exec", map[string]any{"params": params, "sql": sql}); status != http.StatusOK {
			t.Fatalf("exec: %d %s", status, body)
		}
	}
	large, medium := strings.Repeat("x", 900<<10), strings.Repeat("y", 100<<10)

	for range 5 {
		run("delete from items where value = ?", large)
	}

	for range 40 {
		run("delete from items where value = ?", medium)
	}

	run("insert into items values ('one')")
	run("insert into items values ('two')")

	var size int

	s.sessionMu.Lock()
	for _, write := range s.sessions[opened.ID].writes {
		for _, param := range write.statement.Params {
			size += len(param)
		}
	}
	s.sessionMu.Unlock()

	if size > maxChangeLogBytes {
		t.Fatalf("session kept %d bytes of parameters", size)
	}

	if status, body := storagePost(t, s, "demo", "/v1/sessions/"+opened.ID+"/commit", map[string]any{}); status != http.StatusOK {
		t.Fatalf("commit: %d %s", status, body)
	}

	changes, err := s.recentChanges("demo", 1)
	if err != nil {
		t.Fatal(err)
	}

	if len(changes) != 1 || changes[0].RowsAffected != 2 || len(changes[0].Rows) != 2 {
		t.Fatalf("overflow entry = %+v", changes)
	}
}

func TestTransactionLogsReturningWrites(t *testing.T) {
	t.Parallel()

	s := newTestStorage(t)
	s.bus = newEventBus()

	if status, body := storagePost(t, s, "demo", "/v1/exec", map[string]any{"sql": "create table items (value text)"}); status != http.StatusOK {
		t.Fatalf("create: %d %s", status, body)
	}

	since := int64(1)

	if status, body := storagePost(t, s, "demo", "/v1/transaction", map[string]any{
		"statements": []any{
			map[string]any{"query": true, "sql": "select count(*) from items"},
			map[string]any{"query": true, "sql": "insert into items values ('one'), ('two') returning value"},
			map[string]any{"query": true, "sql": "select value from items"},
		},
	}); status != http.StatusOK {
		t.Fatalf("transaction: %d %s", status, body)
	}

	changes, err := s.recentChanges("demo", 10)
	if err != nil {
		t.Fatal(err)
	}

	if len(changes) != 2 || changes[0].RowsAffected != 2 || len(changes[0].Rows) != 2 || changes[0].Rows[0].Columns[0] != "value" {
		t.Fatalf("changes = %+v", changes)
	}

	if _, replay, _, _ := s.bus.subscribe("demo", "storage", &since); len(replay) != 1 {
		t.Fatalf("%d storage events, want 1", len(replay))
	}
}

func TestTransactionSharesResponseBudget(t *testing.T) {
	t.Parallel()

	s := newTestStorage(t)
	statement := map[string]any{
		"query": true,
		"sql": "with recursive n(i) as (select 1 union all select i + 1 from n where i < 7) select hex(zeroblob(500000)) from n",
	}
	status, body := storagePost(t, s, "demo", "/v1/transaction", map[string]any{"statements": []any{statement, statement, statement}})

	if status != http.StatusOK {
		t.Fatalf("%d %s", status, body)
	}

	if len(body) > maxStorageResult+maxStorageSQL {
		t.Fatalf("response is %d bytes, limit %d", len(body), maxStorageResult)
	}
}
