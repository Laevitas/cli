package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/laevitas/cli/internal/config"
)

func TestInternalTokenAuthMutuallyExclusiveAndNoX402Fallback(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
	secret := "internal-cluster-token-super-secret-12345"

	var gotInternal, gotAPIKey, gotCredit string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotInternal = r.Header.Get("X-Internal-Service")
		gotAPIKey = r.Header.Get("apiKey")
		gotCredit = r.Header.Get("X-Credit-Token")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"ok":true}]}`))
	}))
	defer server.Close()

	cfg := &config.Config{
		BaseURL:       server.URL,
		APIKey:        "should-not-be-sent",
		WalletKey:     "0000000000000000000000000000000000000000000000000000000000000001",
		InternalToken: secret,
	}
	client := NewClient(cfg)
	if client.HasWallet() {
		t.Fatal("expected HasWallet() == false in internal-token mode")
	}

	if _, err := client.Get("/api/v1/health", nil); err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if gotInternal != secret {
		t.Fatalf("X-Internal-Service = %q, want %q", gotInternal, secret)
	}
	if gotAPIKey != "" {
		t.Fatalf("apiKey header leaked in internal-token mode: %q", gotAPIKey)
	}
	if gotCredit != "" {
		t.Fatalf("X-Credit-Token header leaked in internal-token mode: %q", gotCredit)
	}
	if client.LastMeta.PaymentMethod != PaymentMethodInternal {
		t.Fatalf("PaymentMethod = %q, want %q", client.LastMeta.PaymentMethod, PaymentMethodInternal)
	}
}

func TestInternalTokenAuthErrorsNeverFallbackToX402(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusPaymentRequired} {
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"denied"}`))
		}))
		client := NewClient(&config.Config{
			BaseURL:       server.URL,
			WalletKey:     "0000000000000000000000000000000000000000000000000000000000000001",
			InternalToken: "internal-token-xyz",
		})
		_, err := client.Get("/api/v1/options/snapshot", nil)
		server.Close()
		if err == nil {
			t.Fatalf("status %d: expected error", status)
		}
		if calls != 1 {
			t.Fatalf("status %d: expected 1 request (no x402 fallback), got %d", status, calls)
		}
		apiErr, ok := err.(*APIError)
		if !ok {
			t.Fatalf("status %d: expected *APIError, got %T: %v", status, err, err)
		}
		if apiErr.StatusCode != status {
			t.Fatalf("status %d: got StatusCode=%d", status, apiErr.StatusCode)
		}
	}
}

func TestInternalTokenRedactedInVerboseDump(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
	secret := "ultra-secret-internal-token-99999"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer server.Close()

	origStderr := os.Stderr
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = wPipe
	defer func() { os.Stderr = origStderr }()

	client := NewClient(&config.Config{
		BaseURL:       server.URL,
		InternalToken: secret,
	})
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
		t.Fatalf("verbose output leaked raw internal token:\n%s", out)
	}
	if !strings.Contains(out, "[redacted]") {
		t.Fatalf("verbose output missing [redacted] marker:\n%s", out)
	}
}

func TestConfigEnvBaseURLAndInternalTokenNotSerialized(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
	t.Setenv("LAEVITAS_API_BASE_URL", "http://svc-api.dev.svc.cluster.local:8080")
	t.Setenv("LAEVITAS_INTERNAL_TOKEN", "cluster-token-abc")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load failed: %v", err)
	}
	if cfg.BaseURL != "http://svc-api.dev.svc.cluster.local:8080" {
		t.Fatalf("BaseURL = %q, want LAEVITAS_API_BASE_URL override", cfg.BaseURL)
	}
	if cfg.InternalToken != "cluster-token-abc" {
		t.Fatalf("InternalToken = %q, want cluster-token-abc", cfg.InternalToken)
	}

	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "cluster-token-abc") || strings.Contains(string(raw), "internal_token") {
		t.Fatalf("InternalToken must never be serialized to JSON: %s", string(raw))
	}
}

