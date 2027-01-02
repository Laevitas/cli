package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/laevitas/cli/internal/config"
	"github.com/laevitas/cli/internal/x402"
)

const testX402WalletKey = "0000000000000000000000000000000000000000000000000000000000000001"
const testX402PayTo = "0x0000000000000000000000000000000000000002"

// rewriteOriginTransport redirects requests targeting an arbitrary logical origin
// (e.g. https://apiv2.laevitas.ch or https://apiv2.devitas.ch) to a local httptest.Server
// while preserving the client's real c.baseURL for testnet-gating and resource.url checks.
type rewriteOriginTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt *rewriteOriginTransport) CloseIdleConnections() {
	rt.base.(*http.Transport).CloseIdleConnections()
}

func (rt *rewriteOriginTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = rt.target.Scheme
	clone.URL.Host = rt.target.Host
	clone.Host = rt.target.Host
	return rt.base.RoundTrip(clone)
}

func newTestClientForOrigin(t *testing.T, server *httptest.Server, cfg *config.Config) *Client {
	t.Helper()
	x402.ResetProcessSpendTracker()
	t.Cleanup(x402.ResetProcessSpendTracker)
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
	t.Setenv("LAEVITAS_API_KEY", "")
	t.Setenv("LAEVITAS_AUTH", "")
	t.Setenv("LAEVITAS_INTERNAL_TOKEN", "")
	t.Setenv("LAEVITAS_X402_MAX_USDC", "")
	t.Setenv("LAEVITAS_X402_MAX_SESSION_USDC", "")

	targetURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}
	c := NewClient(cfg)
	c.httpClient.Transport = &rewriteOriginTransport{
		target: targetURL,
		base:   server.Client().Transport,
	}
	return c
}

