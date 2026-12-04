package api

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/laevitas/cli/internal/config"
	"github.com/laevitas/cli/internal/oauth"
)

func TestOAuthBearerSentAndAutoRefreshesOn401(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

	dataCalls := 0
	refreshCalls := 0
	var seenHeaders []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			_ = r.ParseForm()
			if r.FormValue("grant_type") == "refresh_token" && r.FormValue("refresh_token") == "oauth-refresh-1" {
				refreshCalls++
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"oauth-access-fresh","refresh_token":"oauth-refresh-2","expires_in":3600}`))
				return
			}
			w.WriteHeader(http.StatusBadRequest)
		case "/api/v1/options/snapshot":
			dataCalls++
			auth := r.Header.Get("Authorization")
			seenHeaders = append(seenHeaders, auth)
			if r.Header.Get("apiKey") != "" || r.Header.Get("X-Internal-Service") != "" || r.Header.Get("X-Credit-Token") != "" {
				t.Errorf("OAuth request leaked other auth headers: %v", r.Header)
			}
			if auth == "Bearer oauth-access-stale" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"token_expired"}`))
				return
			}
			if auth == "Bearer oauth-access-fresh" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":[{"instrument_name":"BTC-26JUN26-100000-C"}]}`))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	if err := oauth.SaveToken(&oauth.Token{
		Origin:       server.URL,
		ClientID:     oauth.DefaultClientID,
		AccessToken:  "oauth-access-stale",
		RefreshToken: "oauth-refresh-1",
		Scope:        oauth.DefaultScope,
		ExpiresAt:    time.Now().UTC().Add(10 * time.Minute),
	}); err != nil {
		t.Fatalf("SaveToken failed: %v", err)
	}

	client := NewClient(&config.Config{
		BaseURL:   server.URL,
		WalletKey: "0000000000000000000000000000000000000000000000000000000000000001",
	})
	if client.HasWallet() {
		t.Fatal("expected HasWallet() == false when OAuth session is active")
	}

	body, err := client.Get("/api/v1/options/snapshot", nil)
	if err != nil {
		t.Fatalf("Get failed after 401 refresh: %v", err)
	}
	if !strings.Contains(string(body), "BTC-26JUN26-100000-C") {
		t.Fatalf("unexpected body: %s", string(body))
	}
	if dataCalls != 2 || refreshCalls != 1 {
		t.Fatalf("dataCalls=%d refreshCalls=%d, want 2 and 1", dataCalls, refreshCalls)
	}
	if len(seenHeaders) != 2 || seenHeaders[0] != "Bearer oauth-access-stale" || seenHeaders[1] != "Bearer oauth-access-fresh" {
		t.Fatalf("unexpected Authorization sequence: %v", seenHeaders)
	}
	if client.LastMeta.PaymentMethod != PaymentMethodOAuth {
		t.Fatalf("PaymentMethod = %q, want %q", client.LastMeta.PaymentMethod, PaymentMethodOAuth)
	}
}

