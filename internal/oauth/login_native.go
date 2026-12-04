//go:build !js

package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	minDeviceInterval     = 1 * time.Second
	maxDeviceInterval     = 60 * time.Second
	defaultDeviceInterval = 5 * time.Second
	minDeviceExpiry       = 30 * time.Second
	maxDeviceExpiry       = 30 * time.Minute
	defaultDeviceExpiry   = 10 * time.Minute
)

func clampDeviceTiming(intervalSec, expiresInSec int) (time.Duration, time.Duration) {
	var interval time.Duration
	if intervalSec <= 0 {
		interval = defaultDeviceInterval
	} else {
		interval = time.Duration(intervalSec) * time.Second
		if interval < minDeviceInterval {
			interval = minDeviceInterval
		} else if interval > maxDeviceInterval {
			interval = maxDeviceInterval
		}
	}

	var expiry time.Duration
	if expiresInSec <= 0 {
		expiry = defaultDeviceExpiry
	} else {
		expiry = time.Duration(expiresInSec) * time.Second
		if expiry < minDeviceExpiry {
			expiry = minDeviceExpiry
		} else if expiry > maxDeviceExpiry {
			expiry = maxDeviceExpiry
		}
	}

	return interval, expiry
}

const callbackSuccessHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Laevitas CLI — Signed In</title>
<style>body{font-family:system-ui,-apple-system,sans-serif;max-width:480px;margin:12vh auto;padding:0 20px;color:#111}h1{font-size:1.3rem}p{color:#444;line-height:1.5}</style>
</head><body><h1>Signed in to Laevitas CLI</h1><p>Authorization succeeded. You can close this window and return to your terminal.</p></body></html>`

const callbackErrorHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Laevitas CLI — Authorization Failed</title>
<style>body{font-family:system-ui,-apple-system,sans-serif;max-width:480px;margin:12vh auto;padding:0 20px;color:#111}h1{font-size:1.3rem;color:#b00020}p{color:#444;line-height:1.5}</style>
</head><body><h1>Authorization could not be completed</h1><p>Please return to your terminal for details.</p></body></html>`

func setCallbackSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

// LoginBrowser executes the RFC 8252 / RFC 7636 Authorization Code + PKCE S256
// flow using an ephemeral 127.0.0.1 loopback listener, exchanges the code for
// tokens, fetches /oauth/userinfo, and saves the 0600 per-origin token file.
func LoginBrowser(ctx context.Context, opts BrowserLoginOptions) (*Token, error) {
	canonical, err := CanonicalOrigin(opts.Origin)
	if err != nil {
		return nil, err
	}
	clientID := strings.TrimSpace(opts.ClientID)
	if clientID == "" {
		clientID = DefaultClientID
	}
	scope := strings.TrimSpace(opts.Scope)
	if scope == "" {
		scope = DefaultScope
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultBrowserLoginTimeout
	}

	meta, err := Discover(ctx, canonical, opts.HTTPClient)
	if err != nil {
		return nil, err
	}
	if err := ValidateEndpointForOrigin(meta.AuthorizationEndpoint, canonical); err != nil {
		return nil, err
	}

	pkce, err := GeneratePKCE()
	if err != nil {
		return nil, err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("starting loopback callback listener: %w", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.Port == 0 {
		_ = ln.Close()
		return nil, errors.New("could not determine loopback callback port")
	}
	redirectURI := fmt.Sprintf("http://127.0.0.1:%d/callback", tcpAddr.Port)
	if err := ValidateLoopbackRedirectURI(redirectURI); err != nil {
		_ = ln.Close()
		return nil, err
	}

	type callbackResult struct {
		code string
		err  error
	}
	resultCh := make(chan callbackResult, 1)
	var once sync.Once
	deliver := func(res callbackResult) {
		once.Do(func() {
			resultCh <- res
		})
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		setCallbackSecurityHeaders(w)
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		gotState := q.Get("state")
		if !ValidateState(pkce.State, gotState) {
			// Ignore unsolicited, stale-tab, or mismatched-state callbacks without
			// aborting the active login listener waiting for the real browser redirect.
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("Invalid OAuth state"))
			return
		}
		if errCode := SanitizeTerminalText(q.Get("error")); errCode != "" {
			desc := SanitizeTerminalText(q.Get("error_description"))
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(callbackErrorHTML))
			codeStr := ErrCodeOAuthError
			if errCode == "access_denied" {
				codeStr = ErrCodeAccessDenied
			}
			msg := fmt.Sprintf("Authorization failed (%s).", errCode)
			if desc != "" {
				msg = fmt.Sprintf("Authorization failed (%s): %s", errCode, desc)
			}
			deliver(callbackResult{err: &AuthError{
				CodeStr:    codeStr,
				StatusCode: http.StatusUnauthorized,
				Message:    msg,
				Suggestion: "Run `laevitas login` to try again.",
			}})
			return
		}
		code := strings.TrimSpace(q.Get("code"))
		if code == "" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(callbackErrorHTML))
			deliver(callbackResult{err: &AuthError{
				CodeStr:    ErrCodeOAuthError,
				StatusCode: http.StatusBadRequest,
				Message:    "OAuth callback did not include an authorization code.",
				Suggestion: "Run `laevitas login` to try again.",
			}})
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(callbackSuccessHTML))
		deliver(callbackResult{code: code})
	})

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	authURL, err := buildAuthorizeURL(meta.AuthorizationEndpoint, clientID, redirectURI, scope, pkce)
	if err != nil {
		return nil, err
	}

	if opts.OnAuthorizeURL != nil {
		opts.OnAuthorizeURL(authURL)
	}
	if !opts.NoBrowser {
		opener := opts.OpenBrowser
		if opener == nil {
			opener = openBrowser
		}
		// Browser launch is best-effort; URL is already printed for manual copy/open.
		_ = opener(authURL)
	}

	waitCtx, cancelWait := context.WithTimeout(ctx, timeout)
	defer cancelWait()

	var code string
	select {
	case res := <-resultCh:
		if res.err != nil {
			return nil, res.err
		}
		code = res.code
	case <-waitCtx.Done():
		if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
			return nil, &AuthError{
				CodeStr:    ErrCodeAuthExpired,
				StatusCode: http.StatusRequestTimeout,
				Message:    "Timed out waiting for browser authorization callback.",
				Suggestion: "Run `laevitas login` again, or use `laevitas login --device`.",
			}
		}
		return nil, waitCtx.Err()
	}

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
		"code_verifier": {pkce.Verifier},
	}

	status, body, err := postFormJSON(ctx, meta.TokenEndpoint, canonical, form, opts.HTTPClient)
	if err != nil {
		return nil, err
	}
	tr, parseErr := parseTokenResponse(status, body)
	if status < 200 || status >= 300 || (tr != nil && tr.Error != "") {
		detail := fmt.Sprintf("HTTP %d", status)
		if tr != nil && SanitizeTerminalText(tr.ErrorDescription) != "" {
			detail = SanitizeTerminalText(tr.ErrorDescription)
		} else if tr != nil && SanitizeTerminalText(tr.Error) != "" {
			detail = SanitizeTerminalText(tr.Error)
		}
		return nil, &AuthError{
			CodeStr:    ErrCodeOAuthError,
			StatusCode: status,
			Message:    fmt.Sprintf("Token exchange failed (%s).", detail),
			Suggestion: "Run `laevitas login` to try again.",
		}
	}
	if parseErr != nil || tr == nil || strings.TrimSpace(tr.AccessToken) == "" {
		return nil, &AuthError{
			CodeStr:    ErrCodeOAuthError,
			StatusCode: status,
			Message:    "Token exchange response did not include an access token.",
		}
	}

	return finalizeLoginToken(ctx, canonical, clientID, scope, tr, opts.HTTPClient)
}

