package app

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

const (
	storageTokenEnv = "WT_STORAGE_TOKEN"
	storageURLEnv = "WT_STORAGE_URL"
)

// loopbackDo sends one authenticated request to the supervisor's storage loopback service, with body as JSON unless it is nil. The caller closes the response body.
func loopbackDo(ctx context.Context, client *http.Client, method, path string, body any) (*http.Response, error) {
	base := strings.TrimSuffix(os.Getenv(storageURLEnv), "/")
	token := os.Getenv(storageTokenEnv)

	if base == "" || token == "" {
		return nil, fmt.Errorf("%s and %s are not set", storageURLEnv, storageTokenEnv)
	}

	var reader io.Reader

	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}

		reader = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, base+path, reader)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", "Bearer "+token)

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	return client.Do(req)
}
