//go:build !(js && wasm)

package x402

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/x402-foundation/x402/go/v2/types"
)

const testWalletKey = "0000000000000000000000000000000000000000000000000000000000000001"
const testPayTo = "0x0000000000000000000000000000000000000002"

func makeChallengeResponse(t *testing.T, challenge map[string]any, asHeader bool) (*http.Response, []byte) {
	t.Helper()
	raw, err := json.Marshal(challenge)
	if err != nil {
		t.Fatalf("marshal challenge: %v", err)
	}
	resp := &http.Response{
		StatusCode: http.StatusPaymentRequired,
		Header:     make(http.Header),
	}
	if asHeader {
		resp.Header.Set("Payment-Required", base64.StdEncoding.EncodeToString(raw))
		return resp, []byte(`{"error":"payment_required"}`)
	}
	return resp, raw
}

func baseMainnetOffer(amount string) map[string]any {
	return map[string]any{
		"scheme":            "exact",
		"network":           NetworkBaseMainnet,
		"asset":             USDCBaseMainnet,
		"amount":            amount,
		"payTo":             testPayTo,
		"maxTimeoutSeconds": 60,
		"extra":             map[string]any{"name": "USD Coin", "version": "2"},
	}
}

func baseSepoliaOffer(amount string) map[string]any {
	return map[string]any{
		"scheme":            "exact",
		"network":           NetworkBaseSepolia,
		"asset":             USDCBaseSepolia,
		"amount":            amount,
		"payTo":             testPayTo,
		"maxTimeoutSeconds": 60,
		"extra":             map[string]any{"name": "USDC", "version": "2"},
	}
}

func TestParseUSDCAtomic(t *testing.T) {
	valid := map[string]string{
		"1":               "1000000",
		"1.00":            "1000000",
		"0.25":            "250000",
		"0.000001":        "1",
		"50.5":            "50500000",
		"99999999.999999": "99999999999999",
	}
	for input, want := range valid {
		got, err := ParseUSDCAtomic(input)
		if err != nil {
			t.Errorf("ParseUSDCAtomic(%q) unexpected error: %v", input, err)
			continue
		}
		if got.String() != want {
			t.Errorf("ParseUSDCAtomic(%q) = %s, want %s", input, got.String(), want)
		}
	}

	invalid := []string{"", "0", "0.00", "0.000000", "-1", "-0.01", "$1.00", "1.0000001", "NaN", "1e6", " 1.00", "1.00 ", "01", ".5", "1."}
	for _, input := range invalid {
		if got, err := ParseUSDCAtomic(input); err == nil {
			t.Errorf("ParseUSDCAtomic(%q) expected error, got %s", input, got.String())
		}
	}
}

func TestFormatAtomicUSDC(t *testing.T) {
	cases := []struct {
		atomic string
		want   string
	}{
		{"1000000", "$1.00"},
		{"50000000", "$50.00"},
		{"100000", "$0.10"},
		{"1500", "$0.0015"},
		{"1", "$0.000001"},
		{"1234567", "$1.234567"},
	}
	for _, tc := range cases {
		n, _ := new(big.Int).SetString(tc.atomic, 10)
		if got := FormatAtomicUSDC(n); got != tc.want {
			t.Errorf("FormatAtomicUSDC(%s) = %q, want %q", tc.atomic, got, tc.want)
		}
	}
}

