package main

import (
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

// runDBExec runs one write SQL statement on an app's remote database.
func runDBExec(cfg clientOptions, name string, args []string) error {
	flags := newFlagSet("db exec")
	sqlText := flags.String("sql", "", "SQL statement to run")
	paramsJSON := flags.String("params", "", "JSON array of bound parameters")

	words, err := parseInterspersed(flags, args)
	if err != nil {
		return err
	}

	statement := strings.TrimSpace(*sqlText)
	if statement == "" {
		statement = strings.Join(words, " ")
	}

	if statement == "" {
		return errors.New("usage: wt db <app> exec <sql> [--params '[]']")
	}

	payload := map[string]any{"sql": statement}

	if strings.TrimSpace(*paramsJSON) != "" {
		var params []jsontext.Value

		if err := json.Unmarshal([]byte(*paramsJSON), &params); err != nil {
			return fmt.Errorf("parse --params: %w", err)
		}

		payload["params"] = params
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	status, _, body, err := apiDo(cfg, http.MethodPost, "/apps/"+name+"/database/exec", strings.NewReader(string(data)), "application/json")
	if err != nil {
		return err
	}

	if err := checkAPI(status, body); err != nil {
		return err
	}

	if cfg.jsonOut {
		printBody(body)
		return nil
	}

	var result storageQueryResponse

	if err := json.Unmarshal(body, &result); err != nil {
		printBody(body)
		return nil
	}

	fmt.Printf("rows_affected=%d last_insert_id=%d\n", result.RowsAffected, result.LastInsertID)

	return nil
}

// runDBQuery runs one read-only SQL statement on an app's remote database.
func runDBQuery(cfg clientOptions, name string, args []string) error {
	flags := newFlagSet("db query")
	sqlText := flags.String("sql", "", "SQL statement to run")
	paramsJSON := flags.String("params", "", "JSON array of bound parameters")
	maxRows := flags.Int("max-rows", 0, "maximum rows to return (server default applies when 0)")

	words, err := parseInterspersed(flags, args)
	if err != nil {
		return err
	}

	statement := strings.TrimSpace(*sqlText)
	if statement == "" {
		statement = strings.Join(words, " ")
	}

	if statement == "" {
		return errors.New("usage: wt db <app> query <sql> [--params '[]'] [--max-rows N]")
	}

	payload := map[string]any{"sql": statement}

	if strings.TrimSpace(*paramsJSON) != "" {
		var params []jsontext.Value

		if err := json.Unmarshal([]byte(*paramsJSON), &params); err != nil {
			return fmt.Errorf("parse --params: %w", err)
		}

		payload["params"] = params
	}

	if *maxRows > 0 {
		payload["max_rows"] = *maxRows
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	status, _, body, err := apiDo(cfg, http.MethodPost, "/apps/"+name+"/database/query", strings.NewReader(string(data)), "application/json")
	if err != nil {
		return err
	}

	if err := checkAPI(status, body); err != nil {
		return err
	}

	if cfg.jsonOut {
		printBody(body)
		return nil
	}

	var result storageQueryResponse

	if err := json.Unmarshal(body, &result); err != nil {
		printBody(body)
		return nil
	}

	if len(result.Columns) == 0 && len(result.Rows) == 0 {
		fmt.Println("(no rows)")
		return nil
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

	return nil
}

// runDB dispatches wt db <app> <query|exec>.
func runDB(args []string) error {
	cfg, rest, err := clientFlags(args, true)
	if err != nil {
		return err
	}

	if len(rest) < 2 {
		return errors.New("usage: wt db <app> <query|exec>")
	}

	name, action, actionArgs := rest[0], rest[1], rest[2:]

	switch action {
	case "query":
		return runDBQuery(cfg, name, actionArgs)
	case "exec":
		return runDBExec(cfg, name, actionArgs)
	}

	return fmt.Errorf("unknown db action %q", action)
}
