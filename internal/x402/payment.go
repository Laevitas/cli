package x402

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strings"

	x402sdk "github.com/x402-foundation/x402/go/v2"
	x402http "github.com/x402-foundation/x402/go/v2/http"
	evmclient "github.com/x402-foundation/x402/go/v2/mechanisms/evm/exact/client"
	evmsigner "github.com/x402-foundation/x402/go/v2/signers/evm"
)

const (
	// NetworkBaseMainnet is the CAIP-2 identifier for Base mainnet.
	NetworkBaseMainnet = "eip155:8453"
	// NetworkBaseSepolia is the CAIP-2 identifier for Base Sepolia testnet.
	NetworkBaseSepolia = "eip155:84532"

	// USDCBaseMainnet is the canonical USDC ERC-20 contract on Base mainnet.
	USDCBaseMainnet = "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913"
	// USDCBaseSepolia is the canonical USDC ERC-20 contract on Base Sepolia.
	USDCBaseSepolia = "0x036cbd53842c5426634e7929541ec2318f3dcf7e"

	// DefaultMaxUSDC is the default per-payment USDC cap for automatic 402 flows.
	DefaultMaxUSDC = "1.00"
	// DefaultMaxAmountAtomic is DefaultMaxUSDC in 6-decimal atomic USDC units ($1.00).
	DefaultMaxAmountAtomic int64 = 1_000_000
)

var (
	usdcDecimalPattern  = regexp.MustCompile(`^(0|[1-9][0-9]{0,7})(\.[0-9]{1,6})?$`)
	atomicAmountPattern = regexp.MustCompile(`^\d+$`)
	evmAddressPattern   = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)

	canonicalUSDCByNetwork = map[string]string{
		NetworkBaseMainnet: USDCBaseMainnet,
		NetworkBaseSepolia: USDCBaseSepolia,
	}
)

// PaymentRefusedError is returned when a 402 payment challenge fails pre-signing
// security validation (amount cap, asset, chain, scheme, version, or resource URL).
// No payment signature is ever produced when this error is returned.
type PaymentRefusedError struct {
	Reason string
}

func (e *PaymentRefusedError) Error() string {
	return e.Reason
}

// PaymentOptions configures x402 signing constraints.
type PaymentOptions struct {
	// MaxAmountAtomic caps any single payment in 6-decimal atomic USDC units.
	// Nil defaults to DefaultMaxAmountAtomic ($1.00 = 1_000_000).
	// A non-nil value <= 0 is rejected.
	MaxAmountAtomic *big.Int

	// AllowTestnet enables Base Sepolia (eip155:84532) alongside Base mainnet.
	// Must remain false for production origins.
	AllowTestnet bool

	// AllowedNetworks optionally pins the exact Base CAIP-2 networks allowed for
	// signing (must be a subset of eip155:8453 and, when AllowTestnet is true,
	// eip155:84532). Wildcards and foreign networks are rejected.
	AllowedNetworks []string
}

// PaymentClient wraps the x402 SDK for creating verified, spend-capped Base USDC payments.
type PaymentClient struct {
	x402Client          *x402sdk.X402Client
	httpClient          *x402http.HTTPClient
	address             string // wallet address derived from private key
	maxAmountAtomic     *big.Int
	sdkMaxAmountPerPay  string
	allowedNetworks     []string
	allowedNetworkIndex map[string]bool
}

// ParseUSDCAtomic parses a strict positive decimal USDC string (up to 6 fractional
// digits, e.g. "1", "1.00", "0.25", "0.000001") into 6-decimal atomic units.
func ParseUSDCAtomic(value string) (*big.Int, error) {
	if !usdcDecimalPattern.MatchString(value) {
		return nil, fmt.Errorf("must be a positive decimal with at most six fractional digits")
	}
	parts := strings.Split(value, ".")
	fraction := ""
	if len(parts) == 2 {
		fraction = parts[1]
	}
	n, ok := new(big.Int).SetString(parts[0]+fraction+strings.Repeat("0", 6-len(fraction)), 10)
	if !ok || n.Sign() <= 0 {
		return nil, fmt.Errorf("must be greater than zero")
	}
	return n, nil
}

// FormatAtomicUSDC formats 6-decimal atomic USDC units into a human-readable
// USD string (e.g. 1000000 -> "$1.00", 50000000 -> "$50.00", 1 -> "$0.000001")
// that also round-trips losslessly through x402 SDK SpendControls.MaxAmountPerPayment.
func FormatAtomicUSDC(atomic *big.Int) string {
	if atomic == nil {
		return "$0.00"
	}
	neg := atomic.Sign() < 0
	abs := new(big.Int).Abs(atomic)
	scale := big.NewInt(1_000_000)
	whole, rem := new(big.Int).QuoRem(abs, scale, new(big.Int))
	frac := fmt.Sprintf("%06d", rem.Int64())
	frac = strings.TrimRight(frac, "0")
	if len(frac) < 2 {
		frac += strings.Repeat("0", 2-len(frac))
	}
	prefix := "$"
	if neg {
		prefix = "-$"
	}
	return prefix + whole.String() + "." + frac
}

