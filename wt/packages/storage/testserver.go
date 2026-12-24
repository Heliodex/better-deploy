//go:build !wasip1 && !wt_native

package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

type (
	// testExecer is shared by *sql.DB and *sql.Tx.
	testExecer interface {
		ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	}

	testKVItem struct {
		value string
		expires time.Time
	}

	// TestServer is an in-memory storage service for handler tests. It speaks the same HTTP wire format as the supervisor's storage service, backed by SQLite, and is excluded from wasm builds.
	TestServer struct {
		*httptest.Server

		Token string
		// Now is the clock for key-value TTLs; nil uses time.Now. Set it before the first request to test expiry.
		Now func() time.Time
		db *sql.DB
		mu sync.Mutex
		sessions map[string]*sql.Tx
		migrations int
		checksums map[int]string
		kv map[string]testKVItem
	}

	// testQueryer is shared by *sql.Conn, *sql.DB and *sql.Tx.
	testQueryer interface {
		QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	}

	testRequest struct {
		SQL string `json:"sql"`
		Params []jsontext.Value `json:"params,omitempty"`
		MaxRows int `json:"max_rows,omitempty"`
	}

	testResponse struct {
		Columns []string `json:"columns"`
		Rows [][]any `json:"rows"`
		RowsAffected int64 `json:"rows_affected,omitempty"`
		LastInsertID int64 `json:"last_insert_id,omitempty"`
		Truncated bool `json:"truncated,omitempty"`
	}

	testResults struct {
		Results []testResponse `json:"results"`
	}

	testStatement struct {
		SQL string `json:"sql"`
		Params []jsontext.Value `json:"params,omitempty"`
		Query bool `json:"query,omitempty"`
	}

	testMigration struct {
		Version int `json:"version"`
		Statements []testStatement `json:"statements,omitempty"`
	}

	testStatements struct {
		Statements []testStatement `json:"statements"`
	}
)

var testServerSequence atomic.Uint64

// Close stops the HTTP server and rolls back any open sessions.
func (s *TestServer) Close() {
	s.Server.Close()
	s.mu.Lock()
	for _, tx := range s.sessions {
		_ = tx.Rollback()
	}

	s.sessions = nil

	s.mu.Unlock()

	_ = s.db.Close()
}

// NewClient returns a storage client pointed at this server, without touching WT_STORAGE_* variables.
func (s *TestServer) NewClient(httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}

	return &Client{
		baseURL: s.URL,
		token: s.Token,
		http: httpClient,
	}
}

// testConstraintName names the constraints an app is likely to react to, as the supervisor does.
func testConstraintName(code int) string {
	switch code {
	case sqlite3.SQLITE_CONSTRAINT_CHECK:
		return "CHECK"
	case sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY:
		return "FOREIGN KEY"
	case sqlite3.SQLITE_CONSTRAINT_NOTNULL:
		return "NOT NULL"
	case sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY:
		return "PRIMARY KEY"
	case sqlite3.SQLITE_CONSTRAINT_UNIQUE:
		return "UNIQUE"
	}

	return "CONSTRAINT"
}

// testMigrationChecksum hashes a migration's statements so a re-sent version can be compared with the one applied.
func testMigrationChecksum(request testMigration) (string, error) {
	data, err := json.Marshal(request.Statements)
	if err != nil {
		return "", err
	}

	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:]), nil
}

// testParams decodes JSON parameters for database/sql, keeping integers exact.
func testParams(values []jsontext.Value) ([]any, error) {
	out := make([]any, len(values))

	for i, value := range values {
		decoded, err := decodeValue(value)
		if err != nil {
			return nil, fmt.Errorf("parameter %d: %w", i+1, err)
		}

		out[i] = decoded
	}

	return out, nil
}

