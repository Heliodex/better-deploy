//go:build wasip1

package wasihttp

import (
	"fmt"
	"io"

	wit "go.bytecodealliance.org/pkg/wit/types"

	wasi "github.com/heliodex/better-deploy/wt/packages/v2/binding/imports/wasi_http_0_3_0_types"
)

type bodyReader struct {
	stream *wit.StreamReader[uint8]
	trailers *wit.FutureReader[wit.Result[wit.Option[*wasi.Fields], wasi.ErrorCode]]
}

var (
	// Assert `bodyReader` implements the required interfaces.
	_ io.Reader = &bodyReader{}
	_ io.ReadCloser = &bodyReader{}
)

func (r *bodyReader) Close() error {
	if r.stream != nil {
		r.stream.Drop()
	}

	if r.trailers != nil {
		r.trailers.Drop()
	}

	return nil
}

// takeError consumes the trailers future and returns its error, or io.EOF when the body ended cleanly.
func (r *bodyReader) takeError() error {
	if r.trailers != nil {
		trailers := r.trailers.Read()
		r.trailers = nil

		if trailers.IsErr() {
			return fmt.Errorf("failed to read from HTTP body stream: %s", errorString(trailers.Err()))
		}
	}

	return io.EOF
}

func (r *bodyReader) Read(p []byte) (n int, err error) {
	if r.stream.WriterDropped() {
		return 0, r.takeError()
	}

	count := r.stream.Read(p)
	if count == 0 && r.stream.WriterDropped() {
		return 0, r.takeError()
	}

	return int(count), nil
}

// newReader creates an io.Reader from the input stream.
func newReader(stream *wit.StreamReader[uint8], trailers *wit.FutureReader[wit.Result[wit.Option[*wasi.Fields], wasi.ErrorCode]]) *bodyReader {
	return &bodyReader{
		stream: stream,
		trailers: trailers,
	}
}