// NewPaymentClient creates a payment client with safe production defaults:
// Base mainnet (eip155:8453) only and a $1.00 USDC per-payment cap.
func NewPaymentClient(privateKeyHex string) (*PaymentClient, error) {
	return NewPaymentClientWithOptions(privateKeyHex, PaymentOptions{})
}

// NewPaymentClientWithOptions creates a payment client with explicit cap and
// Base network allowlist constraints enforced both before signing and inside the SDK.
func NewPaymentClientWithOptions(privateKeyHex string, opts PaymentOptions) (*PaymentClient, error) {
	maxCap := big.NewInt(DefaultMaxAmountAtomic)
	if opts.MaxAmountAtomic != nil {
		if opts.MaxAmountAtomic.Sign() <= 0 {
			return nil, fmt.Errorf("x402 max payment amount must be greater than zero")
		}
		maxCap = new(big.Int).Set(opts.MaxAmountAtomic)
	}

	networks, networkIndex, err := resolveAllowedNetworks(opts)
	if err != nil {
		return nil, err
	}

	signer, err := evmsigner.NewClientSignerFromPrivateKey(privateKeyHex)
	if err != nil {
		return nil, fmt.Errorf("invalid wallet key: %w", err)
	}

	sdkCap := FormatAtomicUSDC(maxCap)
	client := x402sdk.Newx402Client(x402sdk.WithSpendControls(x402sdk.SpendControls{
		MaxAmountPerPayment: sdkCap,
	}))

	// Keep the RPC config nil: passing an RPC config allows the SDK to query
	// token allowances and sign unlimited on-chain Permit2 approvals.
	scheme := evmclient.NewExactEvmScheme(signer, nil)
	for _, network := range networks {
		client.Register(x402sdk.Network(network), scheme)
	}

	httpClient := x402http.NewClient(client)

	return &PaymentClient{
		x402Client:          client,
		httpClient:          httpClient,
		address:             signer.Address(),
		maxAmountAtomic:     maxCap,
		sdkMaxAmountPerPay:  sdkCap,
		allowedNetworks:     networks,
		allowedNetworkIndex: networkIndex,
	}, nil
}

func resolveAllowedNetworks(opts PaymentOptions) ([]string, map[string]bool, error) {
	if len(opts.AllowedNetworks) == 0 {
		networks := []string{NetworkBaseMainnet}
		idx := map[string]bool{NetworkBaseMainnet: true}
		if opts.AllowTestnet {
			networks = append(networks, NetworkBaseSepolia)
			idx[NetworkBaseSepolia] = true
		}
		return networks, idx, nil
	}

	networks := make([]string, 0, len(opts.AllowedNetworks))
	idx := make(map[string]bool, len(opts.AllowedNetworks))
	for _, raw := range opts.AllowedNetworks {
		switch raw {
		case NetworkBaseMainnet:
		case NetworkBaseSepolia:
			if !opts.AllowTestnet {
				return nil, nil, fmt.Errorf("network %q is not allowed unless testnet is enabled", raw)
			}
		default:
			return nil, nil, fmt.Errorf("unsupported x402 network %q: only Base networks are allowed", raw)
		}
		if !idx[raw] {
			idx[raw] = true
			networks = append(networks, raw)
		}
	}
	return networks, idx, nil
}

// Address returns the EVM wallet address derived from the private key.
func (pc *PaymentClient) Address() string {
	return pc.address
}

// MaxAmountAtomic returns a copy of the configured per-payment cap in atomic USDC units.
func (pc *PaymentClient) MaxAmountAtomic() *big.Int {
	return new(big.Int).Set(pc.maxAmountAtomic)
}

// SDKMaxAmountPerPayment returns the MaxAmountPerPayment string passed to x402 SDK SpendControls.
func (pc *PaymentClient) SDKMaxAmountPerPayment() string {
	return pc.sdkMaxAmountPerPay
}

// AllowedNetworks returns a copy of the CAIP-2 Base networks registered on this client.
func (pc *PaymentClient) AllowedNetworks() []string {
	out := make([]string, len(pc.allowedNetworks))
	copy(out, pc.allowedNetworks)
	return out
}

