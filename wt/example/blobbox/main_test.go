//go:build !wasip1

package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/heliodex/better-deploy/wt/packages/v2/storage"
)

func TestBlobAppListsFiles(t *testing.T) {
	server, err := storage.NewTestServer()
	if err != nil {
		t.Fatal(err)
	}

	defer server.Close()

	client := server.NewClient(server.Client())
	application := newBlobApp(client, server.Client())

	if err := application.migrate(context.Background()); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()

	application.handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/files", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("list files = %d: %s", rec.Code, rec.Body.String())
	}

	var body filesResponse

	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}

	if len(body.Files) != 0 {
		t.Errorf("files = %+v, want none", body.Files)
	}
}

// signedRequest builds a request carrying the supervisor's identity headers for a user whose ID is also their name.
func signedRequest(secret, user, method, path, body string) *http.Request {
	mac := hmac.New(sha256.New, []byte(secret))

	mac.Write([]byte(user + "\n\n" + user + "\n"))

	r := httptest.NewRequest(method, path, strings.NewReader(body))

	r.Header.Set("X-WT-User-Id", user)
	r.Header.Set("X-WT-User-Name", user)
	r.Header.Set("X-WT-User-Signature", hex.EncodeToString(mac.Sum(nil)))

	return r
}

func TestDeleteKeepsBlobOfOtherFiles(t *testing.T) {
	const identitySecret = "identity"

	server, err := storage.NewTestServer()
	if err != nil {
		t.Fatal(err)
	}

	defer server.Close()

	var deleted []string

	blobs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deleted = append(deleted, r.Method+" "+r.URL.Path)

		w.WriteHeader(http.StatusNoContent)
	}))

	defer blobs.Close()

	t.Setenv("WT_BLOB_SECRET", strings.Repeat("0", 64))
	t.Setenv("WT_IDENTITY_SECRET", identitySecret)
	t.Setenv("WT_STORAGE_TOKEN", "token")
	t.Setenv("WT_STORAGE_URL", blobs.URL)

	application := newBlobApp(server.NewClient(server.Client()), blobs.Client())

	if err := application.migrate(t.Context()); err != nil {
		t.Fatal(err)
	}

	handler := application.handler()
	digest := strings.Repeat("ab", 32)
	create := func(user string) string {
		rec := httptest.NewRecorder()

		handler.ServeHTTP(rec, signedRequest(identitySecret, user, http.MethodPost, "/api/files", `{"name":"same.txt","digest":"`+digest+`","contentType":"text/plain","size":3}`))

		var file fileRecord

		if err := json.Unmarshal(rec.Body.Bytes(), &file); err != nil || rec.Code != http.StatusCreated {
			t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
		}

		return file.ID
	}
	remove := func(user, id string) {
		rec := httptest.NewRecorder()

		handler.ServeHTTP(rec, signedRequest(identitySecret, user, http.MethodDelete, "/api/files/"+id, ""))

		if rec.Code != http.StatusNoContent {
			t.Fatalf("delete = %d: %s", rec.Code, rec.Body.String())
		}
	}
	alice, bob := create("alice"), create("bob")

	remove("bob", bob)

	if len(deleted) != 0 {
		t.Errorf("deleting one of two files removed the shared blob: %v", deleted)
	}

	remove("alice", alice)

	if want := []string{"DELETE /v1/blobs/" + digest}; !slices.Equal(deleted, want) {
		t.Errorf("blob deletes = %v, want %v", deleted, want)
	}
}
