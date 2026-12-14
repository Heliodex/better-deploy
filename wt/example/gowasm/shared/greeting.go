// Package shared holds the wire types that the gowasm backend and its Go wasm frontend both use.
package shared

type (
	// Greeting is the JSON body returned by GET /api/greet.
	Greeting struct {
		Message string `json:"message"`
		Name string `json:"name"`
		ServedAt string `json:"servedAt"`
	}
)

const (
	// GreetPath is the API route the frontend calls.
	GreetPath = "/api/greet"

	// MaxNameLength is the longest name, in characters, the API accepts.
	MaxNameLength = 40
)
