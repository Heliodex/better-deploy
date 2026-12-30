package main

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/heliodex/better-deploy/wt/packages/v2/app"
	"github.com/heliodex/better-deploy/wt/packages/v2/storage"
	"github.com/heliodex/better-deploy/wt/packages/v2/wasihttp"

	"wt.example/guestbook/contract"
)

const (
	defaultLimit = 50
	maxBody = 16 << 10
	maxLimit = 100
	reactionBrain = "brain"
	reactionEyes = "eyes"
	reactionHeart = "heart"
	reactionRocket = "rocket"
)

var (
	errMessageNotFound = errors.New("message not found")
	errStorage error
	store *storage.Client
)

func handleCreateMessage(w http.ResponseWriter, r *http.Request) {
	var request contract.CreateMessageRequest
	if !app.ReadJSON(w, r, maxBody, "name", &request) {
		return
	}

	item := contract.Message{
		ID: app.NewID(),
		Name: strings.TrimSpace(request.Name),
		Body: strings.TrimSpace(request.Body),
		CreatedAt: time.Now().UTC().Format(app.TimestampFormat),
	}

	if _, err := store.Exec(r.Context(), "insert into messages (id, name, body, created_at) values (?, ?, ?, ?)", item.ID, item.Name, item.Body, item.CreatedAt); err != nil {
		app.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}

	app.WriteJSON(w, http.StatusCreated, item)
}

func handleListMessages(w http.ResponseWriter, r *http.Request) {
	limit := defaultLimit

	if value := r.URL.Query().Get("limit"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 {
			app.WriteError(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}

		limit = min(parsed, maxLimit)
	}

	rows, err := store.Query(r.Context(), `select
		m.id, m.name, m.body, m.created_at,
		coalesce(sum(case when r.reaction = 'rocket' then r.count end), 0) as rocket,
		coalesce(sum(case when r.reaction = 'heart' then r.count end), 0) as heart,
		coalesce(sum(case when r.reaction = 'eyes' then r.count end), 0) as eyes,
		coalesce(sum(case when r.reaction = 'brain' then r.count end), 0) as brain
		from messages m
		left join reactions r on r.message_id = m.id
		group by m.id
		order by m.created_at desc
		limit ?`, limit)
	if err != nil {
		app.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}

	defer rows.Close()

	out := []contract.Message{}

	for rows.Next() {
		var item contract.Message

		if err := rows.Scan(&item.ID, &item.Name, &item.Body, &item.CreatedAt, &item.Reactions.Rocket, &item.Reactions.Heart, &item.Reactions.Eyes, &item.Reactions.Brain); err != nil {
			app.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}

		out = append(out, item)
	}

	if err := rows.Err(); err != nil {
		app.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}

	app.WriteJSON(w, http.StatusOK, contract.MessagesResponse{
		Messages: out,
	})
}

func handleReact(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		app.WriteError(w, http.StatusNotFound, "message not found")
		return
	}

	var request contract.ReactMessageRequest
	if !app.ReadJSON(w, r, maxBody, "reaction", &request) {
		return
	}

	reaction := string(request.Reaction)

	var count int

	err := store.WithTx(r.Context(), func(tx *storage.Tx) error {
		var exists int64

		if err := tx.QueryRow(r.Context(), "select count(*) from messages where id = ?", id).Scan(&exists); err != nil {
			return err
		}

		if exists == 0 {
			return errMessageNotFound
		}

		if _, err := tx.Exec(r.Context(), `insert into reactions (message_id, reaction, count) values (?, ?, 1)
			on conflict(message_id, reaction) do update set count = count + 1`, id, reaction); err != nil {
			return err
		}

		return tx.QueryRow(r.Context(), "select count from reactions where message_id = ? and reaction = ?", id, reaction).Scan(&count)
	})
	if errors.Is(err, errMessageNotFound) {
		app.WriteError(w, http.StatusNotFound, "message not found")
		return
	}

	if err != nil {
		app.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}

	app.WriteJSON(w, http.StatusOK, contract.ReactResponse{
		Reaction: contract.ReactResponseReaction(reaction),
		Count: count,
	})
}

func handleStats(w http.ResponseWriter, r *http.Request) {
	var stats contract.StatsResponse

	err := store.QueryRow(r.Context(), `select
		(select count(*) from messages),
		(select coalesce(sum(count), 0) from reactions)`).Scan(&stats.Messages, &stats.Reactions)
	if err != nil {
		app.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}

	app.WriteJSON(w, http.StatusOK, stats)
}

func main() {}

func seed(ctx context.Context) error {
	return app.SeedOnce(ctx, store, "messages", func(ctx context.Context) error {
		now := time.Now().UTC()
		seeds := []struct {
			id, name, body string
			reactions map[string]int64
		}{
			{
				id: "ada",
				name: "Ada",
				body: "The component model finally makes this feel like one platform.",
				reactions: map[string]int64{reactionRocket: 3, reactionHeart: 2},
			},
			{
				id: "grace",
				name: "Grace",
				body: "Static pages, a live Go API, one .wasm. That is a very tidy stack.",
				reactions: map[string]int64{reactionRocket: 2, reactionBrain: 3},
			},
			{
				id: "linus",
				name: "Linus",
				body: "I came for the demo and stayed for the SQLite.",
				reactions: map[string]int64{reactionEyes: 1, reactionHeart: 1},
			},
			{
				id: "margaret",
				name: "Margaret",
				body: "Shipping a SvelteKit page inside a Wasm component is delightfully strange.",
				reactions: map[string]int64{reactionBrain: 2, reactionRocket: 4},
			},
		}
		statements := make([]storage.Statement, 0, 16)

		for i, seed := range seeds {
			createdAt := now.Add(-time.Duration(i*3+1) * time.Hour).Format(app.TimestampFormat)
			statements = append(statements, storage.Statement{
				SQL: "insert or ignore into messages (id, name, body, created_at) values (?, ?, ?, ?)",
				Args: []any{seed.id, seed.name, seed.body, createdAt},
			})

			for reaction, count := range seed.reactions {
				statements = append(statements, storage.Statement{
					SQL: "insert or ignore into reactions (message_id, reaction, count) values (?, ?, ?)",
					Args: []any{seed.id, reaction, count},
				})
			}
		}

		_, err := store.Batch(ctx, statements...)

		return err
	})
}

func init() {
	store, errStorage = storage.New(wasihttp.NewClient())
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/messages", handleListMessages)
	mux.HandleFunc("POST /api/messages", handleCreateMessage)
	mux.HandleFunc("POST /api/messages/{id}/react", handleReact)
	mux.HandleFunc("GET /api/stats", handleStats)
	wasihttp.Handle(app.ServeStorage(errStorage, migrate, mux).ServeHTTP)
}

func migrate(ctx context.Context) error {
	if err := store.Migrate(ctx, 1, storage.Statement{
		SQL: `create table if not exists messages (
			id text primary key,
			name text not null,
			body text not null,
			created_at text not null
		)`,
	}, storage.Statement{
		SQL: `create table if not exists reactions (
			message_id text not null,
			reaction text not null,
			count integer not null default 0,
			primary key (message_id, reaction)
		)`,
	}, storage.Statement{
		SQL: "create index if not exists messages_created_idx on messages(created_at)",
	}); err != nil {
		return err
	}

	return seed(ctx)
}