func write402Challenge(t *testing.T, w http.ResponseWriter, challenge map[string]any) {
	t.Helper()
	raw, err := json.Marshal(challenge)
	if err != nil {
		t.Fatalf("marshal 402 challenge: %v", err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Payment-Required", base64.StdEncoding.EncodeToString(raw))
	w.WriteHeader(http.StatusPaymentRequired)
	_, _ = w.Write([]byte(`{"error":"payment_required"}`))
}

func TestIsDevOrLocalBaseURL(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"https://apiv2.laevitas.ch", false},
		{"https://apiv2.laevitas.ch:443", false},
		{"https://apiv2.devitas.ch", true},
		{"https://apiv2.devitas.ch:443", true},
		{"http://apiv2.devitas.ch", false},
		{"https://apiv2.devitas.ch.evil.com", false},
		{"http://localhost:8080", true},
		{"http://127.0.0.1:18080", true},
		{"https://evil.example", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isDevOrLocalBaseURL(tc.raw); got != tc.want {
			t.Errorf("isDevOrLocalBaseURL(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestAutomatic402HostileChallengesRefusedWithoutRetry(t *testing.T) {
	const prodOrigin = "https://apiv2.laevitas.ch"
	const path = "/api/v1/futures/snapshot"
	const fullURL = prodOrigin + path

	tests := []struct {
		name         string
		challenge    map[string]any
		wantContains []string
	}{
		{
			name: "huge amount above default $1.00 cap",
			challenge: map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": fullURL},
				"accepts": []any{map[string]any{
					"scheme":            "exact",
					"network":           x402.NetworkBaseMainnet,
					"asset":             x402.USDCBaseMainnet,
					"amount":            "50000000",
					"payTo":             testX402PayTo,
					"maxTimeoutSeconds": 60,
				}},
			},
			wantContains: []string{"$50.00", "50000000", "$1.00", "no payment was signed"},
		},
		{
			name: "wrong non-USDC ERC-20 asset on Base",
			challenge: map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": fullURL},
				"accepts": []any{map[string]any{
					"scheme":  "exact",
					"network": x402.NetworkBaseMainnet,
					"asset":   "0x2222222222222222222222222222222222222222",
					"amount":  "250000",
					"payTo":   testX402PayTo,
				}},
			},
			wantContains: []string{"$0.25", "250000", "no payment was signed"},
		},
		{
			name: "foreign chain Ethereum mainnet eip155:1",
			challenge: map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": fullURL},
				"accepts": []any{map[string]any{
					"scheme":  "exact",
					"network": "eip155:1",
					"asset":   "0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48",
					"amount":  "100000",
					"payTo":   testX402PayTo,
				}},
			},
			wantContains: []string{"eip155:1", "$0.10", "no payment was signed"},
		},
		{
			name: "foreign chain Arbitrum eip155:42161",
			challenge: map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": fullURL},
				"accepts": []any{map[string]any{
					"scheme":  "exact",
					"network": "eip155:42161",
					"asset":   "0xaf88d065e77c8cC2239327C5EDb3A432268e5831",
					"amount":  "150000",
					"payTo":   testX402PayTo,
				}},
			},
			wantContains: []string{"eip155:42161", "$0.15", "no payment was signed"},
		},
		{
			name: "Base Sepolia testnet refused on production origin",
			challenge: map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": fullURL},
				"accepts": []any{map[string]any{
					"scheme":            "exact",
					"network":           x402.NetworkBaseSepolia,
					"asset":             x402.USDCBaseSepolia,
					"amount":            "100000",
					"payTo":             testX402PayTo,
					"maxTimeoutSeconds": 60,
				}},
			},
			wantContains: []string{x402.NetworkBaseSepolia, "$0.10", "no payment was signed"},
		},
		{
			name: "mismatched resource.url",
			challenge: map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": "https://attacker.example/api/v1/futures/snapshot"},
				"accepts": []any{map[string]any{
					"scheme":  "exact",
					"network": x402.NetworkBaseMainnet,
					"asset":   x402.USDCBaseMainnet,
					"amount":  "100000",
					"payTo":   testX402PayTo,
				}},
			},
			wantContains: []string{"resource.url", "$0.10", "no payment was signed"},
		},
		{
			name: "unsupported x402Version 1",
			challenge: map[string]any{
				"x402Version": 1,
				"resource":    map[string]any{"url": fullURL},
				"accepts": []any{map[string]any{
					"scheme":            "exact",
					"network":           x402.NetworkBaseMainnet,
					"asset":             x402.USDCBaseMainnet,
					"maxAmountRequired": "200000",
					"payTo":             testX402PayTo,
				}},
			},
			wantContains: []string{"unsupported x402 version", "$0.20", "no payment was signed"},
		},
		{
			name: "unsupported non-exact scheme",
			challenge: map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": fullURL},
				"accepts": []any{map[string]any{
					"scheme":  "upto",
					"network": x402.NetworkBaseMainnet,
					"asset":   x402.USDCBaseMainnet,
					"amount":  "300000",
					"payTo":   testX402PayTo,
				}},
			},
			wantContains: []string{"unsupported payment scheme", "$0.30", "no payment was signed"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.Header.Get("PAYMENT-SIGNATURE") != "" {
					t.Errorf("hostile challenge must never be retried with PAYMENT-SIGNATURE")
				}
				write402Challenge(t, w, tc.challenge)
			}))
			defer server.Close()

			c := newTestClientForOrigin(t, server, &config.Config{
				BaseURL:   prodOrigin,
				WalletKey: testX402WalletKey,
				Auth:      config.AuthTypeX402,
			})

			_, err := c.Get(path, nil)
			if err == nil {
				t.Fatal("expected refusal error, got nil")
			}
			if requests != 1 {
				t.Fatalf("expected exactly 1 request (zero retry/signature), got %d", requests)
			}
			var payErr *PaymentError
			if !errors.As(err, &payErr) {
				t.Fatalf("expected *PaymentError, got %T: %v", err, err)
			}
			if payErr.CodeStr != ErrCodePaymentRejected {
				t.Fatalf("CodeStr = %q, want %q", payErr.CodeStr, ErrCodePaymentRejected)
			}
			if strings.Contains(payErr.Message, "verify the private key") {
				t.Errorf("refusal error should not blame private key: %s", payErr.Message)
			}
			for _, sub := range tc.wantContains {
				if !strings.Contains(payErr.Message, sub) {
					t.Errorf("error message %q missing expected substring %q", payErr.Message, sub)
				}
			}
		})
	}
}