func TestNetworkErrorIncludesActualBaseURL(t *testing.T) {
	ne := &NetworkError{BaseURL: "http://svc-api.internal:8080"}
	if !strings.Contains(ne.Error(), "http://svc-api.internal:8080") {
		t.Fatalf("NetworkError message = %q, want actual BaseURL", ne.Error())
	}
	if strings.Contains(ne.Error(), "api.laevitas.ch") {
		t.Fatalf("NetworkError still hardcodes api.laevitas.ch: %q", ne.Error())
	}
}

func TestBuildURLNewBenchmarkParams(t *testing.T) {
	c := NewClient(&config.Config{BaseURL: "https://apiv2.laevitas.ch"})
	u := c.buildURL(OptionsGEXStrikes, &RequestParams{
		Currency:           "BTC",
		Expiry:             "26JUN26",
		ContributionBasis:  "usd",
		MinAbsContribution: 250000,
		BlockTradeID:       "blk-42",
		SortBy:             "notional",
	})
	for _, want := range []string{
		"currency=BTC",
		"expiry=26JUN26",
		"contribution_basis=usd",
		"min_abs_contribution=250000",
		"block_trade_id=blk-42",
		"sort_by=notional",
	} {
		if !strings.Contains(u, want) {
			t.Fatalf("URL %q missing %q", u, want)
		}
	}

	gexProfileURL := c.buildURL(OptionsGEXProfile, &RequestParams{
		Currency:        "BTC",
		ProfileGroup:    "aggregate",
		IncludeExpiries: true,
	})
	if !strings.Contains(gexProfileURL, "profile_group=aggregate") || !strings.Contains(gexProfileURL, "include_expiries=true") {
		t.Fatalf("unexpected GEX profile URL: %q", gexProfileURL)
	}
}

func TestInternalTokenHostAllowlistFailClosed(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

	allowed := []string{
		"http://svc-apiv2.prod.svc.cluster.local:8080",
		"http://svc-apiv2-dev.dev.svc.cluster.local:8080",
		"http://localhost:8080",
		"http://127.0.0.1:9000",
		"http://[::1]:8080",
	}
	for _, u := range allowed {
		if !isAllowedInternalHost(u) {
			t.Fatalf("expected %q to be allowlisted", u)
		}
	}

	disallowed := []string{
		"https://apiv2.laevitas.ch",
		"https://evil.example",
		"http://other-service.prod.svc.cluster.local",
		"http://custom.ns.svc.cluster.local",
		"https://svc.cluster.local",
		"http://evil.svc.cluster.local.attacker.com",
		"",
	}
	for _, u := range disallowed {
		if isAllowedInternalHost(u) {
			t.Fatalf("expected %q to be refused", u)
		}
	}

	for _, blockedURL := range []string{"https://apiv2.laevitas.ch", "http://other-service.prod.svc.cluster.local"} {
		client := NewClient(&config.Config{
			BaseURL:       blockedURL,
			InternalToken: "cluster-secret-do-not-leak",
			APIKey:        "customer-key-must-not-fallback",
		})
		_, err := client.Get("/api/v1/health", nil)
		if err == nil {
			t.Fatalf("expected non-allowlisted host %q to be refused fail-closed", blockedURL)
		}
		apiErr, ok := err.(*APIError)
		if !ok || apiErr.StatusCode != http.StatusForbidden {
			t.Fatalf("host %q: expected 403 *APIError, got %T: %v", blockedURL, err, err)
		}
	}
}

func TestInternalTokenRedactedInVerboseResponseBodyAndSkipsCreditCache(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
	secret := "echoed-internal-secret-98765"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Credit-Token", "should-not-be-cached")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"echo":"` + secret + `"}`))
	}))
	defer server.Close()

	origStderr := os.Stderr
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = wPipe
	defer func() { os.Stderr = origStderr }()

	client := NewClient(&config.Config{
		BaseURL:       server.URL,
		InternalToken: secret,
	})
	client.Verbose = true
	_, reqErr := client.Get("/api/v1/health", nil)

	_ = wPipe.Close()
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, rPipe)
	_ = rPipe.Close()

	if reqErr != nil {
		t.Fatalf("Get failed: %v", reqErr)
	}
	if strings.Contains(buf.String(), secret) {
		t.Fatalf("verbose response body leaked internal token:\n%s", buf.String())
	}
	if client.creditToken != "" {
		t.Fatalf("creditToken should remain empty in internal-token mode, got %q", client.creditToken)
	}
}