func TestOAuthHardRefusalOnX402AndAgentsPaths(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

	hits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	if err := oauth.SaveToken(&oauth.Token{
		Origin:       server.URL,
		ClientID:     oauth.DefaultClientID,
		AccessToken:  "oauth-secret-must-not-reach-x402-or-agents",
		RefreshToken: "oauth-refresh",
		ExpiresAt:    time.Now().UTC().Add(1 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	client := NewClient(&config.Config{BaseURL: server.URL})
	blockedPaths := []string{
		"/x402/credits",
		"/api/v1/x402/quote",
		"/agents/keys",
		"/api/v1/agents/balance",
		"/api/v1/agents/auth/verify",
		"/api/v1/options/../agents/keys",
		"/api/v1/options/../x402/pay",
		"/api/v1/%78402/pay",
		"/api/v1/%61gents/keys",
		"/api/v1/%2578402/pay",
		"/api/v1/%ZZ/broken",
	}
	for _, p := range blockedPaths {
		_, err := client.Get(p, nil)
		if err == nil {
			t.Fatalf("path %q: expected 403 refusal", p)
		}
		apiErr, ok := err.(*APIError)
		if !ok || apiErr.StatusCode != http.StatusForbidden || apiErr.Code() != ErrCodeAuthForbidden {
			t.Fatalf("path %q: expected 403 AUTH_FORBIDDEN, got %T: %v", p, err, err)
		}
	}
	if hits != 0 {
		t.Fatalf("blocked paths reached server %d times (must fail closed locally)", hits)
	}
}

func TestOAuthErrorsNeverFallbackToX402(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusPaymentRequired} {
		dataCalls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Payment-Signature") != "" || r.Header.Get("X-Payment") != "" {
				t.Errorf("status %d: x402 payment header leaked in OAuth mode", status)
			}
			if r.URL.Path == "/.well-known/oauth-authorization-server" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if r.URL.Path == "/oauth/token" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			dataCalls++
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"denied"}`))
		}))

		if err := oauth.SaveToken(&oauth.Token{
			Origin:       server.URL,
			ClientID:     oauth.DefaultClientID,
			AccessToken:  "oauth-token",
			RefreshToken: "revoked-refresh",
			ExpiresAt:    time.Now().UTC().Add(1 * time.Hour),
		}); err != nil {
			server.Close()
			t.Fatal(err)
		}

		client := NewClient(&config.Config{
			BaseURL:   server.URL,
			WalletKey: "0000000000000000000000000000000000000000000000000000000000000001",
		})
		_, err := client.Get("/api/v1/perpetuals/snapshot", nil)
		server.Close()

		if err == nil {
			t.Fatalf("status %d: expected error", status)
		}
		apiErr, ok := err.(*APIError)
		if !ok {
			t.Fatalf("status %d: expected *APIError (no PaymentError/x402 fallback), got %T: %v", status, err, err)
		}
		if apiErr.StatusCode != status {
			t.Fatalf("status %d: got StatusCode=%d", status, apiErr.StatusCode)
		}
		if dataCalls != 1 {
			t.Fatalf("status %d: expected 1 data call (no x402 retry), got %d", status, dataCalls)
		}
	}
}

func TestOAuthVerboseRedactsHeaderAndResponseBody(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
	secret := "oauth-super-secret-bearer-token-77777"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Credit-Token", "must-not-cache-in-oauth")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"echo":"` + secret + `"}`))
	}))
	defer server.Close()

	if err := oauth.SaveToken(&oauth.Token{
		Origin:      server.URL,
		ClientID:    oauth.DefaultClientID,
		AccessToken: secret,
		ExpiresAt:   time.Now().UTC().Add(1 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	origStderr := os.Stderr
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = wPipe
	defer func() { os.Stderr = origStderr }()

	client := NewClient(&config.Config{BaseURL: server.URL})
	client.Verbose = true
	_, reqErr := client.Get("/api/v1/health", nil)

	_ = wPipe.Close()
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, rPipe)
	_ = rPipe.Close()

	if reqErr != nil {
		t.Fatalf("Get failed: %v", reqErr)
	}
	out := buf.String()
	if strings.Contains(out, secret) {
		t.Fatalf("verbose output leaked raw OAuth Bearer token:\n%s", out)
	}
	if !strings.Contains(out, "Authorization: [redacted]") {
		t.Fatalf("verbose output missing redacted Authorization header:\n%s", out)
	}
	if client.creditToken != "" {
		t.Fatalf("creditToken must remain empty in OAuth mode, got %q", client.creditToken)
	}
}

func TestAuthPrecedenceInternalThenAPIKeyThenOAuth(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

	var gotInternal, gotAPIKey, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotInternal = r.Header.Get("X-Internal-Service")
		gotAPIKey = r.Header.Get("apiKey")
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer server.Close()

	if err := oauth.SaveToken(&oauth.Token{
		Origin:      server.URL,
		ClientID:    oauth.DefaultClientID,
		AccessToken: "stored-oauth-token",
		ExpiresAt:   time.Now().UTC().Add(1 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Internal token beats API key and OAuth.
	c1 := NewClient(&config.Config{
		BaseURL:       server.URL,
		InternalToken: "internal-wins",
		APIKey:        "api-key-loses",
	})
	if _, err := c1.Get("/api/v1/health", nil); err != nil {
		t.Fatalf("internal client failed: %v", err)
	}
	if gotInternal != "internal-wins" || gotAPIKey != "" || gotAuth != "" {
		t.Fatalf("internal precedence broken: internal=%q apiKey=%q auth=%q", gotInternal, gotAPIKey, gotAuth)
	}

	// 2. API key beats OAuth in auto mode.
	c2 := NewClient(&config.Config{
		BaseURL: server.URL,
		APIKey:  "api-key-wins",
	})
	if _, err := c2.Get("/api/v1/health", nil); err != nil {
		t.Fatalf("api-key client failed: %v", err)
	}
	if gotInternal != "" || gotAPIKey != "api-key-wins" || gotAuth != "" {
		t.Fatalf("apiKey precedence broken: internal=%q apiKey=%q auth=%q", gotInternal, gotAPIKey, gotAuth)
	}

	// 3. Explicit AuthTypeOAuth in config.json selects OAuth when APIKey is also from config.json.
	c3 := NewClient(&config.Config{
		BaseURL: server.URL,
		APIKey:  "api-key-from-config",
		Auth:    config.AuthTypeOAuth,
	})
	if _, err := c3.Get("/api/v1/health", nil); err != nil {
		t.Fatalf("explicit oauth client failed: %v", err)
	}
	if gotInternal != "" || gotAPIKey != "" || gotAuth != "Bearer stored-oauth-token" {
		t.Fatalf("explicit oauth mode broken: internal=%q apiKey=%q auth=%q", gotInternal, gotAPIKey, gotAuth)
	}

	// 4. Explicit LAEVITAS_API_KEY env var wins over disk config.json "auth": "oauth" when LAEVITAS_AUTH is unset.
	t.Setenv("LAEVITAS_API_KEY", "env-api-key-wins")
	t.Setenv("LAEVITAS_AUTH", "")
	c4 := NewClient(&config.Config{
		BaseURL:       server.URL,
		APIKey:        "env-api-key-wins",
		APIKeyFromEnv: true,
		Auth:          config.AuthTypeOAuth,
		AuthFromEnv:   false,
	})
	if _, err := c4.Get("/api/v1/health", nil); err != nil {
		t.Fatalf("env api-key override failed: %v", err)
	}
	if gotInternal != "" || gotAPIKey != "env-api-key-wins" || gotAuth != "" {
		t.Fatalf("LAEVITAS_API_KEY env override broken: internal=%q apiKey=%q auth=%q", gotInternal, gotAPIKey, gotAuth)
	}

	// 5. Explicit LAEVITAS_AUTH=oauth env var wins over LAEVITAS_API_KEY env var.
	t.Setenv("LAEVITAS_AUTH", "oauth")
	c5 := NewClient(&config.Config{
		BaseURL:       server.URL,
		APIKey:        "env-api-key-overridden",
		APIKeyFromEnv: true,
		Auth:          config.AuthTypeOAuth,
		AuthFromEnv:   true,
	})
	if _, err := c5.Get("/api/v1/health", nil); err != nil {
		t.Fatalf("explicit LAEVITAS_AUTH=oauth failed: %v", err)
	}
	if gotInternal != "" || gotAPIKey != "" || gotAuth != "Bearer stored-oauth-token" {
		t.Fatalf("explicit LAEVITAS_AUTH=oauth broken: internal=%q apiKey=%q auth=%q", gotInternal, gotAPIKey, gotAuth)
	}

	// 6. LAEVITAS_INTERNAL_TOKEN ignores disk OAuth and config.json "auth": "oauth" completely.
	c6 := NewClient(&config.Config{
		BaseURL:       server.URL,
		InternalToken: "strict-internal-token",
		Auth:          config.AuthTypeOAuth,
		AuthFromEnv:   true,
	})
	if _, err := c6.Get("/api/v1/health", nil); err != nil {
		t.Fatalf("internal isolation failed: %v", err)
	}
	if gotInternal != "strict-internal-token" || gotAPIKey != "" || gotAuth != "" {
		t.Fatalf("internal isolation broken: internal=%q apiKey=%q auth=%q", gotInternal, gotAPIKey, gotAuth)
	}
}