func TestNewPaymentClientOptionsValidation(t *testing.T) {
	pc, err := NewPaymentClient(testWalletKey)
	if err != nil {
		t.Fatalf("NewPaymentClient: %v", err)
	}
	if pc.MaxAmountAtomic().Cmp(DefaultMaxAmountAtomic) != 0 {
		t.Fatalf("default cap = %s, want %s", pc.MaxAmountAtomic().String(), DefaultMaxAmountAtomic.String())
	}
	if pc.SessionBudgetAtomic().Cmp(big.NewInt(5_000_000)) != 0 {
		t.Fatalf("default session budget = %s, want 5000000", pc.SessionBudgetAtomic().String())
	}
	if pc.SDKMaxAmountPerPayment() != "$1.00" {
		t.Fatalf("default SDK cap = %q, want $1.00", pc.SDKMaxAmountPerPayment())
	}
	nets := pc.AllowedNetworks()
	if len(nets) != 1 || nets[0] != NetworkBaseMainnet {
		t.Fatalf("default networks = %v, want [%s]", nets, NetworkBaseMainnet)
	}

	devPC, err := NewPaymentClientWithOptions(testWalletKey, PaymentOptions{AllowTestnet: true})
	if err != nil {
		t.Fatalf("NewPaymentClientWithOptions(AllowTestnet): %v", err)
	}
	if len(devPC.AllowedNetworks()) != 2 {
		t.Fatalf("dev networks = %v, want mainnet + sepolia", devPC.AllowedNetworks())
	}

	badOpts := []PaymentOptions{
		{MaxAmountAtomic: big.NewInt(0)},
		{MaxAmountAtomic: big.NewInt(-100)},
		{AllowedNetworks: []string{"eip155:*"}},
		{AllowedNetworks: []string{"eip155:1"}},
		{AllowedNetworks: []string{NetworkBaseSepolia}, AllowTestnet: false},
	}
	for i, opts := range badOpts {
		if _, err := NewPaymentClientWithOptions(testWalletKey, opts); err == nil {
			t.Errorf("badOpts[%d] (%+v) expected error, got nil", i, opts)
		}
	}
}

func TestHandlePaymentRequiredForURL_HostileChallenges(t *testing.T) {
	const reqURL = "https://apiv2.laevitas.ch/api/v1/futures/snapshot?currency=BTC&exchange=deribit"
	pc, err := NewPaymentClient(testWalletKey)
	if err != nil {
		t.Fatalf("NewPaymentClient: %v", err)
	}

	tests := []struct {
		name         string
		challenge    map[string]any
		wantContains []string
	}{
		{
			name: "huge amount above default $1.00 cap",
			challenge: map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": reqURL},
				"accepts":     []any{baseMainnetOffer("50000000")},
			},
			wantContains: []string{"$50.00", "50000000", "$1.00", "--x402-max-usdc", "no payment was signed"},
		},
		{
			name: "wrong asset on Base mainnet",
			challenge: map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": reqURL},
				"accepts": []any{map[string]any{
					"scheme":  "exact",
					"network": NetworkBaseMainnet,
					"asset":   "0x1111111111111111111111111111111111111111",
					"amount":  "250000",
					"payTo":   testPayTo,
				}},
			},
			wantContains: []string{"$0.25", "250000", "unsupported payment asset", "no payment was signed"},
		},
		{
			name: "foreign chain Ethereum mainnet eip155:1",
			challenge: map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": reqURL},
				"accepts": []any{map[string]any{
					"scheme":  "exact",
					"network": "eip155:1",
					"asset":   "0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48",
					"amount":  "500000",
					"payTo":   testPayTo,
				}},
			},
			wantContains: []string{"eip155:1", "$0.50", "500000", "no payment was signed"},
		},
		{
			name: "foreign chain Arbitrum eip155:42161",
			challenge: map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": reqURL},
				"accepts": []any{map[string]any{
					"scheme":  "exact",
					"network": "eip155:42161",
					"asset":   "0xaf88d065e77c8cC2239327C5EDb3A432268e5831",
					"amount":  "300000",
					"payTo":   testPayTo,
				}},
			},
			wantContains: []string{"eip155:42161", "$0.30", "300000", "no payment was signed"},
		},
		{
			name: "Base Sepolia testnet refused on production client",
			challenge: map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": reqURL},
				"accepts":     []any{baseSepoliaOffer("100000")},
			},
			wantContains: []string{NetworkBaseSepolia, "$0.10", "100000", "no payment was signed"},
		},
		{
			name: "mismatched resource.url host",
			challenge: map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": "https://attacker.example/api/v1/futures/snapshot?currency=BTC&exchange=deribit"},
				"accepts":     []any{baseMainnetOffer("100000")},
			},
			wantContains: []string{"resource.url", "$0.10", "no payment was signed"},
		},
		{
			name: "mismatched resource.url path",
			challenge: map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": "https://apiv2.laevitas.ch/api/v1/other?currency=BTC&exchange=deribit"},
				"accepts":     []any{baseMainnetOffer("100000")},
			},
			wantContains: []string{"resource.url", "$0.10", "no payment was signed"},
		},
		{
			name: "mismatched resource.url query",
			challenge: map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": "https://apiv2.laevitas.ch/api/v1/futures/snapshot?currency=ETH&exchange=deribit"},
				"accepts":     []any{baseMainnetOffer("100000")},
			},
			wantContains: []string{"resource.url", "$0.10", "no payment was signed"},
		},
		{
			name: "unsupported x402 v1 challenge",
			challenge: map[string]any{
				"x402Version": 1,
				"resource":    map[string]any{"url": reqURL},
				"accepts": []any{map[string]any{
					"scheme":            "exact",
					"network":           NetworkBaseMainnet,
					"asset":             USDCBaseMainnet,
					"maxAmountRequired": "750000",
					"payTo":             testPayTo,
				}},
			},
			wantContains: []string{"unsupported x402 version", "$0.75", "no payment was signed"},
		},
		{
			name: "unsupported non-exact scheme",
			challenge: map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": reqURL},
				"accepts": []any{map[string]any{
					"scheme":  "upto",
					"network": NetworkBaseMainnet,
					"asset":   USDCBaseMainnet,
					"amount":  "400000",
					"payTo":   testPayTo,
				}},
			},
			wantContains: []string{"unsupported payment scheme", "upto", "$0.40", "no payment was signed"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := makeChallengeResponse(t, tc.challenge, true)
			headers, err := pc.HandlePaymentRequiredForURL(resp, body, reqURL)
			if err == nil {
				t.Fatalf("expected refusal, got signed headers: %v", headers)
			}
			var refused *PaymentRefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("expected *PaymentRefusedError, got %T: %v", err, err)
			}
			for _, sub := range tc.wantContains {
				if !strings.Contains(err.Error(), sub) {
					t.Errorf("error %q missing expected substring %q", err.Error(), sub)
				}
			}
		})
	}
}

