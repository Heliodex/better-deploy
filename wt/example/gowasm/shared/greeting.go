// Package shared holds the wire types that the gowasm backend and its Go wasm frontend both use.
package shared

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

type (
	// GreetRequest is the body of POST /api/Greet. A blank name is allowed, and the server then uses a default.
	GreetRequest struct {
		Name string `json:"name"`
	}

	// Greeting is the JSON response from POST /api/Greet.
	Greeting struct {
		Message string `json:"message"`
		Name string `json:"name"`
		ServedAt string `json:"servedAt"`
	}
)

// MaxNameLength is the longest name, in characters, the API accepts.
const MaxNameLength = 40

// GreetFunc is the typed Greet API. The server sets its Callback, and the browser calls it through Invoke.
var GreetFunc = RemoteFunc[GreetRequest, Greeting]{
	Name: "Greet",
}

// Validate rejects names longer than MaxNameLength characters.
func (r GreetRequest) Validate() error {
	if n := utf8.RuneCountInString(r.Name); n > MaxNameLength {
		return fmt.Errorf("name is %d characters, the limit is %d", n, MaxNameLength)
	}

	return nil
}

// Validate rejects a greeting with no message.
func (g Greeting) Validate() error {
	if g.Message == "" {
		return errors.New("message is empty")
	}

	return nil
}