// testExec runs one write and reports its counts.
func testExec(ctx context.Context, q testExecer, statement testStatement) (testResponse, error) {
	params, err := testParams(statement.Params)
	if err != nil {
		return testResponse{}, err
	}

	result, err := q.ExecContext(ctx, statement.SQL, params...)
	if err != nil {
		return testResponse{}, err
	}

	affected, _ := result.RowsAffected()
	lastID, _ := result.LastInsertId()

	return testResponse{
		RowsAffected: affected,
		LastInsertID: lastID,
	}, nil
}

// testValue normalises one driver value to a JSON scalar or the blob envelope.
func testValue(value any, columnTypes []*sql.ColumnType, index int) any {
	switch value := value.(type) {
	case []byte:
		if index < len(columnTypes) && strings.Contains(strings.ToUpper(columnTypes[index].DatabaseTypeName()), "BLOB") {
			return map[string]string{"$b64": base64.StdEncoding.EncodeToString(value)}
		}

		return string(value)
	case time.Time:
		return value.UTC().Format(time.RFC3339Nano)
	case int:
		return int64(value)
	case int8:
		return int64(value)
	case int16:
		return int64(value)
	case int32:
		return int64(value)
	case uint:
		return uint64(value)
	case uint8:
		return int64(value)
	case uint16:
		return int64(value)
	case uint32:
		return int64(value)
	default:
		return value
	}
}

// testQuery runs one query and normalises row values for the storage wire format.
func testQuery(ctx context.Context, q testQueryer, request testRequest) (testResponse, error) {
	maxRows := request.MaxRows
	if maxRows <= 0 || maxRows > 1000 {
		maxRows = 1000
	}

	params, err := testParams(request.Params)
	if err != nil {
		return testResponse{}, err
	}

	rows, err := q.QueryContext(ctx, request.SQL, params...)
	if err != nil {
		return testResponse{}, err
	}

	defer rows.Close()

	columns, err := rows.Columns()
	if err != nil {
		return testResponse{}, err
	}

	columnTypes, _ := rows.ColumnTypes()
	out := make([][]any, 0, maxRows)

	var truncated bool

	for rows.Next() {
		if len(out) >= maxRows {
			truncated = true
			break
		}

		values := make([]any, len(columns))
		targets := make([]any, len(columns))

		for i := range values {
			targets[i] = &values[i]
		}

		if err := rows.Scan(targets...); err != nil {
			return testResponse{}, err
		}

		for i, value := range values {
			values[i] = testValue(value, columnTypes, i)
		}

		out = append(out, values)
	}

	if err := rows.Err(); err != nil {
		return testResponse{}, err
	}

	return testResponse{
		Columns: columns,
		Rows: out,
		Truncated: truncated,
	}, nil
}

// readOnlyQuery runs one query with writes refused, which the supervisor does through its authoriser.
func (s *TestServer) readOnlyQuery(ctx context.Context, request testRequest) (testResponse, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return testResponse{}, err
	}

	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `pragma query_only = 1`); err != nil {
		return testResponse{}, err
	}

	// The server has one connection, so a cancelled request must still make it writable again.
	defer func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), `pragma query_only = 0`)
	}()

	return testQuery(ctx, conn, request)
}

// writeStorageTestJSON writes one storage response.
func writeStorageTestJSON(w http.ResponseWriter, status int, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)

	_, _ = w.Write(append(data, '\n'))
}

// writeStorageTestError writes one storage error response.
func writeStorageTestError(w http.ResponseWriter, status int, message, code string) {
	writeStorageTestJSON(w, status, errorResponse{
		Error: message,
		Code: code,
	})
}

// readStorageTestJSON decodes a bounded JSON body and writes a 400 on failure.
func readStorageTestJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	data, err := io.ReadAll(r.Body)

	if err != nil {
		writeStorageTestError(w, http.StatusBadRequest, err.Error(), "invalid")
		return false
	}

	if err := json.Unmarshal(data, out); err != nil {
		writeStorageTestError(w, http.StatusBadRequest, err.Error(), "invalid")
		return false
	}

	return true
}

