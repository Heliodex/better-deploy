package app

import (
	"encoding/json/v2"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestJSONErrorField(t *testing.T) {
	cases := map[string]string{
		`field Name length: must be <= 40`: "name",
		`field URL pattern match: must match ^https?`: "url",
		`field body pattern match: must match \S`: "body",
		`json: cannot unmarshal number into Go struct field X.body of type string`: "fallback",
	}

	for message, want := range cases {
		if got := jsonErrorField(message, "fallback"); got != want {
			t.Errorf("jsonErrorField(%q) = %q, want %q", message, got, want)
		}
	}
}

func TestReadJSON(t *testing.T) {
	rec := httptest.NewRecorder()

	var out struct {
		Text string `json:"text"`
	}
	if ok := ReadJSON(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"text":"hi"}`)), 1<<10, "text", &out); !ok || out.Text != "hi" {
		t.Fatalf("ok = %v, text = %q", ok, out.Text)
	}
}

func TestReadJSONRejectsMalformed(t *testing.T) {
	rec := httptest.NewRecorder()

	var out struct{}
	if ReadJSON(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{`)), 1<<10, "text", &out) {
		t.Fatal("malformed JSON was accepted")
	}

	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rec.Code)
	}

	var body ErrorResponse

	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}

	if body.Code != "invalid" || body.Field != "text" || body.Error == "" {
		t.Errorf("body = %+v", body)
	}
}

func TestWriteJSONEncoding(t *testing.T) {
	w := httptest.NewRecorder()

	WriteJSON(w, http.StatusOK, map[string]string{"text": "bad \xff byte"})

	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "bad \ufffd byte") {
		t.Errorf("invalid UTF-8: status = %d, body = %q", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()

	WriteJSON(w, http.StatusOK, math.NaN())

	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), `"code":"internal"`) {
		t.Errorf("unencodable: status = %d, body = %q", w.Code, w.Body.String())
	}
}