func TestAutomatic402CustomCapAndValidSigning(t *testing.T) {
	const prodOrigin = "https://apiv2.laevitas.ch"
	const devOrigin = "https://apiv2.devitas.ch"
	const path = "/api/v1/futures/snapshot"

	t.Run("valid Base mainnet quote under default cap signs and succeeds", func(t *testing.T) {
		requests := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			if sig := r.Header.Get("PAYMENT-SIGNATURE"); sig != "" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":[]}`))
				return
			}
			write402Challenge(t, w, map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": prodOrigin + path},
				"accepts": []any{map[string]any{
					"scheme":            "exact",
					"network":           x402.NetworkBaseMainnet,
					"asset":             x402.USDCBaseMainnet,
					"amount":            "500000", // $0.50 <= $1.00 default cap
					"payTo":             testX402PayTo,
					"maxTimeoutSeconds": 60,
					"extra":             map[string]any{"name": "USD Coin", "version": "2"},
				}},
			})
		}))
		defer server.Close()

		c := newTestClientForOrigin(t, server, &config.Config{
			BaseURL:   prodOrigin,
			WalletKey: testX402WalletKey,
			Auth:      config.AuthTypeX402,
		})
		body, err := c.Get(path, nil)
		if err != nil {
			t.Fatalf("expected valid payment to succeed, got: %v", err)
		}
		if requests != 2 || string(body) != `{"data":[]}` {
			t.Fatalf("requests=%d body=%q", requests, string(body))
		}
	})

	t.Run("custom cap via env allows <= cap and refuses > cap", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		t.Setenv("LAEVITAS_X402_MAX_USDC", "5.00")
		loaded, err := config.Load()
		if err != nil || loaded.X402MaxUSDC != "5.00" {
			t.Fatalf("config.Load X402MaxUSDC = %q, err = %v", loaded.X402MaxUSDC, err)
		}

		for _, tc := range []struct {
			amount    string
			wantOK    bool
			wantCalls int
		}{
			{"5000000", true, 2},  // $5.00 == cap
			{"5010000", false, 1}, // $5.01 > cap
		} {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.Header.Get("PAYMENT-SIGNATURE") != "" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"ok":true}`))
					return
				}
				write402Challenge(t, w, map[string]any{
					"x402Version": 2,
					"resource":    map[string]any{"url": prodOrigin + path},
					"accepts": []any{map[string]any{
						"scheme":            "exact",
						"network":           x402.NetworkBaseMainnet,
						"asset":             x402.USDCBaseMainnet,
						"amount":            tc.amount,
						"payTo":             testX402PayTo,
						"maxTimeoutSeconds": 60,
						"extra":             map[string]any{"name": "USD Coin", "version": "2"},
					}},
				})
			}))

			c := newTestClientForOrigin(t, server, &config.Config{
				BaseURL:     prodOrigin,
				WalletKey:   testX402WalletKey,
				X402MaxUSDC: "5.00",
				Auth:        config.AuthTypeX402,
			})
			_, err := c.Get(path, nil)
			server.Close()
			if (err == nil) != tc.wantOK {
				t.Fatalf("amount %s: err = %v, wantOK = %v", tc.amount, err, tc.wantOK)
			}
			if requests != tc.wantCalls {
				t.Fatalf("amount %s: requests = %d, want %d", tc.amount, requests, tc.wantCalls)
			}
		}
	})

	t.Run("invalid custom cap fails closed without signing", func(t *testing.T) {
		for _, badCap := range []string{"0", "-1", "NaN", "1.1234567"} {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				write402Challenge(t, w, map[string]any{
					"x402Version": 2,
					"resource":    map[string]any{"url": prodOrigin + path},
					"accepts": []any{map[string]any{
						"scheme":  "exact",
						"network": x402.NetworkBaseMainnet,
						"asset":   x402.USDCBaseMainnet,
						"amount":  "100000",
						"payTo":   testX402PayTo,
					}},
				})
			}))
			c := newTestClientForOrigin(t, server, &config.Config{
				BaseURL:     prodOrigin,
				WalletKey:   testX402WalletKey,
				X402MaxUSDC: badCap,
				Auth:        config.AuthTypeX402,
			})
			_, err := c.Get(path, nil)
			server.Close()
			if err == nil || requests != 1 {
				t.Fatalf("badCap=%q: expected fail-closed refusal with 1 request, got err=%v requests=%d", badCap, err, requests)
			}
			if !strings.Contains(err.Error(), "invalid x402_max_usdc") || !strings.Contains(err.Error(), "no payment was signed") {
				t.Errorf("badCap=%q: unexpected error: %v", badCap, err)
			}
		}
	})

	t.Run("dev origin apiv2.devitas.ch allows Base Sepolia USDC quote", func(t *testing.T) {
		requests := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			if r.Header.Get("PAYMENT-SIGNATURE") != "" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":["ok"]}`))
				return
			}
			write402Challenge(t, w, map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": devOrigin + path},
				"accepts": []any{map[string]any{
					"scheme":            "exact",
					"network":           x402.NetworkBaseSepolia,
					"asset":             x402.USDCBaseSepolia,
					"amount":            "100000",
					"payTo":             testX402PayTo,
					"maxTimeoutSeconds": 60,
					"extra":             map[string]any{"name": "USDC", "version": "2"},
				}},
			})
		}))
		defer server.Close()

		c := newTestClientForOrigin(t, server, &config.Config{
			BaseURL:   devOrigin,
			WalletKey: testX402WalletKey,
			Auth:      config.AuthTypeX402,
		})
		body, err := c.Get(path, nil)
		if err != nil {
			t.Fatalf("expected Base Sepolia quote on dev origin to succeed, got: %v", err)
		}
		if requests != 2 || string(body) != `{"data":["ok"]}` {
			t.Fatalf("requests=%d body=%q", requests, string(body))
		}
	})
}