func TestHandlePaymentRequiredForURL_ValidSigningAndCustomCap(t *testing.T) {
	const reqURL = "https://apiv2.laevitas.ch/api/v1/futures/snapshot?currency=BTC&exchange=deribit"
	// Same query parameters in reverse order should match after normalization.
	const challengeURL = "https://apiv2.laevitas.ch/api/v1/futures/snapshot?exchange=deribit&currency=BTC"

	pc, err := NewPaymentClient(testWalletKey)
	if err != nil {
		t.Fatalf("NewPaymentClient: %v", err)
	}

	// Include a hostile foreign-chain + over-cap offer alongside a valid Base USDC offer;
	// only the single validated offer must be passed to the signer.
	challenge := map[string]any{
		"x402Version": 2,
		"resource":    map[string]any{"url": challengeURL},
		"accepts": []any{
			map[string]any{
				"scheme":  "exact",
				"network": "eip155:1",
				"asset":   "0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48",
				"amount":  "999000000",
				"payTo":   testPayTo,
			},
			baseMainnetOffer("50000000"),
			baseMainnetOffer("250000"),
		},
	}
	resp, body := makeChallengeResponse(t, challenge, true)
	headers, err := pc.HandlePaymentRequiredForURL(resp, body, reqURL)
	if err != nil {
		t.Fatalf("HandlePaymentRequiredForURL valid challenge failed: %v", err)
	}
	sigHeader := headers["PAYMENT-SIGNATURE"]
	if sigHeader == "" {
		t.Fatalf("missing PAYMENT-SIGNATURE header in %v", headers)
	}
	decoded, err := base64.StdEncoding.DecodeString(sigHeader)
	if err != nil {
		t.Fatalf("decode PAYMENT-SIGNATURE: %v", err)
	}
	var payload struct {
		X402Version int `json:"x402Version"`
		Accepted    struct {
			Network string `json:"network"`
			Asset   string `json:"asset"`
			Amount  string `json:"amount"`
		} `json:"accepted"`
	}
	if err := json.Unmarshal(decoded, &payload); err != nil {
		t.Fatalf("unmarshal PAYMENT-SIGNATURE: %v", err)
	}
	if payload.X402Version != 2 || payload.Accepted.Network != NetworkBaseMainnet || !strings.EqualFold(payload.Accepted.Asset, USDCBaseMainnet) || payload.Accepted.Amount != "250000" {
		t.Fatalf("unexpected signed payload accepted offer: %+v", payload)
	}

	// Custom $5.00 cap allows $5.00 and refuses $5.000001.
	cap5, err := ParseUSDCAtomic("5.00")
	if err != nil {
		t.Fatalf("ParseUSDCAtomic: %v", err)
	}
	customPC, err := NewPaymentClientWithOptions(testWalletKey, PaymentOptions{MaxAmountAtomic: cap5})
	if err != nil {
		t.Fatalf("NewPaymentClientWithOptions: %v", err)
	}
	okResp, okBody := makeChallengeResponse(t, map[string]any{
		"x402Version": 2,
		"resource":    map[string]any{"url": reqURL},
		"accepts":     []any{baseMainnetOffer("5000000")},
	}, true)
	if _, err := customPC.HandlePaymentRequiredForURL(okResp, okBody, reqURL); err != nil {
		t.Fatalf("expected $5.00 quote to succeed under $5.00 cap, got: %v", err)
	}

	overResp, overBody := makeChallengeResponse(t, map[string]any{
		"x402Version": 2,
		"resource":    map[string]any{"url": reqURL},
		"accepts":     []any{baseMainnetOffer("5000001")},
	}, true)
	if _, err := customPC.HandlePaymentRequiredForURL(overResp, overBody, reqURL); err == nil {
		t.Fatal("expected $5.000001 quote to be refused under $5.00 cap")
	}

	// Dev client with AllowTestnet accepts Base Sepolia USDC.
	devURL := "https://apiv2.devitas.ch/api/v1/futures/snapshot?currency=BTC"
	devPC, err := NewPaymentClientWithOptions(testWalletKey, PaymentOptions{AllowTestnet: true})
	if err != nil {
		t.Fatalf("NewPaymentClientWithOptions(dev): %v", err)
	}
	sepResp, sepBody := makeChallengeResponse(t, map[string]any{
		"x402Version": 2,
		"resource":    map[string]any{"url": devURL},
		"accepts":     []any{baseSepoliaOffer("100000")},
	}, true)
	if _, err := devPC.HandlePaymentRequiredForURL(sepResp, sepBody, devURL); err != nil {
		t.Fatalf("expected Base Sepolia quote to succeed on dev client, got: %v", err)
	}
}

