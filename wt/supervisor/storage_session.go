package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"
)

type (
	storageSessionCloseResponse struct {
		Committed bool `json:"committed"`
		RolledBack bool `json:"rolled_back"`
	}

	storageSessionResponse struct {
		ID string `json:"id"`
		ExpiresAt time.Time `json:"expiresAt"`
	}

	storageSessionWrite struct {
		statement storageStatement
		requestID string
		run storageRun
	}

	// storageSession pins one connection and an open transaction across several requests, so apps can read, decide and write atomically.
	storageSession struct {
		id, app string
		conn *sql.Conn
		tx *sql.Tx
		collector *rowChangeCollector
		hook, authoriser bool
		writes []storageSessionWrite
		// writeBytes counts the statements kept in writes. Once it reaches the change log's own size, logFull is set and the last entry stands for every later write.
		writeBytes int
		logFull bool
		mu sync.Mutex
		closed bool
		expiresAt time.Time // protected by storageServer.sessionMu
	}
)

var (
	errSessionNotFound = errors.New("storage session not found")
	errSessionClosed = errors.New("storage session is closed")
)

func newSessionID() (string, error) {
	var b [16]byte

	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}

	return hex.EncodeToString(b[:]), nil
}

// openSession opens one pinned write connection and starts its transaction.
func (s *storageServer) openSession(ctx context.Context, w http.ResponseWriter, app string) (*storageSession, bool) {
	// A quota change closes the pool that dbFor returns, so keep it out until the connection is open.
	lock := s.opLock(app)

	lock.RLock()

	defer lock.RUnlock()

	db, err := s.dbFor(app)
	if err != nil {
		writeStorageError(w, fmt.Errorf("%w: %w", errStorageUnavailable, err))
		return nil, false
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		writeStorageError(w, fmt.Errorf("%w: %w", errStorageUnavailable, err))
		return nil, false
	}

	if err := configureStorageConn(ctx, conn); err != nil {
		_ = conn.Close()

		writeStorageError(w, fmt.Errorf("%w: %w", errStorageUnavailable, err))

		return nil, false
	}

	collector := &rowChangeCollector{}
	hook := true

	if err := registerRowHook(conn, collector); err != nil {
		log.Printf("storage %s: session pre-update hook: %v", app, err)

		hook = false
	}

	tx, err := conn.BeginTx(context.Background(), nil)
	if err != nil {
		if hook {
			_ = unregisterRowHook(conn)
		}

		_ = conn.Close()

		writeStorageError(w, err)

		return nil, false
	}

	if _, err := requireStorageAuthoriser(conn, false); err != nil {
		_ = tx.Rollback()

		if hook {
			_ = unregisterRowHook(conn)
		}

		_ = conn.Close()

		writeStorageError(w, err)

		return nil, false
	}

	id, err := newSessionID()
	if err != nil {
		_ = unregisterStorageAuthoriser(conn)
		_ = tx.Rollback()

		if hook {
			_ = unregisterRowHook(conn)
		}

		_ = conn.Close()

		writeError(w, http.StatusInternalServerError, "create session id")

		return nil, false
	}

	return &storageSession{
		id: id,
		app: app,
		conn: conn,
		tx: tx,
		collector: collector,
		hook: hook,
		authoriser: true,
		expiresAt: time.Now().Add(storageSessionLease),
	}, true
}

// closeSessions rolls back and removes the app's open sessions, or every app's when app is empty.
func (s *storageServer) closeSessions(app string) {
	s.sessionMu.Lock()

	var closing []*storageSession

	for id, session := range s.sessions {
		if app != "" && session.app != app {
			continue
		}

		delete(s.sessions, id)

		closing = append(closing, session)
	}
	s.sessionMu.Unlock()

	for _, session := range closing {
		_ = s.finishSession(context.Background(), session, false)
	}
}

// pauseSessions blocks the app's new sessions, rolls back its open ones and waits for any that were just being opened, so nothing keeps a connection to its database file. The returned function lets sessions open again.
func (s *storageServer) pauseSessions(app string) func() {
	s.sessionMu.Lock()

	s.sessionsPaused[app]++

	s.sessionMu.Unlock()

	// Closing the open sessions first frees the write lock that a session being opened may be waiting for.
	s.closeSessions(app)
	s.sessionMu.Lock()

	for s.sessionsOpening[app] > 0 {
		s.sessionCond.Wait()
	}
	s.sessionMu.Unlock()
	s.closeSessions(app)

	return func() {
		s.sessionMu.Lock()

		s.sessionsPaused[app]--

		if s.sessionsPaused[app] == 0 {
			delete(s.sessionsPaused, app)
		}

		s.sessionCond.Broadcast()
		s.sessionMu.Unlock()
	}
}

