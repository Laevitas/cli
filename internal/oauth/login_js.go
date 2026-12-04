//go:build js

package oauth

import (
	"context"
	"net/http"
)

// LoginBrowser is unavailable in the WebAssembly browser runtime.
func LoginBrowser(_ context.Context, _ BrowserLoginOptions) (*Token, error) {
	return nil, &AuthError{
		CodeStr:    ErrCodeOAuthError,
		StatusCode: http.StatusNotImplemented,
		Message:    "OAuth browser login is unavailable in the browser WebAssembly build.",
		Suggestion: "Install the native CLI from https://cli.laevitas.ch to use `laevitas login`.",
	}
}

// LoginDevice is unavailable in the WebAssembly browser runtime.
func LoginDevice(_ context.Context, _ DeviceLoginOptions) (*Token, error) {
	return nil, &AuthError{
		CodeStr:    ErrCodeOAuthError,
		StatusCode: http.StatusNotImplemented,
		Message:    "OAuth device login is unavailable in the browser WebAssembly build.",
		Suggestion: "Install the native CLI from https://cli.laevitas.ch to use `laevitas login --device`.",
	}
}
