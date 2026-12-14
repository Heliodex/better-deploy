//go:build js && wasm

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"syscall/js"

	"wt.example/gowasm/shared"
)

// Invoke calls a shared remote function on the page's own origin. It validates the argument before sending it and the response after decoding it, the same checks the server runs.
func Invoke[ReqType, ResType shared.Data](f shared.RemoteFunc[ReqType, ResType], arg ReqType) (res ResType, err error) { //nolint:ireturn // The result is the caller's concrete response type, chosen by the type parameter.
	if err = arg.Validate(); err != nil {
		return res, fmt.Errorf("invalid argument: %w", err)
	}

	body, err := json.Marshal(arg)
	if err != nil {
		return res, fmt.Errorf("encode request: %w", err)
	}

	origin := js.Global().Get("location").Get("origin").String()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, origin+"/api/"+f.Name, bytes.NewReader(body))
	if err != nil {
		return res, fmt.Errorf("build request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")

	hres, err := http.DefaultClient.Do(req)
	if err != nil {
		return res, fmt.Errorf("send request: %w", err)
	}

	defer hres.Body.Close()

	if hres.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(hres.Body, 512))

		return res, fmt.Errorf("server returned %s: %s", hres.Status, strings.TrimSpace(string(msg)))
	}

	if err = json.NewDecoder(hres.Body).Decode(&res); err != nil {
		return res, fmt.Errorf("decode response: %w", err)
	}

	if err = res.Validate(); err != nil {
		return res, fmt.Errorf("invalid response: %w", err)
	}

	return res, nil
}