// handleKV serves the key-value endpoints from a map with the supervisor's TTL and fixed-window semantics.
func (s *TestServer) handleKV(w http.ResponseWriter, r *http.Request, op string) {
	var request kvRequest
	if !readStorageTestJSON(w, r, &request) {
		return
	}

	if request.Key == "" {
		writeStorageTestError(w, http.StatusBadRequest, "key must not be empty", "invalid")
		return
	}

	now := time.Now()

	if s.Now != nil {
		now = s.Now()
	}

	expires := time.Time{}

	if request.TTLMS > 0 {
		expires = now.Add(time.Duration(request.TTLMS) * time.Millisecond)
	}

	s.mu.Lock()

	defer s.mu.Unlock()

	item, found := s.kv[request.Key]
	if found && !item.expires.IsZero() && !now.Before(item.expires) {
		delete(s.kv, request.Key)

		item, found = testKVItem{}, false
	}

	expiry := func(at time.Time) string {
		if at.IsZero() {
			return ""
		}

		return at.UTC().Format(time.RFC3339Nano)
	}

	switch op {
	case "get":
		writeStorageTestJSON(w, http.StatusOK, kvResponse{
			Found: found,
			Value: item.value,
			ExpiresAt: expiry(item.expires),
		})
	case "set":
		s.kv[request.Key] = testKVItem{
			value: request.Value,
			expires: expires,
		}

		writeStorageTestJSON(w, http.StatusOK, map[string]bool{"stored": true})
	case "delete":
		delete(s.kv, request.Key)
		writeStorageTestJSON(w, http.StatusOK, map[string]bool{"deleted": found})
	case "incr":
		var current int64

		if found {
			parsed, err := strconv.ParseInt(item.value, 10, 64)
			if err != nil {
				writeStorageTestError(w, http.StatusConflict, "kv value is not an integer", "not_integer")
				return
			}

			current, expires = parsed, item.expires
		}

		by := request.By
		if by == 0 {
			by = 1
		}

		current += by
		s.kv[request.Key] = testKVItem{
			value: strconv.FormatInt(current, 10),
			expires: expires,
		}

		writeStorageTestJSON(w, http.StatusOK, kvIncrResponse{
			Value: current,
			ExpiresAt: expiry(expires),
		})
	default:
		http.NotFound(w, r)
	}
}

// writeStorageTestSQLError maps a driver error to the supervisor's storage error shape.
func writeStorageTestSQLError(w http.ResponseWriter, err error) {
	status, body := http.StatusInternalServerError, errorResponse{
		Error: err.Error(),
		Code: "internal",
	}

	if sqliteErr, ok := errors.AsType[*sqlite.Error](err); ok {
		body.SQLiteCode = sqliteErr.Code()

		switch body.SQLiteCode & 0xff {
		case sqlite3.SQLITE_CONSTRAINT:
			status, body.Code = http.StatusConflict, "constraint"
			body.Constraint = testConstraintName(body.SQLiteCode)
		case sqlite3.SQLITE_READONLY:
			status, body.Code = http.StatusForbidden, "denied"
		}
	}

	writeStorageTestJSON(w, status, body)
}

// createSession pins one transaction for WithTx.
func (s *TestServer) createSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		writeStorageTestSQLError(w, err)
		return
	}

	id := fmt.Sprintf("session-%d", time.Now().UnixNano())

	s.mu.Lock()

	s.sessions[id] = tx

	s.mu.Unlock()
	writeStorageTestJSON(w, http.StatusOK, map[string]any{"id": id, "expiresAt": time.Now().Add(time.Minute).UTC()})
}

// handleBatch runs one transaction over every write statement.
func (s *TestServer) handleBatch(w http.ResponseWriter, r *http.Request) {
	var request testStatements
	if !readStorageTestJSON(w, r, &request) {
		return
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeStorageTestSQLError(w, err)
		return
	}

	results := make([]testResponse, len(request.Statements))

	for i, statement := range request.Statements {
		results[i], err = testExec(r.Context(), tx, statement)

		if err != nil {
			_ = tx.Rollback()

			writeStorageTestSQLError(w, err)

			return
		}
	}

	if err := tx.Commit(); err != nil {
		writeStorageTestSQLError(w, err)
		return
	}

	writeStorageTestJSON(w, http.StatusOK, testResults{
		Results: results,
	})
}