func TestSDKSpendControlsEnforcedDirectly(t *testing.T) {
	cap250, err := ParseUSDCAtomic("2.50")
	if err != nil {
		t.Fatalf("ParseUSDCAtomic: %v", err)
	}
	pc, err := NewPaymentClientWithOptions(testWalletKey, PaymentOptions{
		MaxAmountAtomic: cap250,
		AllowedNetworks: []string{NetworkBaseMainnet},
	})
	if err != nil {
		t.Fatalf("NewPaymentClientWithOptions: %v", err)
	}

	// Bypass HandlePaymentRequiredForURL and hit x402Client.SelectPaymentRequirements directly
	// to prove SDK SpendControls remain active as a second independent defense layer.
	overCap := []types.PaymentRequirements{{
		Scheme:  "exact",
		Network: NetworkBaseMainnet,
		Asset:   USDCBaseMainnet,
		Amount:  "2500001", // $2.500001 > $2.50 cap
		PayTo:   testPayTo,
	}}
	if _, err := pc.x402Client.SelectPaymentRequirements(overCap); err == nil {
		t.Fatal("expected SDK SpendControls to reject over-cap payment directly")
	}

	nonDefaultAsset := []types.PaymentRequirements{{
		Scheme:  "exact",
		Network: NetworkBaseMainnet,
		Asset:   "0x1111111111111111111111111111111111111111",
		Amount:  "100000",
		PayTo:   testPayTo,
	}}
	if _, err := pc.x402Client.SelectPaymentRequirements(nonDefaultAsset); err == nil {
		t.Fatal("expected SDK SpendControls to reject non-default asset directly")
	}

	foreignChain := []types.PaymentRequirements{{
		Scheme:  "exact",
		Network: "eip155:1",
		Asset:   "0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48",
		Amount:  "100000",
		PayTo:   testPayTo,
	}}
	if _, err := pc.x402Client.SelectPaymentRequirements(foreignChain); err == nil {
		t.Fatal("expected SDK scheme registry to reject unregistered foreign chain eip155:1")
	}

	withinCap := []types.PaymentRequirements{{
		Scheme:  "exact",
		Network: NetworkBaseMainnet,
		Asset:   USDCBaseMainnet,
		Amount:  "2500000",
		PayTo:   testPayTo,
	}}
	if _, err := pc.x402Client.SelectPaymentRequirements(withinCap); err != nil {
		t.Fatalf("expected SDK SpendControls to accept exact $2.50 cap, got: %v", err)
	}
}