// HandlePaymentRequiredForURL validates a 402 challenge against requestURL and
// this client's Base USDC + spend-cap policy before delegating ONLY the single
// verified offer to the x402 SDK signer.
func (pc *PaymentClient) HandlePaymentRequiredForURL(resp *http.Response, body []byte, requestURL string) (map[string]string, error) {
	challengeBytes, err := extractChallengeBytes(resp, body)
	if err != nil {
		return nil, err
	}

	filteredBody, err := pc.validateAndFilterChallenge(challengeBytes, requestURL)
	if err != nil {
		return nil, err
	}

	// Pass ONLY the single validated offer via Payment-Required header so the SDK
	// can never select a different unvalidated offer.
	headers := map[string]string{
		"Payment-Required": base64.StdEncoding.EncodeToString(filteredBody),
	}

	paymentRequired, err := pc.httpClient.GetPaymentRequiredResponse(headers, filteredBody)
	if err != nil {
		return nil, fmt.Errorf("parsing payment requirements: %w", err)
	}

	selected, err := pc.x402Client.SelectPaymentRequirements(paymentRequired.Accepts)
	if err != nil {
		return nil, fmt.Errorf("no supported payment scheme: %w", err)
	}

	ctx := context.Background()
	payload, err := pc.x402Client.CreatePaymentPayload(
		ctx,
		selected,
		paymentRequired.Resource,
		paymentRequired.Extensions,
	)
	if err != nil {
		return nil, fmt.Errorf("creating payment: %w", err)
	}

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encoding payment: %w", err)
	}

	paymentHeaders, err := pc.httpClient.EncodePaymentSignatureHeader(payloadBytes)
	if err != nil {
		return nil, fmt.Errorf("encoding payment header: %w", err)
	}

	return paymentHeaders, nil
}

func extractChallengeBytes(resp *http.Response, body []byte) ([]byte, error) {
	if resp != nil {
		if header := strings.TrimSpace(resp.Header.Get("Payment-Required")); header != "" {
			decoded, err := base64.StdEncoding.DecodeString(header)
			if err != nil {
				return nil, &PaymentRefusedError{
					Reason: "invalid Payment-Required header encoding; no payment was signed",
				}
			}
			return decoded, nil
		}
	}
	if len(body) == 0 {
		return nil, &PaymentRefusedError{
			Reason: "empty 402 payment challenge; no payment was signed",
		}
	}
	return body, nil
}

