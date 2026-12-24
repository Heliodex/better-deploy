//go:build !wasip1

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/heliodex/better-deploy/wt/packages/v2/storage"
)

func TestNoteSizeLimit(t *testing.T) {
	server, err := storage.NewTestServer()
	if err != nil {
		t.Fatal(err)
	}

	defer server.Close()

	store = server.NewClient(server.Client())

	if err := migrate(t.Context()); err != nil {
		t.Fatal(err)
	}

	for body, want := range map[string]int{
		strings.Repeat("a", maxNoteBody): http.StatusCreated,
		strings.Repeat("a", maxNoteBody+1): http.StatusRequestEntityTooLarge,
		"a" + strings.Repeat("é", maxNoteBody/2): http.StatusRequestEntityTooLarge,
	} {
		recorder := httptest.NewRecorder()

		handle(recorder, httptest.NewRequest(http.MethodPost, "/notes", strings.NewReader(body)))

		if recorder.Code != want {
			t.Errorf("%d byte note = %d, want %d: %s", len(body), recorder.Code, want, recorder.Body.String())
		}
	}
}
