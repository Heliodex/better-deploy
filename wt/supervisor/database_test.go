package main

import (
	"bytes"
	"encoding/json/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func databaseGET(t *testing.T, s *supervisor, target string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, target, nil)

	req.Header.Set("Authorization", "Bearer secret")

	rec := httptest.NewRecorder()

	s.handleApp(rec, req)

	return rec
}

func testDatabaseSupervisor(t *testing.T) (*supervisor, *storageServer) {
	t.Helper()

	storage, err := newStorageServer(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(storage.close)

	s := testSupervisor()
	s.storage = storage
	s.apps["notes"] = &app{
		name: "notes",
	}
	s.apps["empty"] = &app{
		name: "empty",
	}

	return s, storage
}

func TestDatabaseExportImportAndMaintenance(t *testing.T) {
	s, storage := testDatabaseSupervisor(t)
	token := storage.tokenFor("notes")

	createItems(t, storage, token)

	rec := databaseGET(t, s, "/apps/notes/database/export")
	if rec.Code != http.StatusOK {
		t.Fatalf("export = %d %s", rec.Code, rec.Body.String())
	}

	if rec.Body.Len() == 0 || !strings.Contains(rec.Header().Get("Content-Disposition"), "notes.db") {
		t.Fatalf("export = %d bytes, disposition %q", rec.Body.Len(), rec.Header().Get("Content-Disposition"))
	}

	exported := rec.Body.Bytes()

	insertItem(t, storage, token, "two")

	if got := storageCount(t, storage, token); got != 2 {
		t.Fatalf("count before import = %d, want 2", got)
	}

	var formBody bytes.Buffer

	form := multipart.NewWriter(&formBody)

	part, err := form.CreateFormFile("database", "notes.db")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := part.Write(exported); err != nil {
		t.Fatal(err)
	}

	if err := form.Close(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/apps/notes/database/import", &formBody)

	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", form.FormDataContentType())

	rec = httptest.NewRecorder()

	s.handleApp(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("import = %d %s", rec.Code, rec.Body.String())
	}

	if got := storageCount(t, storage, token); got != 1 {
		t.Errorf("count after import = %d, want 1", got)
	}

	doMaintenance := func(op string) (*httptest.ResponseRecorder, databaseMaintenanceResponse) {
		t.Helper()

		body := strings.NewReader(`{"op":"` + op + `"}`)
		req := httptest.NewRequest(http.MethodPost, "/apps/notes/database/maintenance", body)

		req.Header.Set("Authorization", "Bearer secret")

		rec := httptest.NewRecorder()

		s.handleApp(rec, req)

		var result databaseMaintenanceResponse

		if rec.Code == http.StatusOK {
			if err := json.UnmarshalRead(rec.Body, &result); err != nil {
				t.Fatal(err)
			}
		}

		return rec, result
	}
	rec, result := doMaintenance("integrity_check")

	if rec.Code != http.StatusOK || result.Result != "ok" {
		t.Errorf("integrity_check = %d %+v", rec.Code, result)
	}

	for _, op := range []string{"vacuum", "optimize", "checkpoint"} {
		rec, result = doMaintenance(op)

		if rec.Code != http.StatusOK || result.Op != op {
			t.Errorf("%s = %d %+v: %s", op, rec.Code, result, rec.Body.String())
		}
	}

	rec, _ = doMaintenance("shred")

	if rec.Code != http.StatusBadRequest {
		t.Errorf("unknown maintenance op = %d, want 400", rec.Code)
	}
}

func TestDatabaseOverview(t *testing.T) {
	s, storage := testDatabaseSupervisor(t)
	token := storage.tokenFor("notes")
	rec := databaseGET(t, s, "/apps/notes/database")

	if rec.Code != http.StatusOK {
		t.Fatalf("empty overview = %d %s", rec.Code, rec.Body.String())
	}

	var empty databaseOverviewResponse

	if err := json.UnmarshalRead(rec.Body, &empty); err != nil {
		t.Fatal(err)
	}

	if empty.Database || len(empty.Tables) != 0 {
		t.Errorf("empty overview = %+v", empty)
	}

	createItems(t, storage, token)

	rec = databaseGET(t, s, "/apps/notes/database")

	if rec.Code != http.StatusOK {
		t.Fatalf("overview = %d %s", rec.Code, rec.Body.String())
	}

	var overview databaseOverviewResponse

	if err := json.UnmarshalRead(rec.Body, &overview); err != nil {
		t.Fatal(err)
	}

	if !overview.Database || len(overview.Tables) != 1 || overview.Tables[0] != "items" {
		t.Errorf("overview = %+v", overview)
	}

	rec = databaseGET(t, s, "/apps/empty/database")

	if rec.Code != http.StatusOK {
		t.Fatalf("no database = %d %s", rec.Code, rec.Body.String())
	}

	var none databaseOverviewResponse

	if err := json.UnmarshalRead(rec.Body, &none); err != nil {
		t.Fatal(err)
	}

	if none.Database || len(none.Tables) != 0 {
		t.Errorf("no database overview = %+v", none)
	}
}

func TestDatabaseOverviewStats(t *testing.T) {
	s, storage := testDatabaseSupervisor(t)
	token := storage.tokenFor("notes")

	createItems(t, storage, token)
	insertItem(t, storage, token, "two")

	rec := databaseGET(t, s, "/apps/notes/database")
	if rec.Code != http.StatusOK {
		t.Fatalf("overview = %d %s", rec.Code, rec.Body.String())
	}

	var cheap databaseOverviewResponse

	if err := json.UnmarshalRead(rec.Body, &cheap); err != nil {
		t.Fatal(err)
	}

	if len(cheap.Stats) != 0 {
		t.Errorf("ordinary overview included stats: %+v", cheap.Stats)
	}

	rec = databaseGET(t, s, "/apps/notes/database?stats=1")

	if rec.Code != http.StatusOK {
		t.Fatalf("overview stats = %d %s", rec.Code, rec.Body.String())
	}

	var overview databaseOverviewResponse

	if err := json.UnmarshalRead(rec.Body, &overview); err != nil {
		t.Fatal(err)
	}

	if len(overview.Tables) != 1 || overview.Tables[0] != "items" || len(overview.Stats) != 1 {
		t.Fatalf("overview stats = %+v", overview)
	}

	if overview.Stats[0].Name != "items" || overview.Stats[0].Rows != 2 || overview.Stats[0].Bytes < 0 {
		t.Errorf("table stats = %+v", overview.Stats[0])
	}
}

func TestDatabaseRows(t *testing.T) {
	s, storage := testDatabaseSupervisor(t)
	token := storage.tokenFor("notes")

	createItems(t, storage, token)
	insertItem(t, storage, token, "two")
	insertItem(t, storage, token, "three")

	resp := storageSQL(t, storage, token, "/v1/exec", map[string]any{
		"params": []any{},
		"sql": "create table mixed (id integer primary key, text_value text, blob_value blob)",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create mixed: %d %s", resp.StatusCode, readBody(t, resp))
	}

	resp.Body.Close()

	resp = storageSQL(t, storage, token, "/v1/exec", map[string]any{
		"params": []any{"hello", map[string]string{"$b64": "AAEC"}},
		"sql": "insert into mixed (text_value, blob_value) values (?, ?)",
	})

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("insert mixed: %d %s", resp.StatusCode, readBody(t, resp))
	}

	resp.Body.Close()

	rec := databaseGET(t, s, "/apps/notes/database/rows?table=items&limit=2&offset=0")
	if rec.Code != http.StatusOK {
		t.Fatalf("rows = %d %s", rec.Code, rec.Body.String())
	}

	var page databaseRowsResponse

	if err := json.UnmarshalRead(rec.Body, &page); err != nil {
		t.Fatal(err)
	}

	if page.Table != "items" || page.Total != 3 || len(page.Rows) != 2 || !page.Truncated {
		t.Errorf("first page = %+v", page)
	}

	if len(page.Columns) != 1 || page.Columns[0] != "value" {
		t.Errorf("columns = %v", page.Columns)
	}

	rec = databaseGET(t, s, "/apps/notes/database/rows?table=items&limit=2&offset=2")

	if rec.Code != http.StatusOK {
		t.Fatalf("last page = %d %s", rec.Code, rec.Body.String())
	}

	if err := json.UnmarshalRead(rec.Body, &page); err != nil {
		t.Fatal(err)
	}

	if len(page.Rows) != 1 || page.Truncated {
		t.Errorf("last page = %+v", page)
	}

	rec = databaseGET(t, s, "/apps/notes/database/rows?table=mixed")

	if rec.Code != http.StatusOK {
		t.Fatalf("mixed = %d %s", rec.Code, rec.Body.String())
	}

	if err := json.UnmarshalRead(rec.Body, &page); err != nil {
		t.Fatal(err)
	}

	if len(page.Rows) != 1 || len(page.Rows[0]) != 3 {
		t.Fatalf("mixed rows = %+v", page.Rows)
	}

	if page.Rows[0][1] != "hello" {
		t.Errorf("text value = %#v", page.Rows[0][1])
	}

	if blob, ok := page.Rows[0][2].(map[string]any); !ok || blob["$b64"] != "AAEC" {
		t.Errorf("blob value = %#v", page.Rows[0][2])
	}
}

func TestDatabaseRowsValidation(t *testing.T) {
	s, storage := testDatabaseSupervisor(t)

	createItems(t, storage, storage.tokenFor("notes"))

	cases := []struct {
		target string
		status int
	}{
		{
			target: "/apps/notes/database/rows",
			status: http.StatusBadRequest,
		},
		{
			target: "/apps/notes/database/rows?table=missing",
			status: http.StatusNotFound,
		},
		{
			target: "/apps/notes/database/rows?table=items%22%3B%20drop%20table%20items",
			status: http.StatusNotFound,
		},
		{
			target: "/apps/notes/database/rows?table=items&limit=0",
			status: http.StatusBadRequest,
		},
		{
			target: "/apps/notes/database/rows?table=items&limit=501",
			status: http.StatusBadRequest,
		},
		{
			target: "/apps/notes/database/rows?table=items&offset=-1",
			status: http.StatusBadRequest,
		},
	}

	for _, tc := range cases {
		if rec := databaseGET(t, s, tc.target); rec.Code != tc.status {
			t.Errorf("%s = %d %s, want %d", tc.target, rec.Code, rec.Body.String(), tc.status)
		}
	}
}
