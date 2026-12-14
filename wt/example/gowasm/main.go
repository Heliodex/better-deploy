package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/heliodex/better-deploy/wt/packages/v2/app"
	wasihttp "github.com/heliodex/better-deploy/wt/packages/v2/wasihttp"
	"wt.example/gowasm/shared"
)

// greet builds the greeting for a name, using a default when the name is blank.
func greet(name string) shared.Greeting {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "stranger"
	}

	return shared.Greeting{
		Message: "Hello, " + name + ", from Go running as wasm on the server",
		Name: name,
		ServedAt: time.Now().UTC().Format(time.RFC3339),
	}
}

// serveGreeting answers GET /api/greet with a JSON greeting for the name query parameter.
func serveGreeting(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if utf8.RuneCountInString(name) > shared.MaxNameLength {
		app.WriteError(w, http.StatusBadRequest, "name is too long")

		return
	}

	body, err := json.Marshal(greet(name))
	if err != nil {
		app.WriteError(w, http.StatusInternalServerError, "encode greeting")

		return
	}

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// route answers the health probe and the greeting API, and returns 404 for everything else.
func route(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/healthz":
		w.WriteHeader(http.StatusNoContent)
	case r.URL.Path == shared.GreetPath && r.Method == http.MethodGet:
		serveGreeting(w, r)
	default:
		app.WriteError(w, http.StatusNotFound, "not found")
	}
}

func init() {
	wasihttp.Handle(route)
}

// main is required to build, but the component's entry point is the exported wasi:http handler.
func main() {}
