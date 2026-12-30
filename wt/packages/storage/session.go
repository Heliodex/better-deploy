package storage

import (
	"context"
	"errors"
	"time"
)

// Tx is a storage session pinned to one connection and one open SQLite transaction.
type Tx struct {
	client *Client
	id string
	expiresAt time.Time
	done bool
}

var errTxDone = errors.New("storage: transaction is closed")

// Commit writes the session's changes and releases its connection.
func (t *Tx) Commit(ctx context.Context) error {
	if t.done {
		return errTxDone
	}

	var resp sessionCloseResponse

	if err := t.client.post(ctx, "/v1/sessions/"+t.id+"/commit", struct{}{}, &resp); err != nil {
		return err
	}

	t.done = true

	return nil
}

// Exec runs one statement inside the session and returns its write counts.
func (t *Tx) Exec(ctx context.Context, query string, args ...any) (Result, error) {
	if t.done {
		return Result{}, errTxDone
	}

	var resp response

	if err := t.client.post(ctx, "/v1/sessions/"+t.id+"/exec", request{
		SQL: query,
		Params: encodeParams(args),
	}, &resp); err != nil {
		return Result{}, err
	}

	return Result{
		RowsAffected: resp.RowsAffected,
		LastInsertID: resp.LastInsertID,
	}, nil
}

// ExpiresAt is when the server will roll back an idle session.
func (t *Tx) ExpiresAt() time.Time {
	return t.expiresAt
}

// BeginTx opens a transaction session. Call Commit or Rollback, or use WithTx to run a callback and commit it.
func (c *Client) BeginTx(ctx context.Context) (*Tx, error) {
	var resp sessionResponse

	if err := c.post(ctx, "/v1/sessions", struct{}{}, &resp); err != nil {
		return nil, err
	}

	if resp.ID == "" {
		return nil, errors.New("storage: session response has no id")
	}

	return &Tx{
		client: c,
		id: resp.ID,
		expiresAt: resp.ExpiresAt,
	}, nil
}

// Query runs one statement inside the session and returns its rows.
func (t *Tx) Query(ctx context.Context, query string, args ...any) (*Rows, error) {
	if t.done {
		return nil, errTxDone
	}

	var resp response

	if err := t.client.post(ctx, "/v1/sessions/"+t.id+"/query", request{
		SQL: query,
		Params: encodeParams(args),
	}, &resp); err != nil {
		return nil, err
	}

	rows, err := decodeResponseRows(resp)
	if err != nil {
		return nil, err
	}

	return &Rows{
		Columns: resp.Columns,
		Truncated: resp.Truncated,
		rows: rows,
	}, nil
}

// QueryRow runs a query expected to return at most one row.
func (t *Tx) QueryRow(ctx context.Context, query string, args ...any) *Row {
	rows, err := t.Query(ctx, query, args...)
	if err != nil {
		return &Row{
			rows: &Rows{
				err: err,
			},
		}
	}

	return &Row{
		rows: rows,
	}
}

// Rollback discards the session's changes and releases its connection.
func (t *Tx) Rollback(ctx context.Context) error {
	if t.done {
		return nil
	}

	t.done = true

	var resp sessionCloseResponse

	return t.client.post(ctx, "/v1/sessions/"+t.id+"/rollback", struct{}{}, &resp)
}

// WithTx runs fn in one storage session and commits if it returns nil. A returned error rolls the transaction back.
func (c *Client) WithTx(ctx context.Context, fn func(*Tx) error) (err error) {
	tx, err := c.BeginTx(ctx)
	if err != nil {
		return err
	}

	defer func() {
		if !tx.done {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()

	if err := fn(tx); err != nil {
		return err
	}

	return tx.Commit(ctx)
}
