//go:build js && wasm

// Command web is the browser half of the gowasm example. Build it with GOOS=js GOARCH=wasm into static/app.wasm.
package main

import (
	"fmt"
	"syscall/js"
	"unicode/utf8"

	"wt.example/gowasm/shared"
)

// setText replaces the text content of the element with the given id.
func setText(doc js.Value, id, text string) {
	doc.Call("getElementById", id).Set("textContent", text)
}

// ask sends the name through the typed Greet function and shows the decoded greeting.
func ask(doc js.Value, name string) {
	setText(doc, "reply", "Asking the server...")

	greeting, err := Invoke(shared.GreetFunc, shared.GreetRequest{
		Name: name,
	})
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

	// The character count and validation run in the browser on every keystroke, with no network call.
	input.Call("addEventListener", "input", js.FuncOf(func(_ js.Value, _ []js.Value) any {
		req := shared.GreetRequest{
			Name: input.Get("value").String(),
		}

		if err := req.Validate(); err != nil {
			setText(doc, "count", err.Error())
			return nil
		}

		count := utf8.RuneCountInString(req.Name)

		setText(doc, "count", fmt.Sprintf("%d of %d characters, checked by the shared Validate in the browser", count, shared.MaxNameLength))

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
