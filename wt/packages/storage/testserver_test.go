//go:build !wasip1

package storage

import (
	"errors"
	"net/http"
	"testing"
)

func TestTestServer(t *testing.T) {
	server, err := NewTestServer()
	if err != nil {
		t.Fatal(err)
	}

	defer server.Close()

	client := server.NewClient(server.Client())
	ctx := t.Context()

	if err := client.Migrate(ctx, 1, Statement{
		SQL: `create table notes (id text primary key, text text not null, created_at text not null)`,
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := client.Exec(ctx, `insert into notes (id, text, created_at) values (?, ?, ?)`, "one", "hello", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}

	var id, text string

	if err := client.QueryRow(ctx, `select id, text from notes where id = ?`, "one").Scan(&id, &text); err != nil {
		t.Fatal(err)
	}

	if id != "one" || text != "hello" {
		t.Errorf("row = %q %q", id, text)
	}

	_, err = client.Exec(ctx, `insert into notes (id, text, created_at) values (?, ?, ?)`, "one", "duplicate", "2026-01-01T00:00:00Z")

	var storageErr *Error
	if !errors.As(err, &storageErr) || storageErr.Status != http.StatusConflict || storageErr.Code != "constraint" {
		t.Errorf("duplicate error = %#v", err)
	}

	if err := client.WithTx(ctx, func(tx *Tx) error {
		_, err := tx.Exec(ctx, `insert into notes (id, text, created_at) values (?, ?, ?)`, "two", "world", "2026-01-02T00:00:00Z")

		return err
	}); err != nil {
		t.Fatal(err)
	}

	var count int

	if err := client.QueryRow(ctx, `select count(*) from notes`).Scan(&count); err != nil {
		t.Fatal(err)
	}

	if count != 2 {
		t.Errorf("count = %d, want 2", count)
	}
}

func TestTestServerRequiresToken(t *testing.T) {
	server, err := NewTestServer()
	if err != nil {
		t.Fatal(err)
	}

	defer server.Close()

	client := server.NewClient(server.Client())
	client.token = "wrong"

	if _, err := client.Exec(t.Context(), `select 1`); err == nil {
		t.Error("wrong token was accepted")
	}
}

func TestTestServerReportsConstraints(t *testing.T) {
	server, err := NewTestServer()
	if err != nil {
		t.Fatal(err)
	}

	defer server.Close()

	client := server.NewClient(server.Client())

	if _, err := client.Batch(t.Context(), Statement{
		SQL: `create table parents (id integer primary key)`,
	}, Statement{
		SQL: `create table children (parent integer references parents(id), name text not null unique, age integer check (age > 0))`,
	}, Statement{
		SQL: `insert into parents (id) values (1)`,
	}, Statement{
		SQL: `insert into children (parent, name, age) values (1, 'one', 1)`,
	}); err != nil {
		t.Fatal(err)
	}

	for constraint, statement := range map[string]string{
		"CHECK": `insert into children (parent, name, age) values (1, 'two', 0)`,
		"FOREIGN KEY": `insert into children (parent, name, age) values (9, 'two', 1)`,
		"NOT NULL": `insert into children (parent, name, age) values (1, null, 1)`,
		"PRIMARY KEY": `insert into parents (id) values (1)`,
		"UNIQUE": `insert into children (parent, name, age) values (1, 'one', 1)`,
	} {
		_, err := client.Exec(t.Context(), statement)

		storageErr, ok := errors.AsType[*Error](err)
		if !ok || storageErr.Status != http.StatusConflict || storageErr.Code != "constraint" || storageErr.Constraint != constraint || storageErr.SQLiteCode == 0 {
			t.Errorf("%s violation = %#v", constraint, err)
		}
	}
}

func TestTestServerQueryRejectsWrites(t *testing.T) {
	server, err := NewTestServer()
	if err != nil {
		t.Fatal(err)
	}

	defer server.Close()

	client := server.NewClient(server.Client())

	if _, err := client.Exec(t.Context(), `create table notes (id integer primary key)`); err != nil {
		t.Fatal(err)
	}

	_, err = client.Query(t.Context(), `insert into notes (id) values (1) returning id`)

	storageErr, ok := errors.AsType[*Error](err)
	if !ok || storageErr.Status != http.StatusForbidden || storageErr.Code != "denied" {
		t.Errorf("write through query = %#v", err)
	}

	if _, err := client.WriteReturning(t.Context(), `insert into notes (id) values (1) returning id`); err != nil {
		t.Errorf("write after a rejected query: %v", err)
	}
}

func TestTestServerKeepsLargeIntegers(t *testing.T) {
	server, err := NewTestServer()
	if err != nil {
		t.Fatal(err)
	}

	defer server.Close()

	const want int64 = 1<<53 + 1

	var got int64

	if err := server.NewClient(server.Client()).QueryRow(t.Context(), `select ?`, want).Scan(&got); err != nil {
		t.Fatal(err)
	}

	if got != want {
		t.Errorf("integer = %d, want %d", got, want)
	}
}