// deviceDashboardOrigins maps a canonical Laevitas OAuth API origin to the
// single matching Laevitas web dashboard origin allowed for device verification_uri.
var deviceDashboardOrigins = map[string]string{
	"https://apiv2.laevitas.ch": "https://app.laevitas.ch",
	"https://apiv2.devitas.ch":  "https://app.devitas.ch",
}

const deviceVerificationPath = "/oauth/device"

// ValidateDeviceVerificationURI validates the RFC 8628 verification_uri returned
// by the device authorization endpoint.
//
// It allows either the canonical OAuth origin itself (backwards compatibility
// and loopback unit tests) or the exact matching Laevitas dashboard origin
// (https://app.laevitas.ch for https://apiv2.laevitas.ch, or
// https://app.devitas.ch for https://apiv2.devitas.ch) strictly at path
// /oauth/device with no query parameters.
//
// It strictly rejects cross-environment mismatches, arbitrary third-party hosts,
// non-HTTPS non-loopback URLs, embedded credentials, fragments, and any
// user_code query parameter.
func ValidateDeviceVerificationURI(rawURI, canonicalOAuthOrigin string) error {
	canonical, err := CanonicalOrigin(canonicalOAuthOrigin)
	if err != nil {
		return err
	}
	trimmed := strings.TrimSpace(rawURI)
	if trimmed == "" {
		return fmt.Errorf("invalid device verification_uri %q", rawURI)
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.Opaque != "" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("invalid device verification_uri %q", rawURI)
	}
	if u.RawQuery != "" {
		q, parseErr := url.ParseQuery(u.RawQuery)
		if parseErr != nil {
			return fmt.Errorf("invalid query in device verification_uri %q", rawURI)
		}
		for k := range q {
			if strings.EqualFold(k, "user_code") {
				return fmt.Errorf("device verification_uri %q must not contain a user_code query parameter", rawURI)
			}
		}
	}

	uriOrigin, err := CanonicalOrigin(u.Scheme + "://" + u.Host)
	if err != nil {
		return fmt.Errorf("invalid device verification_uri %q: %w", rawURI, err)
	}

	if uriOrigin == canonical {
		return nil
	}

	if allowedDashboard, ok := deviceDashboardOrigins[canonical]; ok && uriOrigin == allowedDashboard {
		if u.Path != deviceVerificationPath || u.EscapedPath() != deviceVerificationPath {
			return fmt.Errorf("dashboard device verification_uri %q must use path %q", rawURI, deviceVerificationPath)
		}
		if u.RawQuery != "" {
			return fmt.Errorf("dashboard device verification_uri %q must not contain query parameters", rawURI)
		}
		return nil
	}

	return fmt.Errorf("device verification_uri %q origin %q is not allowed for OAuth origin %q", rawURI, uriOrigin, canonical)
}