// changes builds change-log entries for the writes recorded during the session.
func (session *storageSession) changes() []storageChange {
	out := make([]storageChange, 0, len(session.writes))

	for _, write := range session.writes {
		out = append(out, write.run.change(write.statement, write.requestID, session.collector))
	}

	return out
}

// record keeps a write for the change log until commit, within a fixed amount of memory however long the session lives.
func (session *storageSession) record(statement storageStatement, requestID string, run storageRun) {
	if session.logFull {
		last := &session.writes[len(session.writes)-1].run
		last.affected += run.affected
		last.end = run.end
		last.omitted += run.omitted

		return
	}

	size := len(statement.SQL) + storageWriteOverhead

	for _, param := range statement.Params {
		size += len(param)
	}

	if size > maxChangeEntrySize {
		statement.Params = omittedChangeParams()
		size = len(statement.SQL) + storageWriteOverhead
	}

	if session.writeBytes+size > maxChangeLogBytes {
		session.logFull = true
		statement = storageStatement{
			SQL: "-- later statements omitted: session is too large",
		}
	}

	session.writeBytes += size
	session.writes = append(session.writes, storageSessionWrite{
		statement: statement,
		requestID: requestID,
		run: run,
	})
}

// finishSession commits or rolls back the pinned transaction, logs committed writes and releases the connection.
func (s *storageServer) finishSession(ctx context.Context, session *storageSession, commit bool) error {
	session.mu.Lock()

	defer session.mu.Unlock()

	if session.closed {
		return nil
	}

	session.closed = true

	var err error

	if session.authoriser {
		if clearErr := unregisterStorageAuthoriser(session.conn); clearErr != nil {
			log.Printf("storage %s: clear session authoriser: %v", session.app, clearErr)

			commit = false
			err = clearErr
		}
	}

	if commit {
		if err = session.tx.Commit(); err != nil {
			_ = session.tx.Rollback()
		} else {
			session.collector.resolveColumns(context.WithoutCancel(ctx), session.conn)
			s.logChanges(session.app, session.changes())
		}
	} else {
		_ = session.tx.Rollback()
	}

	if session.hook {
		if hookErr := unregisterRowHook(session.conn); hookErr != nil {
			log.Printf("storage %s: clear session hook: %v", session.app, hookErr)
		}
	}

	_ = session.conn.Close()

	return err
}

// closeSession removes and finishes a session, treating an expired lease as not found.
func (s *storageServer) closeSession(ctx context.Context, id, app string, commit bool) error {
	// Taken before the session leaves the map, so a database replacement either rolls the session back or waits for its commit.
	lock := s.opLock(app)

	lock.RLock()

	defer lock.RUnlock()

	s.sessionMu.Lock()

	session := s.sessions[id]
	if session == nil || session.app != app {
		s.sessionMu.Unlock()
		return errSessionNotFound
	}

	expired := !time.Now().Before(session.expiresAt)

	delete(s.sessions, id)
	s.sessionMu.Unlock()

	if expired {
		_ = s.finishSession(context.Background(), session, false)

		return errSessionNotFound
	}

	return s.finishSession(ctx, session, commit)
}

// closeSessionsFor rolls back the app's sessions, including any being opened.
func (s *storageServer) closeSessionsFor(app string) {
	s.pauseSessions(app)()
}

// expireSessions rolls back sessions whose lease has elapsed.
func (s *storageServer) expireSessions(now time.Time) {
	s.sessionMu.Lock()

	var expired []*storageSession

	for id, session := range s.sessions {
		if now.Before(session.expiresAt) {
			continue
		}

		delete(s.sessions, id)

		expired = append(expired, session)
	}
	s.sessionMu.Unlock()

	for _, session := range expired {
		_ = s.finishSession(context.Background(), session, false)
	}
}

// reserveSession waits for a pause to end and claims one of the app's session places. It runs before the session opens a connection, so a waiting session holds neither a transaction nor a database file.
func (s *storageServer) reserveSession(ctx context.Context, w http.ResponseWriter, app string) bool {
	defer context.AfterFunc(ctx, func() {
		s.sessionMu.Lock()

		s.sessionCond.Broadcast()
		s.sessionMu.Unlock()
	})()

	s.sessionMu.Lock()

	defer s.sessionMu.Unlock()

	for s.sessionsPaused[app] > 0 && !s.sessionClosed && ctx.Err() == nil {
		s.sessionCond.Wait()
	}

	if s.sessionClosed {
		writeError(w, http.StatusServiceUnavailable, "storage is shutting down")
		return false
	}

	if err := ctx.Err(); err != nil {
		writeStorageError(w, err)
		return false
	}

	appSessions := s.sessionsOpening[app]

	for _, other := range s.sessions {
		if other.app == app {
			appSessions++
		}
	}

	if !countBudget(maxStorageSessions).allows(int64(appSessions)) {
		writeError(w, http.StatusTooManyRequests, "too many storage sessions")
		return false
	}

	s.sessionsOpening[app]++

	return true
}

