//go:build componentizego_async

package wasihttp

import (
	"fmt"
	"net/http"
	"strings"

	witTypes "go.bytecodealliance.org/pkg/wit/types"
	types "go.bytecodealliance.org/wasi/imports/wasi_http_0_3_0_types"
	"go.bytecodealliance.org/wasi/internal/httpconv"
)

// wasiToHTTPRequest converts an incoming wasi:http Request into a
// [net/http.Request]. The wasi request resource is consumed.
func wasiToHTTPRequest(ir *types.Request) (*http.Request, error) {
	defer ir.Drop()

	method, err := methodToString(ir.GetMethod())
	if err != nil {
		return nil, err
	}

	authority := "localhost"
	if auth := ir.GetAuthority(); auth.IsSome() {
		authority = auth.Some()
	}

	pathWithQuery := "/"
	if p := ir.GetPathWithQuery(); p.IsSome() {
		pathWithQuery = p.Some()
	}

	scheme := "http"
	if s := ir.GetScheme(); s.IsSome() && s.Some().Tag() == types.Scheme_Https {
		scheme = "https"
	}

	headers := ir.GetHeaders()
	entries := headers.CopyAll()
	headers.Drop()

	acceptTx, acceptRx := unitFuture()
	stream, trailers := types.RequestConsumeBody(ir, acceptRx)
	go acceptTx.Write(witTypes.Ok[witTypes.Unit, types.ErrorCode](witTypes.Unit{}))
	body := newBodyReader(stream, trailers)

	req, err := http.NewRequest(method, fmt.Sprintf("%s://%s%s", scheme, authority, pathWithQuery), body)
	if err != nil {
		_ = body.Close()
		return nil, err
	}

	httpconv.AddEntries(req.Header, entries)
	req.Trailer = body.trailer
	req.Host = authority
	req.RequestURI = pathWithQuery

	return req, nil
}

func methodToString(m types.Method) (string, error) {
	switch m.Tag() {
	case types.Method_Connect:
		return http.MethodConnect, nil
	case types.Method_Delete:
		return http.MethodDelete, nil
	case types.Method_Get:
		return http.MethodGet, nil
	case types.Method_Head:
		return http.MethodHead, nil
	case types.Method_Options:
		return http.MethodOptions, nil
	case types.Method_Patch:
		return http.MethodPatch, nil
	case types.Method_Post:
		return http.MethodPost, nil
	case types.Method_Put:
		return http.MethodPut, nil
	case types.Method_Trace:
		return http.MethodTrace, nil
	case types.Method_Other:
		return m.Other(), fmt.Errorf("unknown http method '%s'", m.Other())
	default:
		return "", fmt.Errorf("failed to convert http method")
	}
}

func toWASIMethod(s string) types.Method {
	switch s {
	case http.MethodConnect:
		return types.MakeMethodConnect()
	case http.MethodDelete:
		return types.MakeMethodDelete()
	case http.MethodGet:
		return types.MakeMethodGet()
	case http.MethodHead:
		return types.MakeMethodHead()
	case http.MethodOptions:
		return types.MakeMethodOptions()
	case http.MethodPatch:
		return types.MakeMethodPatch()
	case http.MethodPost:
		return types.MakeMethodPost()
	case http.MethodPut:
		return types.MakeMethodPut()
	case http.MethodTrace:
		return types.MakeMethodTrace()
	default:
		return types.MakeMethodOther(s)
	}
}

func toWASIHeaders(headers http.Header) (*types.Fields, error) {
	fields := types.MakeFields()

	for key, vals := range headers {
		if result := fields.Set(key, httpconv.FieldValues(vals)); result.IsErr() {
			fields.Drop()
			return nil, fmt.Errorf("failed to set header %s to [%s]: %s",
				key, strings.Join(vals, ","), headerErrorString(result.Err()))
		}
	}

	return fields, nil
}

// unitFuture creates the future pair used as the `res` argument of
// consume-body: it signals that we accept the body unconditionally.
// FutureWriter.Write blocks until a peer reads it, which doesn't happen
// until the body is actually consumed - callers must write to the
// returned writer on their own goroutine (confirmed: writing synchronously
// right after consume-body, tried as a fix for the leak documented in
// each call site's own comment, made that leak WORSE instead of better -
// reverted). Split into a separate construction step so each call site
// can comment on why it still needs a goroutine here.
func unitFuture() (*witTypes.FutureWriter[witTypes.Result[witTypes.Unit, types.ErrorCode]], *witTypes.FutureReader[witTypes.Result[witTypes.Unit, types.ErrorCode]]) {
	return types.MakeFutureResultUnitErrorCode()
}
