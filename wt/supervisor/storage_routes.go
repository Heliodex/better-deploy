package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

type (
	// storageBody is a request body that was read before the request took a query slot.
	storageBody struct {
		*bytes.Reader

		data []byte
	}

	// storageResponseWriter frees the query slot when the response starts, and bounds how long the client may take to read it.
	storageResponseWriter struct {
		http.ResponseWriter

		release func()
	}
)

func (storageBody) Close() error {
	return nil
}

func (w *storageResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *storageResponseWriter) WriteHeader(status int) {
	w.release()

	_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Now().Add(storageResponseTimeout))

	w.ResponseWriter.WriteHeader(status)
}

// readStorageBody reads a bounded request body within storageBodyTimeout and writes the matching error when it cannot.
func readStorageBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if body, ok := r.Body.(storageBody); ok {
		return body.data, true
	}

	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(storageBodyTimeout))

	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxStorageBody))
	if err == nil {
		_ = controller.SetReadDeadline(time.Time{})

		return data, true
	}

	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
		return nil, false
	}

	if errors.Is(err, os.ErrDeadlineExceeded) {
		writeError(w, http.StatusRequestTimeout, "request body took too long")
		return nil, false
	}

	writeStorageError(w, fmt.Errorf("%w: read body: %w", errStorageInvalid, err))

	return nil, false
}

func readStorageJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	data, ok := readStorageBody(w, r)
	if !ok {
		return false
	}

	if len(data) == 0 {
		writeStorageError(w, fmt.Errorf("%w: empty body", errStorageInvalid))
		return false
	}

	if err := json.Unmarshal(data, out); err != nil {
		writeStorageError(w, fmt.Errorf("%w: invalid JSON: %w", errStorageInvalid, err))
		return false
	}

	return true
}

// readStorageRows scans and encodes a query result, stopping at maxRows or when the remaining response budget is spent. The rows it returns are deducted from the budget.
func readStorageRows(rows *sql.Rows, maxRows int, budget *int) (storageResult, error) {
	columns, err := rows.Columns()
	if err != nil {
		return storageResult{}, err
	}

	if len(columns) > maxStorageColumns {
		return storageResult{}, errors.New("query returns too many columns")
	}

	values := make([]any, len(columns))
	dest := make([]any, len(columns))

	for i := range values {
		dest[i] = &values[i]
	}

	result := storageResult{
		Columns: columns,
	}

	for rows.Next() {
		if len(result.Rows) >= maxRows {
			result.Truncated = true
			break
		}

		if err := rows.Scan(dest...); err != nil {
			return storageResult{}, err
		}

		// Count each value's quotes and separator too, so a wide result of empty strings is not free.
		size := storageValueOverhead * len(values)

		for _, value := range values {
			size += storageValueSize(value)
		}

		if size > *budget {
			result.Truncated = true
			break
		}

		*budget -= size
		row := make([]any, len(values))

		for i, value := range values {
			row[i] = encodeStorageValue(value)
		}

		result.Rows = append(result.Rows, row)
	}

	if err := rows.Err(); err != nil {
		return storageResult{}, err
	}

	return result, nil
}

// acquireSlot takes a slot from the semaphore, returning false when it stays full for storageQueueTimeout.
func acquireSlot(w http.ResponseWriter, r *http.Request, slots chan struct{}) bool {
	timer := time.NewTimer(storageQueueTimeout)

	defer timer.Stop()

	select {
	case slots <- struct{}{}:
		return true
	case <-r.Context().Done():
	case <-timer.C:
	}

	writeError(w, http.StatusServiceUnavailable, "storage busy")

	return false
}

// slotsFor returns the app's own request semaphore, creating it on first use.
func (s *storageServer) slotsFor(app string) chan struct{} {
	s.mu.Lock()

	defer s.mu.Unlock()

	slots := s.appSlots[app]
	if slots == nil {
		slots = make(chan struct{}, maxStorageAppRequests)
		s.appSlots[app] = slots
	}

	return slots
}

// serveQuery admits one SQL request. The app's own slot covers slow uploads and downloads, while the global slot is held only between them, so one app's stalled connections cannot block the others.
func (s *storageServer) serveQuery(w http.ResponseWriter, r *http.Request, app string) {
	if s.tempOver.Load() {
		writeStorageError(w, errStorageTempBudget)
		return
	}

	slots := s.slotsFor(app)
	if !acquireSlot(w, r, slots) {
		return
	}

	defer func() {
		<-slots
	}()

	data, ok := readStorageBody(w, r)
	if !ok {
		return
	}

	r.Body = storageBody{
		Reader: bytes.NewReader(data),
		data: data,
	}

	if !acquireSlot(w, r, s.querySem) {
		return
	}

	release := sync.OnceFunc(func() {
		<-s.querySem
	})

	defer release()

	s.storageRoutes().serve(&storageResponseWriter{
		ResponseWriter: w,
		release: release,
	}, r, app)
}

