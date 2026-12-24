package wasihttp

import (
	"context"
	"io"
	"net/http"
)

// RequestID returns the request identifier set by the host or an empty string.
func RequestID(r *http.Request) string {
	return r.Header.Get(HeaderRequestID)
}

// Get issues a GET request to the specified URL through [Send].
func Get(url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}

	return Send(req)
}

// Post issues a POST request to the specified URL through [Send] with the given content type and body.
func Post(url, contentType string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, body)
	if err != nil {
		return nil, err
	}

	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	return Send(req)
}
