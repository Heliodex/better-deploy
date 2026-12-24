package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDBFlagsAfterStatement(t *testing.T) {
	var body string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		body = string(data)
		_, _ = w.Write([]byte(`{"columns":["id"],"rows":[]}`))
	}))

	defer server.Close()

	for _, action := range []string{"exec", "query"} {
		if err := runDB([]string{"demo", action, "select ?", "--params", "[9007199254740993]", testHostFlag, server.URL}); err != nil {
			t.Fatal(err)
		}

		if !strings.Contains(body, `"params":[9007199254740993]`) || !strings.Contains(body, `"sql":"select ?"`) {
			t.Errorf("%s body = %s, want the statement and params apart", action, body)
		}
	}
}

func TestDBQueryPrintsExactValues(t *testing.T) {
	const want string = "a\n9007199254740993\t1.5\ttext\tNULL\ttrue\t{\"$b64\":\"AA==\"}\n"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"columns":["a"],"rows":[[9007199254740993,1.5,"text",null,true,{"$b64":"AA=="}]]}`))
	}))

	defer server.Close()

	if out := captureStdout(t, func() {
		if err := runDB([]string{"demo", "query", "select 1", testHostFlag, server.URL}); err != nil {
			t.Error(err)
		}
	}); out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
}