// LoginDevice executes the RFC 8628 OAuth 2.0 Device Authorization Grant flow
// for headless, SSH, or CI environments without a local browser.
func LoginDevice(ctx context.Context, opts DeviceLoginOptions) (*Token, error) {
	canonical, err := CanonicalOrigin(opts.Origin)
	if err != nil {
		return nil, err
	}
	clientID := strings.TrimSpace(opts.ClientID)
	if clientID == "" {
		clientID = DefaultClientID
	}
	scope := strings.TrimSpace(opts.Scope)
	if scope == "" {
		scope = DefaultScope
	}

	meta, err := Discover(ctx, canonical, opts.HTTPClient)
	if err != nil {
		return nil, err
	}

	status, body, err := postFormJSON(ctx, meta.DeviceAuthorizationEndpoint, canonical, url.Values{
		"client_id": {clientID},
		"scope":     {scope},
	}, opts.HTTPClient)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, &AuthError{
			CodeStr:    ErrCodeOAuthError,
			StatusCode: status,
			Message:    fmt.Sprintf("Device authorization request failed (HTTP %d).", status),
			Suggestion: "Verify --base-url or retry `laevitas login --device`.",
		}
	}

	var devResp struct {
		DeviceCode       string `json:"device_code"`
		UserCode         string `json:"user_code"`
		VerificationURI  string `json:"verification_uri"`
		ExpiresIn        int    `json:"expires_in"`
		Interval         int    `json:"interval"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if err := json.Unmarshal(body, &devResp); err != nil {
		return nil, fmt.Errorf("decoding device authorization response: %w", err)
	}
	if errCode := SanitizeTerminalText(devResp.Error); errCode != "" {
		return nil, &AuthError{
			CodeStr:    ErrCodeOAuthError,
			StatusCode: status,
			Message:    fmt.Sprintf("Device authorization error (%s): %s", errCode, SanitizeTerminalText(devResp.ErrorDescription)),
		}
	}
	verificationURI := strings.TrimSpace(devResp.VerificationURI)
	userCode := SanitizeTerminalText(devResp.UserCode)
	if strings.TrimSpace(devResp.DeviceCode) == "" || userCode == "" || verificationURI == "" {
		return nil, &AuthError{
			CodeStr:    ErrCodeOAuthError,
			StatusCode: status,
			Message:    "Device authorization response missing required fields (device_code, user_code, verification_uri).",
		}
	}
	if err := ValidateDeviceVerificationURI(verificationURI, canonical); err != nil {
		return nil, &AuthError{
			CodeStr:    ErrCodeOAuthError,
			StatusCode: http.StatusBadGateway,
			Message:    SanitizeTerminalText(err.Error()),
			Suggestion: "Verify --base-url / LAEVITAS_API_BASE_URL.",
		}
	}

	interval, expiry := clampDeviceTiming(devResp.Interval, devResp.ExpiresIn)

	if opts.OnPrompt != nil {
		opts.OnPrompt(DeviceCodePrompt{
			Origin:          canonical,
			VerificationURI: verificationURI,
			UserCode:        userCode,
			ExpiresIn:       int(expiry / time.Second),
			Interval:        int(interval / time.Second),
		})
	}

	sleepFn := opts.Sleep
	if sleepFn == nil {
		sleepFn = sleepContext
	}

	const maxConsecutiveTransient = 3
	consecutiveTransient := 0

	deadline := time.Now().Add(expiry)

	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, &AuthError{
				CodeStr:    ErrCodeAuthExpired,
				StatusCode: http.StatusRequestTimeout,
				Message:    "Device authorization code expired before approval.",
				Suggestion: "Run `laevitas login --device` to generate a new code.",
			}
		}
		waitDur := interval
		if waitDur > remaining {
			waitDur = remaining
		}
		if err := sleepFn(ctx, waitDur); err != nil {
			return nil, err
		}

		pollStatus, pollBody, err := postFormJSON(ctx, meta.TokenEndpoint, canonical, url.Values{
			"grant_type":  {DeviceGrantType},
			"device_code": {devResp.DeviceCode},
			"client_id":   {clientID},
		}, opts.HTTPClient)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
				return nil, err
			}
			var authErr *AuthError
			if errors.As(err, &authErr) {
				return nil, err
			}
			consecutiveTransient++
			if consecutiveTransient > maxConsecutiveTransient {
				return nil, err
			}
			continue
		}
		if pollStatus >= 500 && pollStatus <= 599 {
			consecutiveTransient++
			if consecutiveTransient > maxConsecutiveTransient {
				return nil, &AuthError{
					CodeStr:    ErrCodeOAuthError,
					StatusCode: pollStatus,
					Message:    fmt.Sprintf("Device token polling failed after repeated server errors (HTTP %d).", pollStatus),
					Suggestion: "Run `laevitas login --device` to try again.",
				}
			}
			continue
		}
		consecutiveTransient = 0

		tr, parseErr := parseTokenResponse(pollStatus, pollBody)
		if pollStatus >= 200 && pollStatus < 300 && parseErr == nil && tr != nil && strings.TrimSpace(tr.AccessToken) != "" {
			return finalizeLoginToken(ctx, canonical, clientID, scope, tr, opts.HTTPClient)
		}

		errCode := ""
		errDesc := ""
		if tr != nil {
			errCode = SanitizeTerminalText(tr.Error)
			errDesc = SanitizeTerminalText(tr.ErrorDescription)
		}

		switch errCode {
		case "authorization_pending":
			continue
		case "slow_down":
			interval += 5 * time.Second
			if interval > maxDeviceInterval {
				interval = maxDeviceInterval
			}
			continue
		case "expired_token":
			return nil, &AuthError{
				CodeStr:    ErrCodeAuthExpired,
				StatusCode: http.StatusUnauthorized,
				Message:    "Device authorization code expired.",
				Suggestion: "Run `laevitas login --device` to start a new device sign-in.",
			}
		case "access_denied":
			return nil, &AuthError{
				CodeStr:    ErrCodeAccessDenied,
				StatusCode: http.StatusForbidden,
				Message:    "Device authorization was denied.",
				Suggestion: "Run `laevitas login --device` to try again.",
			}
		default:
			msg := fmt.Sprintf("Device token polling failed (HTTP %d).", pollStatus)
			if errCode != "" && errDesc != "" {
				msg = fmt.Sprintf("Device token polling failed (%s): %s", errCode, errDesc)
			} else if errCode != "" {
				msg = fmt.Sprintf("Device token polling failed (%s).", errCode)
			}
			return nil, &AuthError{
				CodeStr:    ErrCodeOAuthError,
				StatusCode: pollStatus,
				Message:    msg,
				Suggestion: "Run `laevitas login --device` to try again.",
			}
		}
	}
}

func finalizeLoginToken(ctx context.Context, canonical, clientID, requestedScope string, tr *tokenResponse, httpClient *http.Client) (*Token, error) {
	scope := strings.TrimSpace(tr.Scope)
	if scope == "" {
		scope = requestedScope
	}
	tok := &Token{
		Origin:       canonical,
		ClientID:     clientID,
		AccessToken:  tr.AccessToken,
		RefreshToken: tr.RefreshToken,
		Scope:        scope,
	}
	if tr.ExpiresIn > 0 {
		tok.ExpiresAt = time.Now().UTC().Add(time.Duration(tr.ExpiresIn) * time.Second)
	}

	// Best-effort populate account metadata via /oauth/userinfo.
	if info, err := WhoAmI(ctx, canonical, tok.AccessToken, httpClient); err == nil && info != nil {
		tok.Email = strings.TrimSpace(info.Email)
		tok.UserID = info.EffectiveUserID()
		tok.Plan = info.EffectivePlan()
		if tok.Scope == "" && len(info.EffectiveScopes()) > 0 {
			tok.Scope = strings.Join(info.EffectiveScopes(), " ")
		}
	}

	if err := SaveToken(tok); err != nil {
		return nil, fmt.Errorf("saving OAuth session: %w", err)
	}
	return tok, nil
}

func buildAuthorizeURL(authEndpoint, clientID, redirectURI, scope string, pkce *PKCE) (string, error) {
	u, err := url.Parse(authEndpoint)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("client_id", clientID)
	q.Set("response_type", "code")
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", scope)
	q.Set("code_challenge", pkce.Challenge)
	q.Set("code_challenge_method", pkce.Method)
	q.Set("state", pkce.State)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func openBrowser(rawURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", rawURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	default:
		cmd = exec.Command("xdg-open", rawURL)
	}
	return cmd.Start()
}