func (pc *PaymentClient) validateAndFilterChallenge(challengeBytes []byte, requestURL string) ([]byte, error) {
	var required map[string]any
	if err := json.Unmarshal(challengeBytes, &required); err != nil || required == nil {
		return nil, &PaymentRefusedError{
			Reason: "invalid x402 payment challenge JSON; no payment was signed",
		}
	}

	accepts, _ := required["accepts"].([]any)
	amountSummary := quotedAmountNote(accepts)

	ver, ok := required["x402Version"].(float64)
	if !ok || ver != 2 {
		return nil, &PaymentRefusedError{
			Reason: fmt.Sprintf("unsupported x402 version %v%s (only x402 v2 is supported); no payment was signed", required["x402Version"], amountSummary),
		}
	}

	resource, _ := required["resource"].(map[string]any)
	challengeURL, _ := resource["url"].(string)
	if !urlsMatch(challengeURL, requestURL) {
		return nil, &PaymentRefusedError{
			Reason: fmt.Sprintf("payment challenge resource.url %q does not match requested URL %q%s; no payment was signed", challengeURL, requestURL, amountSummary),
		}
	}

	if len(accepts) == 0 {
		return nil, &PaymentRefusedError{
			Reason: "x402 payment challenge contains no payment offers; no payment was signed",
		}
	}

	var (
		matchedOffer    map[string]any
		overCapAmount   *big.Int
		bestFailure     string
		bestFailureRank int
	)

	recordFailure := func(rank int, reason string) {
		if rank > bestFailureRank {
			bestFailureRank = rank
			bestFailure = reason
		}
	}

	for _, item := range accepts {
		offer, ok := item.(map[string]any)
		if !ok {
			recordFailure(1, "malformed payment offer in 402 challenge; no payment was signed")
			continue
		}

		offerQuote := offerAmountNote(offer)
		scheme, _ := offer["scheme"].(string)
		if scheme != "exact" {
			recordFailure(2, fmt.Sprintf("unsupported payment scheme %q%s (only \"exact\" is allowed); no payment was signed", scheme, offerQuote))
			continue
		}

		network, _ := offer["network"].(string)
		expectedUSDC, knownBase := canonicalUSDCByNetwork[network]
		if !knownBase || !pc.allowedNetworkIndex[network] {
			recordFailure(3, fmt.Sprintf("disallowed payment network %q%s (allowed: %s); no payment was signed", network, offerQuote, strings.Join(pc.allowedNetworks, ", ")))
			continue
		}

		asset, _ := offer["asset"].(string)
		if !strings.EqualFold(asset, expectedUSDC) {
			recordFailure(4, fmt.Sprintf("unsupported payment asset %q on %s%s (expected canonical USDC %s); no payment was signed", asset, network, offerQuote, expectedUSDC))
			continue
		}

		payTo, _ := offer["payTo"].(string)
		if !evmAddressPattern.MatchString(payTo) {
			recordFailure(5, fmt.Sprintf("invalid payment recipient %q on %s%s; no payment was signed", payTo, network, offerQuote))
			continue
		}

		amountStr, _ := offer["amount"].(string)
		if !atomicAmountPattern.MatchString(amountStr) {
			recordFailure(5, fmt.Sprintf("invalid payment amount %q on %s; no payment was signed", amountStr, network))
			continue
		}
		amount, ok := new(big.Int).SetString(amountStr, 10)
		if !ok || amount.Sign() <= 0 {
			recordFailure(5, fmt.Sprintf("non-positive payment amount %q on %s; no payment was signed", amountStr, network))
			continue
		}

		if amount.Cmp(pc.maxAmountAtomic) > 0 {
			if overCapAmount == nil || amount.Cmp(overCapAmount) < 0 {
				overCapAmount = amount
			}
			continue
		}

		matchedOffer = offer
		break
	}

	if matchedOffer == nil {
		if overCapAmount != nil {
			return nil, &PaymentRefusedError{
				Reason: fmt.Sprintf(
					"quoted payment %s USDC (%s) exceeds cap of %s USDC (%s); no payment was signed. Raise the cap with --x402-max-usdc, LAEVITAS_X402_MAX_USDC, or `laevitas config set x402_max_usdc <amount>`",
					FormatAtomicUSDC(overCapAmount),
					overCapAmount.String(),
					FormatAtomicUSDC(pc.maxAmountAtomic),
					pc.maxAmountAtomic.String(),
				),
			}
		}
		if bestFailure == "" {
			bestFailure = fmt.Sprintf("no acceptable Base USDC exact payment offer found%s; no payment was signed", amountSummary)
		}
		return nil, &PaymentRefusedError{Reason: bestFailure}
	}

	filtered := make(map[string]any, len(required))
	for k, v := range required {
		filtered[k] = v
	}
	filtered["accepts"] = []any{matchedOffer}

	out, err := json.Marshal(filtered)
	if err != nil {
		return nil, fmt.Errorf("encoding validated payment challenge: %w", err)
	}
	return out, nil
}

func offerAmountNote(offer map[string]any) string {
	for _, field := range []string{"amount", "maxAmountRequired"} {
		raw, ok := offer[field].(string)
		if !ok || strings.TrimSpace(raw) == "" {
			continue
		}
		if atomicAmountPattern.MatchString(raw) {
			if n, ok := new(big.Int).SetString(raw, 10); ok {
				return fmt.Sprintf(" (quoted %s USDC [%s])", FormatAtomicUSDC(n), raw)
			}
		}
		return fmt.Sprintf(" (quoted amount %q)", raw)
	}
	return ""
}

func quotedAmountNote(accepts []any) string {
	for _, item := range accepts {
		offer, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if note := offerAmountNote(offer); note != "" {
			return note
		}
	}
	return ""
}

func urlsMatch(challengeURL, requestURL string) bool {
	if strings.TrimSpace(challengeURL) == "" || strings.TrimSpace(requestURL) == "" {
		return false
	}
	c, err := url.Parse(challengeURL)
	if err != nil || c.User != nil {
		return false
	}
	r, err := url.Parse(requestURL)
	if err != nil || r.User != nil {
		return false
	}

	cScheme := strings.ToLower(c.Scheme)
	rScheme := strings.ToLower(r.Scheme)
	if (cScheme != "http" && cScheme != "https") || cScheme != rScheme {
		return false
	}
	if normalizedHost(c, cScheme) == "" || normalizedHost(c, cScheme) != normalizedHost(r, rScheme) {
		return false
	}
	if normalizedPath(c) != normalizedPath(r) {
		return false
	}
	if c.Fragment != r.Fragment {
		return false
	}
	cQuery, err := url.ParseQuery(c.RawQuery)
	if err != nil {
		return false
	}
	rQuery, err := url.ParseQuery(r.RawQuery)
	if err != nil {
		return false
	}
	return reflect.DeepEqual(cQuery, rQuery)
}

func normalizedHost(u *url.URL, scheme string) string {
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return ""
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port == "" {
		return host
	}
	return host + ":" + port
}

func normalizedPath(u *url.URL) string {
	p := u.EscapedPath()
	if p == "" {
		return "/"
	}
	return p
}