// handleMigration records a version and runs its statements once.
func (s *TestServer) handleMigration(w http.ResponseWriter, r *http.Request) {
	var request testMigration
	if !readStorageTestJSON(w, r, &request) {
		return
	}

	checksum, err := testMigrationChecksum(request)
	if err != nil {
		writeStorageTestSQLError(w, err)
		return
	}

	s.mu.Lock()

	current := s.migrations
	stored, recorded := s.checksums[request.Version]

	s.mu.Unlock()

	if request.Version <= current {
		// Like the supervisor, an applied version must be resent unchanged. Versions applied before checksums were recorded here have none to compare.
		if recorded && stored != checksum {
			message := fmt.Sprintf("migration checksum mismatch: version %d was already applied with different statements; leave applied versions unchanged and put new statements in version %d", request.Version, current+1)

			writeStorageTestError(w, http.StatusConflict, message, "migration_checksum")

			return
		}

		writeStorageTestJSON(w, http.StatusOK, map[string]any{"applied": false, "version": request.Version})

		return
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeStorageTestSQLError(w, err)
		return
	}

	for _, statement := range request.Statements {
		if _, err := testExec(r.Context(), tx, statement); err != nil {
			_ = tx.Rollback()

			writeStorageTestSQLError(w, err)

			return
		}
	}

	if err := tx.Commit(); err != nil {
		writeStorageTestSQLError(w, err)
		return
	}

	s.mu.Lock()

	s.migrations = request.Version
	s.checksums[request.Version] = checksum

	s.mu.Unlock()
	writeStorageTestJSON(w, http.StatusOK, map[string]any{"applied": true, "version": request.Version})
}

// handleSession routes one session operation.
func (s *TestServer) handleSession(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/v1/sessions/")
	id, action, found := strings.Cut(rest, "/")

	s.mu.Lock()

	tx := s.sessions[id]

	s.mu.Unlock()

	if !found || tx == nil {
		http.NotFound(w, r)
		return
	}

	switch action {
	case "query":
		var request testRequest
		if !readStorageTestJSON(w, r, &request) {
			return
		}

		response, err := testQuery(r.Context(), tx, request)
		if err != nil {
			writeStorageTestSQLError(w, err)
			return
		}

		writeStorageTestJSON(w, http.StatusOK, response)
	case "exec":
		var request testRequest
		if !readStorageTestJSON(w, r, &request) {
			return
		}

		response, err := testExec(r.Context(), tx, testStatement{
			SQL: request.SQL,
			Params: request.Params,
		})
		if err != nil {
			writeStorageTestSQLError(w, err)
			return
		}

		writeStorageTestJSON(w, http.StatusOK, response)
	case "commit":
		s.mu.Lock()
		delete(s.sessions, id)
		s.mu.Unlock()

		if err := tx.Commit(); err != nil {
			writeStorageTestSQLError(w, err)
			return
		}

		writeStorageTestJSON(w, http.StatusOK, map[string]bool{"committed": true})
	case "rollback":
		s.mu.Lock()
		delete(s.sessions, id)
		s.mu.Unlock()

		if err := tx.Rollback(); err != nil {
			writeStorageTestSQLError(w, err)
			return
		}

		writeStorageTestJSON(w, http.StatusOK, map[string]bool{"rolled_back": true})
	default:
		http.NotFound(w, r)
	}
}