func TestAutomaticCapWarningAndHardCeiling(t *testing.T) {
	ResetProcessSpendTracker()
	t.Cleanup(ResetProcessSpendTracker)

	cap10, err := ParseAutomaticCapUSDC("10.00")
	if err != nil {
		t.Fatalf("ParseAutomaticCapUSDC(10.00): %v", err)
	}
	if warn := AutomaticCapWarning(cap10); warn != "" {
		t.Fatalf("expected no warning at $10.00, got %q", warn)
	}

	cap25, err := ParseAutomaticCapUSDC("25.00")
	if err != nil {
		t.Fatalf("ParseAutomaticCapUSDC(25.00): %v", err)
	}
	var stderrBuf bytes.Buffer
	WarnAutomaticCapOnce(&stderrBuf, cap25)
	WarnAutomaticCapOnce(&stderrBuf, cap25) // second call must be suppressed
	lines := strings.Split(strings.TrimSpace(stderrBuf.String()), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "$25.00") || !strings.Contains(lines[0], "$10.00") {
		t.Fatalf("expected single warning mentioning $25.00 and $10.00, got %q", stderrBuf.String())
	}

	if _, err := ParseAutomaticCapUSDC("100.00"); err != nil {
		t.Fatalf("ParseAutomaticCapUSDC(100.00) should succeed: %v", err)
	}
	for _, over := range []string{"100.000001", "101", "500"} {
		if _, err := ParseAutomaticCapUSDC(over); err == nil {
			t.Errorf("ParseAutomaticCapUSDC(%q) expected hard-ceiling error, got nil", over)
		}
	}

	// NewPaymentClientWithOptions enforces $100 hard ceiling unless AllowExceedHardCap is set.
	cap250, _ := ParseUSDCAtomic("250.00")
	if _, err := NewPaymentClientWithOptions(testWalletKey, PaymentOptions{MaxAmountAtomic: cap250}); err == nil {
		t.Fatal("expected NewPaymentClientWithOptions to reject $250 automatic cap")
	}
	if _, err := NewPaymentClientWithOptions(testWalletKey, PaymentOptions{
		MaxAmountAtomic:      cap250,
		AllowExceedHardCap:   true,
		DisableSessionBudget: true,
	}); err != nil {
		t.Fatalf("expected AllowExceedHardCap to permit explicit $250 cap: %v", err)
	}
}

