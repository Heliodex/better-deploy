//go:build js && wasm

// Command web is the browser half of the gowasm example. Build it with GOOS=js GOARCH=wasm into static/app.wasm.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"syscall/js"
	"unicode/utf8"

	"wt.example/gowasm/shared"
)

// setText replaces the text content of the element with the given id.
func setText(doc js.Value, id, text string) {
	doc.Call("getElementById", id).Set("textContent", text)
}

// fetchGreeting calls the greeting API on the page's own origin. net/http on js/wasm uses the browser's fetch.
func fetchGreeting(name string) (shared.Greeting, error) {
	var greeting shared.Greeting

	origin := js.Global().Get("location").Get("origin").String()
	endpoint := origin + shared.GreetPath + "?" + url.Values{"name": {name}}.Encode()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, endpoint, nil)
	if err != nil {
		return greeting, fmt.Errorf("build request: %w", err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return greeting, fmt.Errorf("send request: %w", err)
	}

	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))

		return greeting, fmt.Errorf("server returned %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}

	err = json.NewDecoder(resp.Body).Decode(&greeting)
	if err != nil {
		return greeting, fmt.Errorf("decode greeting: %w", err)
	}

	return greeting, nil
}

// ask sends the name to the server and shows the decoded greeting.
func ask(doc js.Value, name string) {
	setText(doc, "reply", "Asking the server...")

	greeting, err := fetchGreeting(name)
	if err != nil {
		setText(doc, "reply", "Request failed: "+err.Error())

		return
	}

	setText(doc, "reply", fmt.Sprintf("%s (served at %s)", greeting.Message, greeting.ServedAt))
}

func main() {
	doc := js.Global().Get("document")
	input := doc.Call("getElementById", "name")
	button := doc.Call("getElementById", "ask")

	// The character count is computed in the browser on every keystroke, with no network call.
	input.Call("addEventListener", "input", js.FuncOf(func(_ js.Value, _ []js.Value) any {
		count := utf8.RuneCountInString(input.Get("value").String())
		setText(doc, "count", fmt.Sprintf("%d of %d characters, counted by Go in the browser", count, shared.MaxNameLength))

		return nil
	}))

	button.Call("addEventListener", "click", js.FuncOf(func(_ js.Value, _ []js.Value) any {
		go ask(doc, input.Get("value").String())

		return nil
	}))

	button.Set("disabled", false)
	setText(doc, "count", "Go runtime ready. Type a name.")

	// Keep the program alive so the event callbacks stay registered.
	select {}
}