// handleTransaction runs reads and writes in one transaction.
func (s *TestServer) handleTransaction(w http.ResponseWriter, r *http.Request) {
	var request testStatements
	if !readStorageTestJSON(w, r, &request) {
		return
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeStorageTestSQLError(w, err)
		return
	}

	results := make([]testResponse, len(request.Statements))

	for i, statement := range request.Statements {
		if statement.Query {
			results[i], err = testQuery(r.Context(), tx, testRequest{
				SQL: statement.SQL,
				Params: statement.Params,
			})
		} else {
			results[i], err = testExec(r.Context(), tx, statement)
		}

		if err != nil {
			_ = tx.Rollback()

			writeStorageTestSQLError(w, err)

			return
		}
	}

	if err := tx.Commit(); err != nil {
		writeStorageTestSQLError(w, err)
		return
	}

	writeStorageTestJSON(w, http.StatusOK, testResults{
		Results: results,
	})
}

// respondExec writes one exec response.
func (s *TestServer) respondExec(ctx context.Context, w http.ResponseWriter, q testExecer, statement testStatement) {
	response, err := testExec(ctx, q, statement)
	if err != nil {
		writeStorageTestSQLError(w, err)
		return
	}

	writeStorageTestJSON(w, http.StatusOK, response)
}

// respondWrite writes one returning-write response.
func (s *TestServer) respondWrite(ctx context.Context, w http.ResponseWriter, request testRequest) {
	response, err := testQuery(ctx, s.db, request)
	if err != nil {
		writeStorageTestSQLError(w, err)
		return
	}

	response.RowsAffected = int64(len(response.Rows))

	writeStorageTestJSON(w, http.StatusOK, response)
}

// handle authenticates one storage request and dispatches the same endpoint shape as the supervisor.
func (s *TestServer) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+s.Token {
		writeStorageTestError(w, http.StatusUnauthorized, "unauthorized", "unauthorized")
		return
	}

	switch {
	case r.URL.Path == "/v1/query":
		var request testRequest
		if !readStorageTestJSON(w, r, &request) {
			return
		}

		response, err := s.readOnlyQuery(r.Context(), request)
		if err != nil {
			writeStorageTestSQLError(w, err)
			return
		}

		writeStorageTestJSON(w, http.StatusOK, response)
	case r.URL.Path == "/v1/write":
		var request testRequest
		if !readStorageTestJSON(w, r, &request) {
			return
		}

		s.respondWrite(r.Context(), w, request)
	case r.URL.Path == "/v1/exec":
		var request testRequest
		if !readStorageTestJSON(w, r, &request) {
			return
		}

		s.respondExec(r.Context(), w, s.db, testStatement{
			SQL: request.SQL,
			Params: request.Params,
		})
	case r.URL.Path == "/v1/batch":
		s.handleBatch(w, r)
	case r.URL.Path == "/v1/transaction":
		s.handleTransaction(w, r)
	case r.URL.Path == "/v1/migrate":
		s.handleMigration(w, r)
	case strings.HasPrefix(r.URL.Path, "/v1/kv/"):
		s.handleKV(w, r, strings.TrimPrefix(r.URL.Path, "/v1/kv/"))
	case r.URL.Path == "/v1/sessions":
		s.createSession(w, r)
	case strings.HasPrefix(r.URL.Path, "/v1/sessions/"):
		s.handleSession(w, r)
	default:
		http.NotFound(w, r)
	}
}

// NewTestServer starts an isolated in-memory storage service. Call Close when the test finishes.
func NewTestServer() (*TestServer, error) {
	dsn := fmt.Sprintf("file:storage-test-%d?mode=memory&cache=shared&_pragma=foreign_keys(1)", testServerSequence.Add(1))
	db, err := sql.Open("sqlite", dsn)

	if err != nil {
		return nil, err
	}
	// A single connection keeps an in-memory database visible to sessions and serialises test traffic.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	server := &TestServer{
		Token: "test-token",
		db: db,
		sessions: map[string]*sql.Tx{},
		checksums: map[int]string{},
		kv: map[string]testKVItem{},
	}
	server.Server = httptest.NewServer(http.HandlerFunc(server.handle))

	return server, nil
}