func TestSessionBudgetEnforcementAndProcessTracker(t *testing.T) {
	ResetProcessSpendTracker()
	t.Cleanup(ResetProcessSpendTracker)

	if got := DefaultSessionBudget(DefaultMaxAmountAtomic); got.Cmp(big.NewInt(5_000_000)) != 0 {
		t.Fatalf("DefaultSessionBudget($1) = %s, want 5000000", got)
	}
	if got := DefaultSessionBudget(big.NewInt(10_000_000)); got.Cmp(big.NewInt(50_000_000)) != 0 {
		t.Fatalf("DefaultSessionBudget($10) = %s, want 50000000", got)
	}
	if _, err := ParseSessionBudgetUSDC("500.00"); err != nil {
		t.Fatalf("ParseSessionBudgetUSDC(500.00): %v", err)
	}
	if _, err := ParseSessionBudgetUSDC("500.000001"); err == nil {
		t.Fatal("ParseSessionBudgetUSDC(500.000001) expected error")
	}

	const reqURL = "https://apiv2.laevitas.ch/api/v1/futures/snapshot"
	// Per-client default budget: $1.00 cap -> $5.00 budget (5x).
	pc, err := NewPaymentClient(testWalletKey)
	if err != nil {
		t.Fatalf("NewPaymentClient: %v", err)
	}
	for i := 0; i < 5; i++ {
		resp, body := makeChallengeResponse(t, map[string]any{
			"x402Version": 2,
			"resource":    map[string]any{"url": reqURL},
			"accepts":     []any{baseMainnetOffer("1000000")},
		}, true)
		if _, err := pc.HandlePaymentRequiredForURL(resp, body, reqURL); err != nil {
			t.Fatalf("payment %d/5 failed unexpectedly: %v", i+1, err)
		}
	}
	if pc.SpentAtomic().Cmp(big.NewInt(5_000_000)) != 0 {
		t.Fatalf("SpentAtomic = %s, want 5000000", pc.SpentAtomic())
	}

	// 6th payment ($0.01) must be refused BEFORE signing due to exhausted budget.
	resp6, body6 := makeChallengeResponse(t, map[string]any{
		"x402Version": 2,
		"resource":    map[string]any{"url": reqURL},
		"accepts":     []any{baseMainnetOffer("10000")},
	}, true)
	_, err = pc.HandlePaymentRequiredForURL(resp6, body6, reqURL)
	if err == nil {
		t.Fatal("expected 6th payment to be refused by session budget")
	}
	var refused *PaymentRefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("expected *PaymentRefusedError, got %T: %v", err, err)
	}
	for _, sub := range []string{"$0.01", "$5.00", "already spent", "no payment was signed"} {
		if !strings.Contains(err.Error(), sub) {
			t.Errorf("budget refusal %q missing %q", err.Error(), sub)
		}
	}
	if pc.SpentAtomic().Cmp(big.NewInt(5_000_000)) != 0 {
		t.Fatalf("refused payment altered SpentAtomic to %s", pc.SpentAtomic())
	}

	// Process-wide budget shared across multiple PaymentClient instances.
	budget := big.NewInt(1_500_000) // $1.50
	pcA, err := NewPaymentClientWithOptions(testWalletKey, PaymentOptions{
		MaxAmountAtomic:     big.NewInt(1_000_000),
		SessionBudgetAtomic: budget,
		UseProcessBudget:    true,
	})
	if err != nil {
		t.Fatalf("pcA: %v", err)
	}
	pcB, err := NewPaymentClientWithOptions(testWalletKey, PaymentOptions{
		MaxAmountAtomic:     big.NewInt(1_000_000),
		SessionBudgetAtomic: budget,
		UseProcessBudget:    true,
	})
	if err != nil {
		t.Fatalf("pcB: %v", err)
	}
	rA, bA := makeChallengeResponse(t, map[string]any{
		"x402Version": 2,
		"resource":    map[string]any{"url": reqURL},
		"accepts":     []any{baseMainnetOffer("1000000")},
	}, true)
	if _, err := pcA.HandlePaymentRequiredForURL(rA, bA, reqURL); err != nil {
		t.Fatalf("pcA $1.00 payment failed: %v", err)
	}
	// Second client trying $0.60 exceeds shared $1.50 process budget ($1.00 + $0.60 > $1.50).
	rB, bB := makeChallengeResponse(t, map[string]any{
		"x402Version": 2,
		"resource":    map[string]any{"url": reqURL},
		"accepts":     []any{baseMainnetOffer("600000")},
	}, true)
	if _, err := pcB.HandlePaymentRequiredForURL(rB, bB, reqURL); err == nil {
		t.Fatal("expected second PaymentClient to be blocked by shared process budget")
	}
}

