package main

import (
	"net/http"
	"strings"
	"time"

	wasihttp "github.com/heliodex/better-deploy/wt/packages/v2/wasihttp"
	"wt.example/gowasm/shared"
)

// api holds the typed remote functions under /api/.
var api = http.NewServeMux()

// greet answers a Greet request, using a default name when the request leaves it blank.
func greet(req shared.GreetRequest) shared.Greeting {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "stranger"
	}

	return shared.Greeting{
		Message: "Hello, " + name + ", from Go running as wasm on the server",
		Name: name,
		ServedAt: time.Now().UTC().Format(time.RFC3339),
	}
}

// route answers the health probe and sends everything else to the typed API.
func route(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		w.WriteHeader(http.StatusNoContent)

		return
	}

	api.ServeHTTP(w, r)
}

func init() {
	shared.GreetFunc.Callback = greet
	HandleRemoteFunc(api, shared.GreetFunc)

	wasihttp.Handle(route)
}

// main is required to build, but the component's entry point is the exported wasi:http handler.
func main() {}
