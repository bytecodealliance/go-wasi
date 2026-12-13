//go:build componentizego_async

// Package p3server registers wasihttp's WasiHandle against the
// wasi:http/handler@0.3.0 export, for components that serve incoming
// requests (wasihttp.Handle / wasihttp.HandleFunc).
//
// This is a separate package from wasihttp itself so that a component
// that only ever makes outbound requests (wasihttp.DefaultClient /
// DefaultTransport) never links in a wasi:http/handler implementation.
// wasi:http/client's async Send still requires the component's own WIT
// world to declare that export (nothing calls it, but the host import
// requires it), and a client-only component's own generated bindings
// already provide an implementation to satisfy that — which collides at
// link time with the one this package registers. Blank-import this
// package only from a component that actually serves requests:
//
//	import _ "go.bytecodealliance.org/wasi/wasihttp/p3server"
package p3server

import (
	handler "go.bytecodealliance.org/wasi/exports/bytecodealliance_wasi_wasip3_0_1_0/export_wasi_http_0_3_0_handler"
	_ "go.bytecodealliance.org/wasi/exports/bytecodealliance_wasi_wasip3_0_1_0/wit_exports"
	"go.bytecodealliance.org/wasi/wasihttp"
)

func init() {
	handler.Exports.Handle = wasihttp.WasiHandle
}
