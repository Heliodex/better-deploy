package app

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type (
	// Event is the accepted publish result. ID is the cursor to pass to GET /v1/events?since=.
	Event struct {
		ID int64 `json:"id"`
		Topic string `json:"topic"`
		Time time.Time `json:"time"`
	}

	publishPayload struct {
		Topic string `json:"topic"`
		Data any `json:"data"`
	}
)

const eventPublishPath = "/v1/publish"

// eventResult decodes the publish response and turns a non-2xx status into an error.
func eventResult(resp *http.Response) (Event, error) {
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return Event{}, fmt.Errorf("event publish returned %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}

	var event Event

	if err := json.Unmarshal(body, &event); err != nil {
		return Event{}, fmt.Errorf("decode event publish: %w", err)
	}

	return event, nil
}

// Publish sends one event to the current app's bus through the storage loopback service.
func Publish(ctx context.Context, client *http.Client, topic string, data any) (Event, error) {
	resp, err := loopbackDo(ctx, client, http.MethodPost, eventPublishPath, publishPayload{
		Topic: topic,
		Data: data,
	})
	if err != nil {
		return Event{}, err
	}

	return eventResult(resp)
}

// PublishTo sends one event to another app's bus. The target's allow_callers must name this app.
func PublishTo(ctx context.Context, client *http.Client, target, topic string, data any) (Event, error) {
	body, err := json.Marshal(publishPayload{
		Topic: topic,
		Data: data,
	})
	if err != nil {
		return Event{}, err
	}

	req, err := NewAppRequest(ctx, http.MethodPost, target, eventPublishPath, bytes.NewReader(body))
	if err != nil {
		return Event{}, err
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return Event{}, err
	}

	return eventResult(resp)
}