// registerSession turns a reservation into a live session, or just releases it when session is nil. It reports false when the service closed in the meantime.
func (s *storageServer) registerSession(app string, session *storageSession) bool {
	s.sessionMu.Lock()

	defer s.sessionMu.Unlock()

	s.sessionsOpening[app]--

	if s.sessionsOpening[app] == 0 {
		delete(s.sessionsOpening, app)
	}

	s.sessionCond.Broadcast()

	if session == nil || s.sessionClosed {
		return false
	}

	s.sessions[session.id] = session

	return true
}

// createSession opens and registers a new pinned transaction.
func (s *storageServer) createSession(w http.ResponseWriter, r *http.Request, app string) {
	ctx, cancel := context.WithTimeout(r.Context(), storageTimeout)

	defer cancel()

	if !s.reserveSession(ctx, w, app) {
		return
	}

	session, ok := s.openSession(ctx, w, app)
	if !ok {
		s.registerSession(app, nil)
		return
	}

	// Once registered, the expiry loop and other requests share the session.
	response := storageSessionResponse{
		ID: session.id,
		ExpiresAt: session.expiresAt,
	}

	if !s.registerSession(app, session) {
		_ = s.finishSession(context.Background(), session, false)

		writeError(w, http.StatusServiceUnavailable, "storage is shutting down")

		return
	}

	writeJSON(w, http.StatusOK, response)
}

// sessionLoop expires idle sessions once a second until shutdown.
func (s *storageServer) sessionLoop() {
	defer close(s.sessionDone)

	ticker := time.NewTicker(time.Second)

	defer ticker.Stop()

	for {
		select {
		case <-s.sessionStop:
			return
		case now := <-ticker.C:
			s.expireSessions(now)
		}
	}
}

// withSession looks up a live session, renews its lease and holds its lock while fn runs.
func (s *storageServer) withSession(id, app string, fn func(*storageSession) error) error {
	now := time.Now()

	s.sessionMu.Lock()

	session := s.sessions[id]
	if session == nil || session.app != app {
		s.sessionMu.Unlock()
		return errSessionNotFound
	}

	if !now.Before(session.expiresAt) {
		delete(s.sessions, id)
		s.sessionMu.Unlock()

		_ = s.finishSession(context.Background(), session, false)

		return errSessionNotFound
	}

	session.expiresAt = now.Add(storageSessionLease)

	s.sessionMu.Unlock()
	session.mu.Lock()

	defer session.mu.Unlock()

	if session.closed {
		return errSessionClosed
	}

	return fn(session)
}

// writeSessionError maps session errors to their HTTP statuses.
func writeSessionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errSessionNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, errSessionClosed):
		writeError(w, http.StatusConflict, err.Error())
	default:
		writeStorageError(w, err)
	}
}

// closeSessionRequest commits or rolls back the session and reports which happened.
func (s *storageServer) closeSessionRequest(w http.ResponseWriter, r *http.Request, app, id string, commit bool) {
	ctx, cancel := context.WithTimeout(r.Context(), storageTimeout)

	defer cancel()

	if err := s.closeSession(ctx, id, app, commit); err != nil {
		writeSessionError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, storageSessionCloseResponse{
		Committed: commit,
		RolledBack: !commit,
	})
}

// sessionStatement runs one statement inside the session transaction and records it for the change log if it wrote anything.
func (s *storageServer) sessionStatement(ctx context.Context, id, app, requestID string, statement storageStatement, params []any, maxRows int) (storageResult, error) {
	var run storageRun

	budget := maxStorageResult

	err := s.withSession(id, app, func(session *storageSession) (err error) {
		start := len(session.collector.rows)

		run, err = executeStatement(ctx, session.tx, statement, params, maxRows, &budget, session.collector)
		if err != nil {
			session.collector.rows = session.collector.rows[:start]

			return
		}

		if !statement.Query || run.wrote() {
			session.record(statement, requestID, run)
		}

		return
	})

	return run.result, err
}

// sessionExec runs a write inside the session transaction and records it for the change log.
func (s *storageServer) sessionExec(w http.ResponseWriter, r *http.Request, app, id string) {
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

	result, err := s.sessionStatement(ctx, id, app, r.Header.Get(requestIDHeader), statement, params, maxStorageRows)
	if err != nil {
		writeSessionError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, result)
}

// sessionQuery runs a query inside the session transaction and records any rows it changes.
func (s *storageServer) sessionQuery(w http.ResponseWriter, r *http.Request, app, id string) {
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

	result, err := s.sessionStatement(ctx, id, app, r.Header.Get(requestIDHeader), statement, params, maxRows)
	if err != nil {
		writeSessionError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, result)
}
