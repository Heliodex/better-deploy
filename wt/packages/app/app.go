// Package app holds the small HTTP and storage helpers shared by the example apps.
package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// ErrorResponse is the standard JSON error body. Error stays the human-readable message; Code is stable for clients and Field names a request field when one applies.
type ErrorResponse struct {
	Error string `json:"error"`
	Code string `json:"code"`
	Field string `json:"field,omitempty"`
}

const (
	// HealthPath is the reserved readiness path the supervisor probes.
	HealthPath = "/healthz"

	// MigratePath is the reserved endpoint the supervisor calls before it probes health.
	// It runs the same migration as the first request, so a slow schema change does not race the supervisor's startup timeout or probe timeout.
	MigratePath = "/_wt/migrate"

	// TimestampFormat is the fixed-width UTC layout used for stored and served times. Text ordering then matches chronological ordering.
	TimestampFormat = "2006-01-02T15:04:05.000000000Z07:00"
)

// ErrorCode maps an HTTP status to the stable code clients can branch on.
func ErrorCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case http.StatusConflict:
		return "conflict"
	case http.StatusPreconditionFailed:
		return "precondition_failed"
	case http.StatusRequestEntityTooLarge:
		return "too_large"
	case http.StatusUnsupportedMediaType:
		return "unsupported_media_type"
	case http.StatusUnprocessableEntity:
		return "invalid"
	case http.StatusTooManyRequests:
		return "rate_limited"
	case http.StatusInternalServerError:
		return "internal"
	case http.StatusNotImplemented:
		return "not_implemented"
	case http.StatusBadGateway:
		return "bad_gateway"
	case http.StatusServiceUnavailable:
		return "unavailable"
	case http.StatusGatewayTimeout:
		return "timeout"
	}

	switch {
	case status >= 500:
		return "internal"
	case status >= 400:
		return "invalid"
	}

	return "error"
}

// NewID returns a short random identifier for a stored row.
func NewID() string {
	var b [8]byte

	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 10)
	}

	return hex.EncodeToString(b[:])
}

// ServeStorage runs next behind the storage service. It answers 503 while the storage client is unavailable, and 500 until the migration succeeds; a failed migration is retried on the next request, a successful one runs only once.
func ServeStorage(storeErr error, migrate func(context.Context) error, next http.Handler) http.Handler {
	var (
		mu sync.Mutex
		ready bool
	)

	ensureReady := func(ctx context.Context) error {
		mu.Lock()

		defer mu.Unlock()

		if ready {
			return nil
		}

		// A probe or migrate request may disconnect while the schema change is running.
		// Keep the context values but not its cancellation, and let the storage service enforce its own migration timeout.
		if err := migrate(context.WithoutCancel(ctx)); err != nil {
			return err
		}

		ready = true

		return nil
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if storeErr != nil {
			http.Error(w, "storage unavailable: "+storeErr.Error(), http.StatusServiceUnavailable)
			return
		}

		if r.URL.Path == MigratePath {
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", "POST")
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)

				return
			}

			if err := ensureReady(r.Context()); err != nil {
				http.Error(w, "storage schema: "+err.Error(), http.StatusInternalServerError)
				return
			}

			w.WriteHeader(http.StatusNoContent)

			return
		}

		if err := ensureReady(r.Context()); err != nil {
			http.Error(w, "storage schema: "+err.Error(), http.StatusInternalServerError)
			return
		}

		// The supervisor readiness probe answers after migrations have run, so it never reports ready against an unmigrated store.
		if r.URL.Path == HealthPath && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// WriteJSON writes value as JSON with the given status. Invalid UTF-8 is replaced, and a value that cannot be encoded becomes a 500.
func WriteJSON(w http.ResponseWriter, status int, value any) {
	data, err := json.Marshal(value, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		log.Printf("encode response: %v", err)

		status = http.StatusInternalServerError
		data = []byte(`{"error":"internal error","code":"` + ErrorCode(status) + `"}`)
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)

	_, _ = w.Write(append(data, '\n'))
}

// WriteErrorCode writes the standard error body with an explicit stable code.
func WriteErrorCode(w http.ResponseWriter, status int, code, message string) {
	if code == "" {
		code = ErrorCode(status)
	}

	WriteJSON(w, status, ErrorResponse{
		Error: message,
		Code: code,
	})
}

// WriteError writes {"error": message, "code": statusCode} with the given status.
func WriteError(w http.ResponseWriter, status int, message string) {
	WriteErrorCode(w, status, "", message)
}

// WriteErrorField writes the standard error body and names the request field that failed.
func WriteErrorField(w http.ResponseWriter, status int, code, field, message string) {
	if code == "" {
		code = ErrorCode(status)
	}

	WriteJSON(w, status, ErrorResponse{
		Error: message,
		Code: code,
		Field: field,
	})
}