// exec runs one write request in a transaction, so several statements in one string apply together, and records the touched rows in the change log.
func (s *storageServer) exec(w http.ResponseWriter, r *http.Request, app string) {
	var req storageRequest
	if !readStorageJSON(w, r, &req) {
		return
	}

	if err := validateStorageSQL(req.SQL); err != nil {
		writeStorageError(w, err)
		return
	}

	params, err := decodeStorageParams(req.Params)
	if err != nil {
		writeStorageError(w, err)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), storageTimeout)

	defer cancel()

	statement := storageStatement{
		SQL: req.SQL,
		Params: req.Params,
	}

	run, err := s.executeSingle(ctx, app, r.Header.Get(requestIDHeader), statement, params, maxStorageRows)
	if err != nil {
		writeStorageError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, run.result)
}

func (s *storageServer) handle(w http.ResponseWriter, r *http.Request) {
	app, ok := s.appFor(r)
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="wt-storage"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)

		return
	}

	// A slow response may have left its write deadline on this connection.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})

	// Publish traffic is part of the event bus and does not consume a query slot.
	// Jobs, blob deletion and KV are host operations rather than SQLite work, so they skip the storage query semaphore too.
	if r.URL.Path == "/v1/publish" || strings.HasPrefix(r.URL.Path, "/v1/jobs") || strings.HasPrefix(r.URL.Path, "/v1/blobs") || strings.HasPrefix(r.URL.Path, "/v1/kv/") {
		s.storageRoutes().serve(w, r, app)
		return
	}

	s.serveQuery(w, r, app)
}

// batch runs a list of write statements in one transaction.
func (s *storageServer) batch(w http.ResponseWriter, r *http.Request, app string) {
	var req storageStatementsRequest
	if !readStorageJSON(w, r, &req) {
		return
	}

	for i, statement := range req.Statements {
		if statement.Query {
			writeStorageError(w, fmt.Errorf("%w: batch statement %d cannot query", errStorageInvalid, i+1))
			return
		}
	}

	params, ok := validateStorageStatements(w, req.Statements, true)
	if !ok {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), storageTimeout)

	defer cancel()

	results, changes, err := s.executeTransaction(ctx, app, r.Header.Get(requestIDHeader), req.Statements, params)
	if err != nil {
		writeStorageError(w, err)
		return
	}

	s.logChanges(app, changes)
	writeJSON(w, http.StatusOK, storageStatementsResponse{
		Results: results,
	})
}

// query runs one statement on the query-only pool.
func (s *storageServer) query(w http.ResponseWriter, r *http.Request, app string) {
	var req storageRequest
	if !readStorageJSON(w, r, &req) {
		return
	}

	if err := validateStorageSQL(req.SQL); err != nil {
		writeStorageError(w, err)
		return
	}

	params, err := decodeStorageParams(req.Params)
	if err != nil {
		writeStorageError(w, err)
		return
	}

	maxRows := req.MaxRows
	if maxRows <= 0 || maxRows > maxStorageRows {
		maxRows = maxStorageRows
	}

	ctx, cancel := context.WithTimeout(r.Context(), storageTimeout)

	defer cancel()

	var result storageResult

	budget := maxStorageResult

	err = s.withReadConn(ctx, app, func(conn *sql.Conn) error {
		unregister, err := requireStorageAuthoriser(conn, true)
		if err != nil {
			return err
		}

		defer func() {
			_ = unregister()
		}()

		rows, err := conn.QueryContext(ctx, req.SQL, params...)
		if err != nil {
			return err
		}

		defer rows.Close()

		result, err = readStorageRows(rows, maxRows, &budget)

		return err
	})
	if err != nil {
		writeStorageError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, result)
}

// writeReturning runs a statement that both changes rows and returns them, such as INSERT ... RETURNING, and records the rows in the change log.
func (s *storageServer) writeReturning(w http.ResponseWriter, r *http.Request, app string) {
	var req storageRequest
	if !readStorageJSON(w, r, &req) {
		return
	}

	if err := validateStorageSQL(req.SQL); err != nil {
		writeStorageError(w, err)
		return
	}

	params, err := decodeStorageParams(req.Params)
	if err != nil {
		writeStorageError(w, err)
		return
	}

	maxRows := req.MaxRows
	if maxRows <= 0 || maxRows > maxStorageRows {
		maxRows = maxStorageRows
	}

	ctx, cancel := context.WithTimeout(r.Context(), storageTimeout)

	defer cancel()

	statement := storageStatement{
		SQL: req.SQL,
		Params: req.Params,
		Query: true,
	}

	run, err := s.executeSingle(ctx, app, r.Header.Get(requestIDHeader), statement, params, maxRows)
	if err != nil {
		writeStorageError(w, err)
		return
	}

	run.result.RowsAffected = run.affected

	writeJSON(w, http.StatusOK, run.result)
}
