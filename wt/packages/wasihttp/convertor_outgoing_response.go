//go:build wasip1

package wasihttp

import (
	"context"
	"fmt"
	"io"
	"net/http"

	wit "go.bytecodealliance.org/pkg/wit/types"

	wasi "github.com/heliodex/better-deploy/wt/packages/v2/binding/imports/wasi_http_0_3_0_types"
)

type responseWriter struct {
	// channel to which the response will be sent
	channel chan wit.Result[*wasi.Response, wasi.ErrorCode]
	// stream to which the response body is being written
	stream *wit.StreamWriter[uint8]
	// future which resolves to an error if there is a problem delivering the response body
	streamResult *wit.FutureReader[wit.Result[wit.Unit, wasi.ErrorCode]]
	// headers to send
	headers http.Header
	// status code to send
	statusCode int
	// cancel stops the handler's request context when the client goes away.
	cancel context.CancelFunc
}

var (
	// Assert that `responseWriter` implements the required interface.
	_ http.ResponseWriter = &responseWriter{}
	_ http.Flusher = &responseWriter{}
)

func (w *responseWriter) Header() http.Header {
	return w.headers
}

func newHTTPResponseWriter(cancel context.CancelFunc) *responseWriter {
	return &responseWriter{
		channel: make(chan wit.Result[*wasi.Response, wasi.ErrorCode]),
		headers: http.Header{},
		statusCode: 200,
		cancel: cancel,
	}
}

func (w *responseWriter) WriteHeader(statusCode int) {
	w.statusCode = statusCode
}

// send starts the response by handing its headers and body stream to the caller. Only the first call has an effect.
func (w *responseWriter) send() error {
	if w.channel == nil {
		return nil
	}

	fields, err := toWasiHeaders(w.headers)
	if err != nil {
		return err
	}

	channel := w.channel
	w.channel = nil
	tx, rx := wasi.MakeStreamU8()
	w.stream = tx
	response, send := wasi.ResponseNew(
		fields,
		wit.Some(rx),
		trailersFuture(), // Trailers are not supported yet.
	)
	w.streamResult = send

	response.SetStatusCode(uint16(w.statusCode)) //nolint:gosec // HTTP status codes fit in uint16.

	channel <- wit.Ok[*wasi.Response, wasi.ErrorCode](response)

	return nil
}

// Flush starts the response before the handler writes a body.
func (w *responseWriter) Flush() {
	_ = w.send()
}

// stop cancels the request context once, so handlers see a disconnected client.
func (w *responseWriter) stop() {
	if w.cancel != nil {
		w.cancel()

		w.cancel = nil
	}
}

// close cancels the request context and drops the body stream.
func (w *responseWriter) close() {
	w.stop()

	if w.stream != nil {
		w.stream.Drop()
	}

	if w.streamResult != nil {
		w.streamResult.Drop()
	}
}

// takeError consumes the body stream result and reports a transport error once writing has finished.
func (w *responseWriter) takeError() error {
	if w.streamResult != nil {
		streamResult := w.streamResult.Read()
		w.streamResult = nil

		if streamResult.IsErr() {
			return fmt.Errorf("failed to read from HTTP body stream: %s", errorString(streamResult.Err()))
		}
	}

	return nil
}

// Write sends all of buf, or stops the request and reports an error once the client has gone away.
func (w *responseWriter) Write(buf []byte) (int, error) {
	if err := w.send(); err != nil {
		return 0, err
	}

	count := int(w.stream.WriteAll(buf))
	if count == len(buf) {
		return count, nil
	}

	w.stop()

	if err := w.takeError(); err != nil {
		return count, err
	}

	return count, io.ErrClosedPipe
}
