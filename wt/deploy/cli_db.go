package main

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

type storageQueryResponse struct {
	Columns []string `json:"columns"`
	Rows [][]jsontext.Value `json:"rows"`
	RowsAffected int64 `json:"rows_affected"`
	LastInsertID int64 `json:"last_insert_id"`
	Truncated bool `json:"truncated"`
}

// formatDBValue renders one JSON cell. Only strings are decoded, so a large integer keeps every digit.
func formatDBValue(value jsontext.Value) string {
	switch value.Kind() {
	case jsontext.KindNull:
		return "NULL"
	case jsontext.KindString:
		var text string

		if err := json.Unmarshal(value, &text); err == nil {
			return text
		}
	}

	return string(value)
}

// dbRequest parses the statement and flags of one db action and returns the response body.
func dbRequest(cfg clientOptions, name, action string, args []string) ([]byte, error) {
	flags := newFlagSet("db " + action)
	statement := flags.String("sql", "", "SQL statement to run")
	paramsJSON := flags.String("params", "", "JSON array of bound parameters")

	var maxRows int

	if action == "query" {
		flags.IntVar(&maxRows, "max-rows", 0, "maximum rows to return (server default applies when 0)")
	}

	words, err := parseInterspersed(flags, args)
	if err != nil {
		return nil, err
	}

	payload := map[string]any{"sql": firstNonEmpty(strings.TrimSpace(*statement), strings.Join(words, " "))}
	if payload["sql"] == "" {
		return nil, fmt.Errorf("usage: wt db <app> %s <sql> [flags]", action)
	}

	if strings.TrimSpace(*paramsJSON) != "" {
		var params []jsontext.Value

		if err := json.Unmarshal([]byte(*paramsJSON), &params); err != nil {
			return nil, fmt.Errorf("parse --params: %w", err)
		}

		payload["params"] = params
	}

	if maxRows > 0 {
		payload["max_rows"] = maxRows
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	status, _, body, err := apiDo(cfg, http.MethodPost, "/apps/"+name+"/database/"+action, bytes.NewReader(data), "application/json")
	if err != nil {
		return nil, err
	}

	return body, checkAPI(status, body)
}

// printDBRows prints a query result as tab-separated columns.
func printDBRows(result storageQueryResponse) {
	if len(result.Columns) == 0 && len(result.Rows) == 0 {
		fmt.Println("(no rows)")
		return
	}

	fmt.Println(strings.Join(result.Columns, "\t"))

	for _, row := range result.Rows {
		cells := make([]string, 0, len(row))

		for _, value := range row {
			cells = append(cells, formatDBValue(value))
		}

		fmt.Println(strings.Join(cells, "\t"))
	}

	if result.Truncated {
		fmt.Println("(truncated)")
	}
}

// runDB runs one statement on an app's remote database, read-only for query and writing for exec.
func runDB(args []string) error {
	cfg, rest, err := clientFlags(args, true)
	if err != nil {
		return err
	}

	if len(rest) < 2 {
		return errors.New("usage: wt db <app> <query|exec>")
	}

	name, action := rest[0], rest[1]
	if action != "query" && action != "exec" {
		return fmt.Errorf("unknown db action %q", action)
	}

	body, err := dbRequest(cfg, name, action, rest[2:])
	if err != nil {
		return err
	}

	var result storageQueryResponse

	if err := json.Unmarshal(body, &result); cfg.jsonOut || err != nil {
		printBody(body)
		return nil
	}

	if action == "query" {
		printDBRows(result)
		return nil
	}

	fmt.Printf("rows_affected=%d last_insert_id=%d\n", result.RowsAffected, result.LastInsertID)

	return nil
}