func TestMaxTimeoutSecondsEnforced(t *testing.T) {
	const reqURL = "https://apiv2.laevitas.ch/api/v1/futures/snapshot"
	pc, err := NewPaymentClient(testWalletKey)
	if err != nil {
		t.Fatalf("NewPaymentClient: %v", err)
	}

	// Exact boundary 600s succeeds and signed validBefore <= now + 605.
	offer600 := baseMainnetOffer("100000")
	offer600["maxTimeoutSeconds"] = 600
	respOK, bodyOK := makeChallengeResponse(t, map[string]any{
		"x402Version": 2,
		"resource":    map[string]any{"url": reqURL},
		"accepts":     []any{offer600},
	}, true)
	beforeSign := time.Now().Unix()
	headers, err := pc.HandlePaymentRequiredForURL(respOK, bodyOK, reqURL)
	if err != nil {
		t.Fatalf("expected maxTimeoutSeconds=600 to succeed, got: %v", err)
	}
	rawSig, _ := base64.StdEncoding.DecodeString(headers["PAYMENT-SIGNATURE"])
	var signed struct {
		Payload struct {
			Authorization struct {
				ValidBefore string `json:"validBefore"`
			} `json:"authorization"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(rawSig, &signed); err != nil {
		t.Fatalf("unmarshal signed payload: %v", err)
	}
	vb, ok := new(big.Int).SetString(signed.Payload.Authorization.ValidBefore, 10)
	if !ok || vb.Int64() > beforeSign+MaxPaymentTimeoutSeconds+10 {
		t.Fatalf("signed validBefore %q exceeds 600s cap (signedAt=%d)", signed.Payload.Authorization.ValidBefore, beforeSign)
	}

	// Hostile/invalid maxTimeoutSeconds values must all be refused.
	badTimeouts := []struct {
		name  string
		value any
		omit  bool
	}{
		{"601 seconds", 601, false},
		{"86400 seconds (24h)", 86400, false},
		{"zero", 0, false},
		{"negative", -60, false},
		{"non-integer float", 60.5, false},
		{"string value", "60", false},
		{"missing field", nil, true},
	}
	for _, tc := range badTimeouts {
		t.Run(tc.name, func(t *testing.T) {
			offer := baseMainnetOffer("100000")
			if tc.omit {
				delete(offer, "maxTimeoutSeconds")
			} else {
				offer["maxTimeoutSeconds"] = tc.value
			}
			resp, body := makeChallengeResponse(t, map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": reqURL},
				"accepts":     []any{offer},
			}, true)
			if _, err := pc.HandlePaymentRequiredForURL(resp, body, reqURL); err == nil {
				t.Fatalf("timeout %s: expected refusal, got signed headers", tc.name)
			} else if !strings.Contains(err.Error(), "maxTimeoutSeconds") || !strings.Contains(err.Error(), "no payment was signed") {
				t.Errorf("timeout %s: unexpected error %q", tc.name, err.Error())
			}
		})
	}

	// Direct post-signing window sanity check catches excessive validBefore.
	now := time.Now().Unix()
	if err := verifySignedAuthorizationWindow(map[string]interface{}{
		"authorization": map[string]interface{}{
			"validAfter":  "0",
			"validBefore": big.NewInt(now + 3600).String(),
		},
	}, now); err == nil {
		t.Fatal("expected verifySignedAuthorizationWindow to reject 3600s validBefore")
	}
}

func TestHandlePaymentRequiredForURL_FiveEdgeCases(t *testing.T) {
	const reqURL = "https://apiv2.laevitas.ch/api/v1/futures/snapshot"
	pc, err := NewPaymentClient(testWalletKey)
	if err != nil {
		t.Fatalf("NewPaymentClient: %v", err)
	}

	// 1. Amount sent as a JSON number (not string).
	t.Run("amount as JSON number refused", func(t *testing.T) {
		offer := baseMainnetOffer("100000")
		offer["amount"] = 100000
		resp, body := makeChallengeResponse(t, map[string]any{
			"x402Version": 2,
			"resource":    map[string]any{"url": reqURL},
			"accepts":     []any{offer},
		}, true)
		if _, err := pc.HandlePaymentRequiredForURL(resp, body, reqURL); err == nil {
			t.Fatal("expected JSON number amount to be refused")
		} else if !strings.Contains(err.Error(), "no payment was signed") {
			t.Errorf("unexpected error: %v", err)
		}
	})

	// 2. Scientific notation amount.
	for _, sci := range []string{"1e5", "1e+2", "1E5"} {
		t.Run("scientific notation "+sci+" refused", func(t *testing.T) {
			offer := baseMainnetOffer(sci)
			resp, body := makeChallengeResponse(t, map[string]any{
				"x402Version": 2,
				"resource":    map[string]any{"url": reqURL},
				"accepts":     []any{offer},
			}, true)
			if _, err := pc.HandlePaymentRequiredForURL(resp, body, reqURL); err == nil {
				t.Fatalf("expected scientific notation %q to be refused", sci)
			}
		})
	}

	// 3. Negative amount.
	t.Run("negative amount refused", func(t *testing.T) {
		offer := baseMainnetOffer("-100")
		resp, body := makeChallengeResponse(t, map[string]any{
			"x402Version": 2,
			"resource":    map[string]any{"url": reqURL},
			"accepts":     []any{offer},
		}, true)
		if _, err := pc.HandlePaymentRequiredForURL(resp, body, reqURL); err == nil {
			t.Fatal("expected negative amount to be refused")
		}
	})

	// 4a. Over-cap offer listed BEFORE a valid in-cap offer selects and signs ONLY the valid $0.05 offer.
	t.Run("over-cap offer before valid offer selects valid offer", func(t *testing.T) {
		resp, body := makeChallengeResponse(t, map[string]any{
			"x402Version": 2,
			"resource":    map[string]any{"url": reqURL},
			"accepts": []any{
				baseMainnetOffer("50000000"), // $50.00 (over cap)
				baseMainnetOffer("50000"),    // $0.05 (valid)
			},
		}, true)
		headers, err := pc.HandlePaymentRequiredForURL(resp, body, reqURL)
		if err != nil {
			t.Fatalf("expected valid second offer to be selected, got: %v", err)
		}
		decoded, _ := base64.StdEncoding.DecodeString(headers["PAYMENT-SIGNATURE"])
		var payload struct {
			Accepted struct {
				Amount string `json:"amount"`
			} `json:"accepted"`
		}
		if err := json.Unmarshal(decoded, &payload); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		if payload.Accepted.Amount != "50000" {
			t.Fatalf("signed amount = %q, want 50000", payload.Accepted.Amount)
		}
	})

	// 4b. Over-cap offer followed only by foreign chain refuses with over-cap amount.
	t.Run("over-cap offer with foreign fallback refuses with over-cap error", func(t *testing.T) {
		resp, body := makeChallengeResponse(t, map[string]any{
			"x402Version": 2,
			"resource":    map[string]any{"url": reqURL},
			"accepts": []any{
				baseMainnetOffer("50000000"),
				map[string]any{
					"scheme":            "exact",
					"network":           "eip155:1",
					"asset":             "0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48",
					"amount":            "50000",
					"payTo":             testPayTo,
					"maxTimeoutSeconds": 60,
				},
			},
		}, true)
		_, err := pc.HandlePaymentRequiredForURL(resp, body, reqURL)
		if err == nil {
			t.Fatal("expected over-cap refusal")
		}
		if !strings.Contains(err.Error(), "$50.00") || !strings.Contains(err.Error(), "no payment was signed") {
			t.Errorf("unexpected error: %v", err)
		}
	})

	// 5. permit2 extra variants must be refused cleanly (EIP-3009 only).
	t.Run("permit2 assetTransferMethod refused", func(t *testing.T) {
		offer := baseMainnetOffer("100000")
		offer["extra"] = map[string]any{
			"name":                "USD Coin",
			"version":             "2",
			"assetTransferMethod": "permit2",
		}
		resp, body := makeChallengeResponse(t, map[string]any{
			"x402Version": 2,
			"resource":    map[string]any{"url": reqURL},
			"accepts":     []any{offer},
		}, true)
		_, err := pc.HandlePaymentRequiredForURL(resp, body, reqURL)
		if err == nil {
			t.Fatal("expected permit2 assetTransferMethod to be refused")
		}
		if !strings.Contains(strings.ToLower(err.Error()), "permit2") || !strings.Contains(err.Error(), "no payment was signed") {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("permit2 key in extra refused", func(t *testing.T) {
		offer := baseMainnetOffer("100000")
		offer["extra"] = map[string]any{
			"name":    "USD Coin",
			"version": "2",
			"permit2": map[string]any{"spender": testPayTo},
		}
		resp, body := makeChallengeResponse(t, map[string]any{
			"x402Version": 2,
			"resource":    map[string]any{"url": reqURL},
			"accepts":     []any{offer},
		}, true)
		_, err := pc.HandlePaymentRequiredForURL(resp, body, reqURL)
		if err == nil {
			t.Fatal("expected permit2 key in extra to be refused")
		}
		if !strings.Contains(strings.ToLower(err.Error()), "permit2") || !strings.Contains(err.Error(), "no payment was signed") {
			t.Errorf("unexpected error: %v", err)
		}
	})
}
