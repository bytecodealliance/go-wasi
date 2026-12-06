//go:build componentizego_async

package wasihttp

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	witTypes "go.bytecodealliance.org/pkg/wit/types"
	client "go.bytecodealliance.org/wasi/imports/wasi_http_0_3_0_client"
	types "go.bytecodealliance.org/wasi/imports/wasi_http_0_3_0_types"
	"go.bytecodealliance.org/wasi/internal/httpconv"
)

// Transport implements [http.RoundTripper] for [wasi:http].
//
// [wasi:http]: https://github.com/WebAssembly/wasi-http/tree/v0.3.0
type Transport struct {
	ConnectTimeout time.Duration
}

var _ http.RoundTripper = (*Transport)(nil)

// DefaultTransport is the default implementation of [Transport] and is used by [DefaultClient].
// It is configured to use the same timeout value as [net/http.DefaultTransport].
var DefaultTransport = &Transport{
	ConnectTimeout: 30 * time.Second,
}

// DefaultClient is the default [net/http.Client] that uses [DefaultTransport] to adapt [net/http] to [wasi:http].
//
// [wasi:http]: https://github.com/WebAssembly/wasi-http/tree/v0.3.0
var DefaultClient = &http.Client{Transport: DefaultTransport}

func (t *Transport) requestOptions() witTypes.Option[*types.RequestOptions] {
	if t.ConnectTimeout <= 0 {
		return witTypes.None[*types.RequestOptions]()
	}
	options := types.MakeRequestOptions()
	// Both time.Duration and wasi:clocks duration are nanosecond counts.
	options.SetConnectTimeout(witTypes.Some(uint64(t.ConnectTimeout)))
	return witTypes.Some(options)
}

// RoundTrip implements the [net/http.RoundTripper] interface.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	request, pendingTrailersTx, err := t.toWASIRequest(req)
	if err != nil {
		return nil, err
	}

	result := client.Send(request)

	// Bodyless requests have nothing that legitimately needs to run
	// concurrently with Send - write the trailers now, sequentially, on
	// this same goroutine. See toWASIRequest's doc for why this matters:
	// doing it concurrently (the previous implementation's unconditional
	// `go writeTrailers(...)`) raced Send's own async host call.
	if pendingTrailersTx != nil {
		writeTrailers(pendingTrailersTx, req.Trailer)
	}

	if result.IsErr() {
		return nil, fmt.Errorf("error sending request: %s", errorCodeString(result.Err()))
	}

	response := result.Ok()
	status := int(response.GetStatusCode())

	headerResource := response.GetHeaders()
	entries := headerResource.CopyAll()
	headerResource.Drop()

	acceptTx, acceptRx := unitFuture()
	stream, trailers := types.ResponseConsumeBody(response, acceptRx)
	go acceptTx.Write(witTypes.Ok[witTypes.Unit, types.ErrorCode](witTypes.Unit{}))
	body := newBodyReader(stream, trailers)

	resp := &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Request:    req,
		Header:     http.Header{},
		Body:       body,
		Trailer:    body.trailer,
	}
	httpconv.AddEntries(resp.Header, entries)

	return resp, nil
}

// toWASIRequest converts an outbound [net/http.Request] into a wasi:http
// Request. When the request has a body, it's streamed from a goroutine
// (followed by the request trailers), so the caller can send the request
// before the body has been fully produced - this concurrency is load-bearing:
// Send needs to make progress while the body is fed in from Go.
//
// A bodyless request has no such need, so its trailers (there's rarely
// anything in req.Trailer at all, but the future must still be resolved
// either way) are NOT written here - the returned FutureWriter is handed
// back to RoundTrip to write synchronously, after Send returns. Writing it
// concurrently (via its own goroutine, as this used to do unconditionally)
// raced Send's own async host call into the same component instance -
// wasi:http@0.3.0's async-lowered imports don't support two overlapping
// calls initiated from different goroutines within one task reliably on
// today's componentize-go/wit-bindgen-go toolchain, surfacing as
// intermittent-to-persistent "cannot enter component instance" wasm traps
// under real load. Deferring the write until after Send has fully
// returned - rather than writing it eagerly before Send is even called -
// avoids that: trying the latter instead caused a different, worse
// failure (pollable-disposed errors cascading through the whole host),
// suggesting the host expects a bodyless request's trailers to resolve no
// earlier than once the request itself is already underway.
func (t *Transport) toWASIRequest(req *http.Request) (*types.Request, *witTypes.FutureWriter[witTypes.Result[witTypes.Option[*types.Fields], types.ErrorCode]], error) {
	headers, err := toWASIHeaders(req.Header)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to convert outgoing headers: %w", err)
	}

	trailersTx, trailersRx := types.MakeFutureResultOptionFieldsErrorCode()

	var pendingTrailersTx *witTypes.FutureWriter[witTypes.Result[witTypes.Option[*types.Fields], types.ErrorCode]]
	body := witTypes.None[*witTypes.StreamReader[uint8]]()
	if req.Body == nil {
		pendingTrailersTx = trailersTx
	} else {
		tx, rx := types.MakeStreamU8()
		body = witTypes.Some(rx)
		go func() {
			// For client requests, the Transport is responsible for closing the body.
			defer func() { _ = req.Body.Close() }()
			defer writeTrailers(trailersTx, req.Trailer)
			defer tx.Drop()

			buf := make([]uint8, 16*1024)
			for !tx.ReaderDropped() {
				n, err := req.Body.Read(buf)
				if n > 0 {
					tx.WriteAll(buf[:n])
				}
				if err != nil {
					if err != io.EOF {
						fmt.Fprintf(os.Stderr, "error reading request body: %v\n", err)
					}
					return
				}
			}
		}()
	}

	request, sent := types.RequestNew(headers, body, trailersRx, t.requestOptions())
	// TODO(#wasihttp3): surface body-delivery errors instead of dropping them.
	sent.Drop()

	request.SetMethod(toWASIMethod(req.Method))

	authority := req.Host
	if authority == "" {
		authority = req.URL.Host
	}
	request.SetAuthority(witTypes.Some(authority))
	request.SetPathWithQuery(witTypes.Some(req.URL.RequestURI()))

	switch req.URL.Scheme {
	case "http":
		request.SetScheme(witTypes.Some(types.MakeSchemeHttp()))
	case "https":
		request.SetScheme(witTypes.Some(types.MakeSchemeHttps()))
	default:
		request.SetScheme(witTypes.Some(types.MakeSchemeOther(req.URL.Scheme)))
	}

	return request, pendingTrailersTx, nil
}

// writeTrailers resolves an outbound request's trailers future once the body
// (if any) has been fully written.
func writeTrailers(
	tx *witTypes.FutureWriter[witTypes.Result[witTypes.Option[*types.Fields], types.ErrorCode]],
	trailer http.Header,
) {
	defer tx.Drop()

	if len(trailer) == 0 {
		tx.Write(witTypes.Ok[witTypes.Option[*types.Fields], types.ErrorCode](witTypes.None[*types.Fields]()))
		return
	}

	fields, err := toWASIHeaders(trailer)
	if err != nil {
		tx.Write(witTypes.Err[witTypes.Option[*types.Fields]](
			types.MakeErrorCodeInternalError(witTypes.Some(fmt.Sprintf("cannot send trailers: %v", err))),
		))
		return
	}
	tx.Write(witTypes.Ok[witTypes.Option[*types.Fields], types.ErrorCode](witTypes.Some(fields)))
}
