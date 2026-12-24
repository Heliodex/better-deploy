package main

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"time"
)

// storageRun is one executed statement with the range of rows it changed in the collector.
type storageRun struct {
	result storageResult
	affected int64
	start, end, omitted int
}

// decodeStorageStatements validates SQL and parameters for a bounded statement list.
func decodeStorageStatements(statements []storageStatement, requireOne bool) ([][]any, error) {
	if requireOne && len(statements) == 0 {
		return nil, fmt.Errorf("%w: at least one statement is required", errStorageInvalid)
	}

	if len(statements) > maxStorageStatements {
		return nil, fmt.Errorf("%w: at most %d statements are allowed", errStorageInvalid, maxStorageStatements)
	}

	params := make([][]any, len(statements))

	for i, statement := range statements {
		if err := validateStorageSQL(statement.SQL); err != nil {
			return nil, fmt.Errorf("statement %d: %w", i+1, err)
		}

		decoded, err := decodeStorageParams(statement.Params)
		if err != nil {
			return nil, fmt.Errorf("statement %d: %w", i+1, err)
		}

		params[i] = decoded
	}

	return params, nil
}

// change turns the run into a change-log entry. It must run after the collector has resolved its columns.
func (run storageRun) change(statement storageStatement, requestID string, collector *rowChangeCollector) storageChange {
	return storageChange{
		Time: time.Now().UTC(),
		RequestID: requestID,
		SQL: statement.SQL,
		Params: statement.Params,
		RowsAffected: run.affected,
		Rows: collector.rows[run.start:run.end],
		RowsTruncated: run.omitted > 0,
	}
}

// wrote reports whether the statement changed any rows.
func (run storageRun) wrote() bool {
	return run.end > run.start || run.omitted > 0
}

// executeStatement runs one statement inside the transaction and records the rows it changed. Statements that share a response share its budget.
func executeStatement(ctx context.Context, tx *sql.Tx, statement storageStatement, params []any, maxRows int, budget *int, collector *rowChangeCollector) (storageRun, error) {
	run := storageRun{
		start: len(collector.rows),
	}
	omitted := collector.omitted

	if !statement.Query {
		res, err := tx.ExecContext(ctx, statement.SQL, params...)
		if err != nil {
			return storageRun{}, err
		}

		run.result.RowsAffected, _ = res.RowsAffected()
		run.result.LastInsertID, _ = res.LastInsertId()
		run.affected = run.result.RowsAffected
		run.end = len(collector.rows)
		run.omitted = collector.omitted - omitted

		return run, nil
	}

	rows, err := tx.QueryContext(ctx, statement.SQL, params...)
	if err != nil {
		return storageRun{}, err
	}

	run.result, err = readStorageRows(rows, maxRows, budget)
	closeErr := rows.Close() //nolint:sqlclosecheck // Rows are closed explicitly so the close error can be returned.

	if err != nil {
		return storageRun{}, err
	}

	if closeErr != nil {
		return storageRun{}, closeErr
	}

	run.end = len(collector.rows)
	run.omitted = collector.omitted - omitted

	if !run.wrote() {
		return run, nil
	}

	return run, tx.QueryRowContext(ctx, "select changes()").Scan(&run.affected)
}

// writeTransaction runs fn in one transaction under the app's write authoriser and commits it. The returned collector has its columns resolved.
func (s *storageServer) writeTransaction(ctx context.Context, app string, fn func(*sql.Tx, *rowChangeCollector) error) (*rowChangeCollector, error) {
	var collector *rowChangeCollector

	err := s.withWriteConn(ctx, app, func(conn *sql.Conn, changes *rowChangeCollector) error {
		collector = changes

		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}

		defer func() {
			_ = tx.Rollback()
		}()

		unregister, err := requireStorageAuthoriser(conn, false)
		if err != nil {
			return err
		}

		defer func() {
			_ = unregister()
		}()

		if err := fn(tx, changes); err != nil {
			return err
		}

		if err := unregister(); err != nil {
			return err
		}

		return tx.Commit()
	})

	return collector, err
}

// executeSingle runs and logs one write request in its own transaction.
func (s *storageServer) executeSingle(ctx context.Context, app, requestID string, statement storageStatement, params []any, maxRows int) (storageRun, error) {
	var run storageRun

	budget := maxStorageResult

	collector, err := s.writeTransaction(ctx, app, func(tx *sql.Tx, changes *rowChangeCollector) (err error) {
		run, err = executeStatement(ctx, tx, statement, params, maxRows, &budget, changes)

		return
	})
	if err != nil {
		return storageRun{}, err
	}

	s.logChanges(app, []storageChange{run.change(statement, requestID, collector)})

	return run, nil
}

// executeTransaction runs every statement in one transaction and returns the per-statement results and change-log entries.
func (s *storageServer) executeTransaction(ctx context.Context, app, requestID string, statements []storageStatement, params [][]any) ([]storageResult, []storageChange, error) {
	runs := make([]storageRun, len(statements))
	budget := maxStorageResult

	collector, err := s.writeTransaction(ctx, app, func(tx *sql.Tx, changes *rowChangeCollector) (err error) {
		for i, statement := range statements {
			budget = maxStorageResult
			runs[i], err = executeStatement(ctx, tx, statement, params[i], maxStorageRows, &budget, changes)
			if err != nil {
				return fmt.Errorf("statement %d: %w", i+1, err)
			}
		}

		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	results := make([]storageResult, len(runs))
	changes := []storageChange{}

	for i, run := range runs {
		results[i] = run.result

		// A plain read has nothing to log, but INSERT ... RETURNING and the like do.
		if statements[i].Query && !run.wrote() {
			continue
		}

		changes = append(changes, run.change(statements[i], requestID, collector))
	}

	return results, changes, nil
}

// validateStorageStatements writes the validation error and reports whether the statements are usable.
func validateStorageStatements(w http.ResponseWriter, statements []storageStatement, requireOne bool) ([][]any, bool) {
	params, err := decodeStorageStatements(statements, requireOne)
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}

	return params, true
}

// readTransactionRequest parses and validates one batch request.
func readTransactionRequest(w http.ResponseWriter, r *http.Request) (storageStatementsRequest, [][]any, bool) {
	var req storageStatementsRequest
	if !readStorageJSON(w, r, &req) {
		return req, nil, false
	}

	params, ok := validateStorageStatements(w, req.Statements, true)

	return req, params, ok
}

// transaction runs statements in one SQLite transaction and can return rows from reads as well as write counts.
func (s *storageServer) transaction(w http.ResponseWriter, r *http.Request, app string) {
	req, params, ok := readTransactionRequest(w, r)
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
