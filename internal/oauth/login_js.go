//go:build js

package oauth

import (
	"context"
	"net/http"
	"strings"

	"github.com/laevitas/cli/internal/browser"
)

// LoginBrowser initiates the browser PKCE redirect flow via the Web Terminal bridge.
// Because top-level navigation hands control to /oauth/authorize and returns to
// /oauth/callback, callers in browser mode should invoke browser.StartOAuthLogin
// directly; this wrapper delegates to it for completeness.
func LoginBrowser(ctx context.Context, opts BrowserLoginOptions) (*Token, error) {
	canonical, err := CanonicalOrigin(opts.Origin)
	if err != nil {
		return nil, err
	}
	negotiatedScope, err := browser.StartOAuthLogin(ctx, canonical)
	if err != nil {
		return nil, &AuthError{
			CodeStr:    ErrCodeOAuthError,
			StatusCode: http.StatusBadGateway,
			Message:    SanitizeTerminalText(err.Error()),
			Suggestion: "Run `laevitas login` in the browser terminal to retry.",
		}
	}
	if strings.TrimSpace(negotiatedScope) == "" {
		negotiatedScope = BrowserScope
	}
	return &Token{
		Origin:   canonical,
		ClientID: BrowserClientID,
		Scope:    negotiatedScope,
	}, nil
}

// LoginDevice is unavailable in the WebAssembly browser runtime because the
// browser terminal signs in directly via PKCE.
func LoginDevice(_ context.Context, _ DeviceLoginOptions) (*Token, error) {
	return nil, &AuthError{
		CodeStr:    ErrCodeOAuthError,
		StatusCode: http.StatusNotImplemented,
		Message:    "OAuth device-code login is unavailable in the browser terminal.",
		Suggestion: "Run `laevitas login` directly in your browser, or install the native CLI from https://cli.laevitas.ch for `--device`.",
	}
}