func TestAutomatic402HardCeilingAndPerProcessBudget(t *testing.T) {
	const prodOrigin = "https://apiv2.laevitas.ch"
	const path = "/api/v1/futures/snapshot"

	t.Run("automatic cap above $100 hard ceiling fails closed without signing", func(t *testing.T) {
		requests := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			write402Challenge(t, w, map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": prodOrigin + path},
				"accepts": []any{map[string]any{
					"scheme":            "exact",
					"network":           x402.NetworkBaseMainnet,
					"asset":             x402.USDCBaseMainnet,
					"amount":            "100000",
					"payTo":             testX402PayTo,
					"maxTimeoutSeconds": 60,
				}},
			})
		}))
		defer server.Close()

		c := newTestClientForOrigin(t, server, &config.Config{
			BaseURL:     prodOrigin,
			WalletKey:   testX402WalletKey,
			X402MaxUSDC: "100.01",
			Auth:        config.AuthTypeX402,
		})
		_, err := c.Get(path, nil)
		if err == nil || requests != 1 {
			t.Fatalf("expected hard-ceiling refusal with 1 request, got err=%v requests=%d", err, requests)
		}
		if !strings.Contains(err.Error(), "invalid x402_max_usdc") || !strings.Contains(err.Error(), "$100.00") || !strings.Contains(err.Error(), "no payment was signed") {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("session budget above $500 hard ceiling fails closed without signing", func(t *testing.T) {
		requests := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			write402Challenge(t, w, map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": prodOrigin + path},
				"accepts": []any{map[string]any{
					"scheme":            "exact",
					"network":           x402.NetworkBaseMainnet,
					"asset":             x402.USDCBaseMainnet,
					"amount":            "100000",
					"payTo":             testX402PayTo,
					"maxTimeoutSeconds": 60,
				}},
			})
		}))
		defer server.Close()

		c := newTestClientForOrigin(t, server, &config.Config{
			BaseURL:            prodOrigin,
			WalletKey:          testX402WalletKey,
			X402MaxSessionUSDC: "500.01",
			Auth:               config.AuthTypeX402,
		})
		_, err := c.Get(path, nil)
		if err == nil || requests != 1 {
			t.Fatalf("expected budget hard-ceiling refusal with 1 request, got err=%v requests=%d", err, requests)
		}
		if !strings.Contains(err.Error(), "invalid x402_max_session_usdc") || !strings.Contains(err.Error(), "$500.00") {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("per-process budget persists across multiple api.Client instances and env loads cleanly", func(t *testing.T) {
		x402.ResetProcessSpendTracker()
		t.Cleanup(x402.ResetProcessSpendTracker)
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		t.Setenv("LAEVITAS_X402_MAX_SESSION_USDC", "1.00")
		loaded, err := config.Load()
		if err != nil || loaded.X402MaxSessionUSDC != "1.00" {
			t.Fatalf("config.Load X402MaxSessionUSDC = %q, err = %v", loaded.X402MaxSessionUSDC, err)
		}

		quoteAmount := "600000" // $0.60
		requests := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			if r.Header.Get("PAYMENT-SIGNATURE") != "" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true}`))
				return
			}
			write402Challenge(t, w, map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": prodOrigin + path},
				"accepts": []any{map[string]any{
					"scheme":            "exact",
					"network":           x402.NetworkBaseMainnet,
					"asset":             x402.USDCBaseMainnet,
					"amount":            quoteAmount,
					"payTo":             testX402PayTo,
					"maxTimeoutSeconds": 60,
					"extra":             map[string]any{"name": "USD Coin", "version": "2"},
				}},
			})
		}))
		defer server.Close()

		targetURL, _ := url.Parse(server.URL)
		makeClient := func() *Client {
			c := NewClient(&config.Config{
				BaseURL:            prodOrigin,
				WalletKey:          testX402WalletKey,
				X402MaxUSDC:        "1.00",
				X402MaxSessionUSDC: "1.00",
				Auth:               config.AuthTypeX402,
			})
			c.httpClient.Transport = &rewriteOriginTransport{target: targetURL, base: server.Client().Transport}
			return c
		}

		// Client 1 pays $0.60 -> succeeds (2 HTTP requests).
		c1 := makeClient()
		if _, err := c1.Get(path, nil); err != nil {
			t.Fatalf("c1 $0.60 payment failed: %v", err)
		}
		if requests != 2 {
			t.Fatalf("after c1: requests = %d, want 2", requests)
		}

		// Brand new Client 2 in the same process tries $0.50 -> $0.60 + $0.50 > $1.00 budget -> refused without retry!
		quoteAmount = "500000"
		c2 := makeClient()
		_, err = c2.Get(path, nil)
		if err == nil {
			t.Fatal("expected c2 $0.50 payment to be refused by shared $1.00 process budget")
		}
		if requests != 3 {
			t.Fatalf("after c2 refusal: requests = %d, want 3 (zero retry)", requests)
		}
		if !strings.Contains(err.Error(), "$0.50") || !strings.Contains(err.Error(), "$0.60") || !strings.Contains(err.Error(), "$1.00") || !strings.Contains(err.Error(), "no payment was signed") {
			t.Errorf("unexpected budget refusal message: %v", err)
		}
	})
}

func TestPaymentThatIsNotConfirmedIsNotCalledFailed(t *testing.T) {
	const origin = "https://apiv2.laevitas.ch"
	const path = "/api/v1/futures/snapshot"
	const text = "Your payment is being checked. Do not pay again. Payment reference for support: 0123456789abcdef"

	for _, tc := range []struct {
		name     string
		status   int
		body     string
		wantCode string
		wantMsg  string
	}{
		{"still being confirmed", http.StatusConflict, `{"error":"Payment not confirmed","message":"` + text + `"}`, ErrCodePaymentUnconfirmed, text},
		{"without a text", http.StatusConflict, `{}`, ErrCodePaymentUnconfirmed, "Your payment is still being confirmed. Do not pay again."},
		{"server error", http.StatusServiceUnavailable, `{"message":"` + text + `"}`, ErrCodePaymentUnconfirmed, "Request failed (HTTP 503): " + text + "\n  Check your wallet before you pay again."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payments := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("PAYMENT-SIGNATURE") != "" {
					payments++
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
					return
				}
				writeBaseUSDCChallenge(t, w, origin+path)
			}))
			defer server.Close()
			c := newTestClientForOrigin(t, server, &config.Config{
				BaseURL:   origin,
				WalletKey: testX402WalletKey,
				Auth:      config.AuthTypeX402,
			})

			_, err := c.Get(path, nil)

			var payErr *PaymentError
			if !errors.As(err, &payErr) {
				t.Fatalf("expected *PaymentError, got %T: %v", err, err)
			}
			if payErr.Code() != tc.wantCode || payErr.Message != tc.wantMsg {
				t.Fatalf("got %s %q, want %s %q", payErr.Code(), payErr.Message, tc.wantCode, tc.wantMsg)
			}
			if payments != 1 {
				t.Fatalf("payments sent = %d, want 1", payments)
			}
		})
	}
}

func TestPaymentWhoseAnswerIsLostIsNotConfirmed(t *testing.T) {
	const origin = "https://apiv2.laevitas.ch"
	const path = "/api/v1/futures/snapshot"

	for name, answer := range map[string]http.HandlerFunc{
		"the connection drops": func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		},
		"the answer cannot be read": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write([]byte(`{"data":[`))
		},
		"the answer times out": func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		},
		"a proxy answers instead": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("<html>Bad gateway</html>"))
		},
	} {
		for _, paid := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, paid=%v", name, paid), func(t *testing.T) {
				var payments atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("PAYMENT-SIGNATURE") != "" {
						payments.Add(1)
						answer(w, r)
						return
					}
					if !paid {
						answer(w, r)
						return
					}
					writeBaseUSDCChallenge(t, w, origin+path)
				}))
				defer server.Close()
				c := newTestClientForOrigin(t, server, &config.Config{
					BaseURL:   origin,
					WalletKey: testX402WalletKey,
					Auth:      config.AuthTypeX402,
				})
				c.httpClient.Timeout = 500 * time.Millisecond

				_, err := c.Get(path, nil)

				var payErr *PaymentError
				isPayment := errors.As(err, &payErr)
				if !paid {
					if err == nil || isPayment {
						t.Fatalf("a request without a payment must fail as before, got %T: %v", err, err)
					}
					return
				}
				if !isPayment || payErr.Code() != ErrCodePaymentUnconfirmed {
					t.Fatalf("expected an unconfirmed payment, got %T: %v", err, err)
				}
				if !strings.Contains(payErr.Message, "Do not pay again") || strings.Contains(payErr.Message, "<html>") {
					t.Fatalf("message = %q", payErr.Message)
				}
				if payments.Load() != 1 {
					t.Fatalf("payments sent = %d, want 1", payments.Load())
				}
			})
		}
	}
}

func writeBaseUSDCChallenge(t *testing.T, w http.ResponseWriter, resource string) {
	t.Helper()
	write402Challenge(t, w, map[string]any{
		"x402Version": 2,
		"resource":    map[string]any{"url": resource},
		"accepts": []any{map[string]any{
			"scheme":            "exact",
			"network":           x402.NetworkBaseMainnet,
			"asset":             x402.USDCBaseMainnet,
			"amount":            "100000",
			"payTo":             testX402PayTo,
			"maxTimeoutSeconds": 60,
			"extra":             map[string]any{"name": "USD Coin", "version": "2"},
		}},
	})
}
