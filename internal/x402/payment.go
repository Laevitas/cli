//go:build !(js && wasm)

package x402

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"time"

	x402sdk "github.com/x402-foundation/x402/go/v2"
	x402http "github.com/x402-foundation/x402/go/v2/http"
	evmclient "github.com/x402-foundation/x402/go/v2/mechanisms/evm/exact/client"
	evmsigner "github.com/x402-foundation/x402/go/v2/signers/evm"
)

// PaymentClient wraps the x402 SDK for creating verified, spend-capped Base USDC payments.
type PaymentClient struct {
	x402Client           *x402sdk.X402Client
	httpClient           *x402http.HTTPClient
	address              string // wallet address derived from private key
	maxAmountAtomic      *big.Int
	sdkMaxAmountPerPay   string
	sessionBudgetAtomic  *big.Int
	disableSessionBudget bool
	useProcessBudget     bool
	mu                   sync.Mutex
	spentAtomic          *big.Int
	allowedNetworks      []string
	allowedNetworkIndex  map[string]bool
}

// NewPaymentClient creates a payment client with safe production defaults:
// Base mainnet (eip155:8453) only, $1.00 USDC per-payment cap, and $5.00 budget.
func NewPaymentClient(privateKeyHex string) (*PaymentClient, error) {
	return NewPaymentClientWithOptions(privateKeyHex, PaymentOptions{})
}

// NewPaymentClientWithOptions creates a payment client with explicit cap,
// per-process budget, and Base network allowlist constraints enforced both
// before signing and inside the SDK.
func NewPaymentClientWithOptions(privateKeyHex string, opts PaymentOptions) (*PaymentClient, error) {
	maxCap := new(big.Int).Set(DefaultMaxAmountAtomic)
	if opts.MaxAmountAtomic != nil {
		if opts.MaxAmountAtomic.Sign() <= 0 {
			return nil, fmt.Errorf("x402 max payment amount must be greater than zero")
		}
		if !opts.AllowExceedHardCap && opts.MaxAmountAtomic.Cmp(HardMaxAmountAtomic) > 0 {
			return nil, fmt.Errorf(
				"x402 automatic max payment amount %s exceeds hard ceiling of %s",
				FormatAtomicUSDC(opts.MaxAmountAtomic),
				FormatAtomicUSDC(HardMaxAmountAtomic),
			)
		}
		maxCap = new(big.Int).Set(opts.MaxAmountAtomic)
	}

	var sessionBudget *big.Int
	if !opts.DisableSessionBudget {
		if opts.SessionBudgetAtomic == nil {
			sessionBudget = DefaultSessionBudget(maxCap)
		} else {
			if opts.SessionBudgetAtomic.Sign() <= 0 {
				return nil, fmt.Errorf("x402 session spend budget must be greater than zero")
			}
			if opts.SessionBudgetAtomic.Cmp(HardMaxSessionBudgetAtomic) > 0 {
				return nil, fmt.Errorf(
					"x402 session spend budget %s exceeds hard ceiling of %s",
					FormatAtomicUSDC(opts.SessionBudgetAtomic),
					FormatAtomicUSDC(HardMaxSessionBudgetAtomic),
				)
			}
			sessionBudget = new(big.Int).Set(opts.SessionBudgetAtomic)
		}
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
		x402Client:           client,
		httpClient:           httpClient,
		address:              signer.Address(),
		maxAmountAtomic:      maxCap,
		sdkMaxAmountPerPay:   sdkCap,
		sessionBudgetAtomic:  sessionBudget,
		disableSessionBudget: opts.DisableSessionBudget,
		useProcessBudget:     opts.UseProcessBudget,
		spentAtomic:          big.NewInt(0),
		allowedNetworks:      networks,
		allowedNetworkIndex:  networkIndex,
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

// SessionBudgetAtomic returns a copy of the configured session spend budget (or nil if disabled).
func (pc *PaymentClient) SessionBudgetAtomic() *big.Int {
	if pc.sessionBudgetAtomic == nil {
		return nil
	}
	return new(big.Int).Set(pc.sessionBudgetAtomic)
}

// SpentAtomic returns a copy of the cumulative spend tracked by this client (or
// process-wide tracker when UseProcessBudget is enabled).
func (pc *PaymentClient) SpentAtomic() *big.Int {
	if pc.useProcessBudget {
		return ProcessSpentAtomic()
	}
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return new(big.Int).Set(pc.spentAtomic)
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

func (pc *PaymentClient) reserveBudget(quoted *big.Int) error {
	if pc.disableSessionBudget || pc.sessionBudgetAtomic == nil {
		return nil
	}
	mu := &pc.mu
	spentPtr := &pc.spentAtomic
	if pc.useProcessBudget {
		mu = &processSpendMu
		spentPtr = &processSpentAtomic
	}

	mu.Lock()
	defer mu.Unlock()
	next := new(big.Int).Add(*spentPtr, quoted)
	if next.Cmp(pc.sessionBudgetAtomic) > 0 {
		return &PaymentRefusedError{
			Reason: fmt.Sprintf(
				"quoted payment %s USDC (%s) would exceed per-process x402 spend budget of %s USDC (%s already spent); no payment was signed. Raise the budget with --x402-max-session-usdc, LAEVITAS_X402_MAX_SESSION_USDC, or `laevitas config set x402_max_session_usdc <amount>`",
				FormatAtomicUSDC(quoted),
				quoted.String(),
				FormatAtomicUSDC(pc.sessionBudgetAtomic),
				FormatAtomicUSDC(*spentPtr),
			),
		}
	}
	*spentPtr = next
	return nil
}

func (pc *PaymentClient) releaseBudget(quoted *big.Int) {
	if pc.disableSessionBudget || pc.sessionBudgetAtomic == nil {
		return
	}
	mu := &pc.mu
	spentPtr := &pc.spentAtomic
	if pc.useProcessBudget {
		mu = &processSpendMu
		spentPtr = &processSpentAtomic
	}

	mu.Lock()
	defer mu.Unlock()
	next := new(big.Int).Sub(*spentPtr, quoted)
	if next.Sign() < 0 {
		next = big.NewInt(0)
	}
	*spentPtr = next
}

// HandlePaymentRequiredForURL validates a 402 challenge against requestURL and
// this client's Base USDC + spend-cap + session-budget + timeout policy before
// delegating ONLY the single verified offer to the x402 SDK signer.
func (pc *PaymentClient) HandlePaymentRequiredForURL(resp *http.Response, body []byte, requestURL string) (map[string]string, error) {
	challengeBytes, err := extractChallengeBytes(resp, body)
	if err != nil {
		return nil, err
	}

	filteredBody, matchedAmount, err := pc.validateAndFilterChallenge(challengeBytes, requestURL)
	if err != nil {
		return nil, err
	}

	if err := pc.reserveBudget(matchedAmount); err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		if !committed {
			pc.releaseBudget(matchedAmount)
		}
	}()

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
	signedAtUnix := time.Now().Unix()
	payload, err := pc.x402Client.CreatePaymentPayload(
		ctx,
		selected,
		paymentRequired.Resource,
		paymentRequired.Extensions,
	)
	if err != nil {
		return nil, fmt.Errorf("creating payment: %w", err)
	}

	if err := verifySignedAuthorizationWindow(payload.Payload, signedAtUnix); err != nil {
		return nil, err
	}

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encoding payment: %w", err)
	}

	paymentHeaders, err := pc.httpClient.EncodePaymentSignatureHeader(payloadBytes)
	if err != nil {
		return nil, fmt.Errorf("encoding payment header: %w", err)
	}

	committed = true
	return paymentHeaders, nil
}

func verifySignedAuthorizationWindow(payloadMap map[string]interface{}, signedAtUnix int64) error {
	auth, ok := payloadMap["authorization"].(map[string]interface{})
	if !ok {
		return &PaymentRefusedError{
			Reason: "signed x402 payload missing EIP-3009 authorization fields; payment discarded",
		}
	}
	validBeforeStr, ok := auth["validBefore"].(string)
	if !ok || !atomicAmountPattern.MatchString(validBeforeStr) {
		return &PaymentRefusedError{
			Reason: "signed x402 authorization missing valid validBefore timestamp; payment discarded",
		}
	}
	validBefore, ok := new(big.Int).SetString(validBeforeStr, 10)
	if !ok || validBefore.Sign() <= 0 {
		return &PaymentRefusedError{
			Reason: "signed x402 authorization has invalid validBefore timestamp; payment discarded",
		}
	}

	maxAllowed := big.NewInt(signedAtUnix + MaxPaymentTimeoutSeconds + 5)
	if validBefore.Cmp(maxAllowed) > 0 {
		return &PaymentRefusedError{
			Reason: fmt.Sprintf("signed x402 authorization validBefore (%s) exceeds %ds maximum timeout window; payment discarded", validBefore.String(), MaxPaymentTimeoutSeconds),
		}
	}

	if validAfterStr, ok := auth["validAfter"].(string); ok && atomicAmountPattern.MatchString(validAfterStr) {
		if validAfter, ok := new(big.Int).SetString(validAfterStr, 10); ok && validAfter.Sign() > 0 {
			span := new(big.Int).Sub(validBefore, validAfter)
			if span.Cmp(big.NewInt(MaxPaymentTimeoutSeconds+5)) > 0 {
				return &PaymentRefusedError{
					Reason: fmt.Sprintf("signed x402 authorization validity span (%ss) exceeds %ds maximum timeout window; payment discarded", span.String(), MaxPaymentTimeoutSeconds),
				}
			}
		}
	}
	return nil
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

func (pc *PaymentClient) validateAndFilterChallenge(challengeBytes []byte, requestURL string) ([]byte, *big.Int, error) {
	var required map[string]any
	if err := json.Unmarshal(challengeBytes, &required); err != nil || required == nil {
		return nil, nil, &PaymentRefusedError{
			Reason: "invalid x402 payment challenge JSON; no payment was signed",
		}
	}

	accepts, _ := required["accepts"].([]any)
	amountSummary := quotedAmountNote(accepts)

	ver, ok := required["x402Version"].(float64)
	if !ok || ver != 2 {
		return nil, nil, &PaymentRefusedError{
			Reason: fmt.Sprintf("unsupported x402 version %v%s (only x402 v2 is supported); no payment was signed", required["x402Version"], amountSummary),
		}
	}

	resource, _ := required["resource"].(map[string]any)
	challengeURL, _ := resource["url"].(string)
	if !urlsMatch(challengeURL, requestURL) {
		return nil, nil, &PaymentRefusedError{
			Reason: fmt.Sprintf("payment challenge resource.url %q does not match requested URL %q%s; no payment was signed", challengeURL, requestURL, amountSummary),
		}
	}

	if len(accepts) == 0 {
		return nil, nil, &PaymentRefusedError{
			Reason: "x402 payment challenge contains no payment offers; no payment was signed",
		}
	}

	var (
		matchedOffer    map[string]any
		matchedAmount   *big.Int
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

		if errReason := validateOfferExtra(offer["extra"], network, offerQuote); errReason != "" {
			recordFailure(5, errReason)
			continue
		}

		payTo, _ := offer["payTo"].(string)
		if !evmAddressPattern.MatchString(payTo) {
			recordFailure(5, fmt.Sprintf("invalid payment recipient %q on %s%s; no payment was signed", payTo, network, offerQuote))
			continue
		}

		amountStr, ok := offer["amount"].(string)
		if !ok || !atomicAmountPattern.MatchString(amountStr) {
			recordFailure(5, fmt.Sprintf("invalid payment amount %v on %s (expected positive base-10 integer string); no payment was signed", offer["amount"], network))
			continue
		}
		amount, ok := new(big.Int).SetString(amountStr, 10)
		if !ok || amount.Sign() <= 0 {
			recordFailure(5, fmt.Sprintf("non-positive payment amount %q on %s; no payment was signed", amountStr, network))
			continue
		}

		if errReason := validateOfferTimeout(offer["maxTimeoutSeconds"], network, offerQuote); errReason != "" {
			recordFailure(5, errReason)
			continue
		}

		if amount.Cmp(pc.maxAmountAtomic) > 0 {
			if overCapAmount == nil || amount.Cmp(overCapAmount) < 0 {
				overCapAmount = amount
			}
			continue
		}

		matchedOffer = offer
		matchedAmount = amount
		break
	}

	if matchedOffer == nil {
		if overCapAmount != nil {
			return nil, nil, &PaymentRefusedError{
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
		return nil, nil, &PaymentRefusedError{Reason: bestFailure}
	}

	filtered := make(map[string]any, len(required))
	for k, v := range required {
		filtered[k] = v
	}
	filtered["accepts"] = []any{matchedOffer}

	out, err := json.Marshal(filtered)
	if err != nil {
		return nil, nil, fmt.Errorf("encoding validated payment challenge: %w", err)
	}
	return out, matchedAmount, nil
}

func validateOfferExtra(rawExtra any, network, offerQuote string) string {
	if rawExtra == nil {
		return ""
	}
	extra, ok := rawExtra.(map[string]any)
	if !ok {
		return fmt.Sprintf("malformed payment extra field on %s%s; no payment was signed", network, offerQuote)
	}
	for k, v := range extra {
		if strings.EqualFold(k, "permit2") {
			return fmt.Sprintf("permit2 transfer extension is not allowed on %s%s (only EIP-3009 transferWithAuthorization is permitted); no payment was signed", network, offerQuote)
		}
		if strings.EqualFold(k, "assetTransferMethod") {
			method, ok := v.(string)
			if !ok {
				return fmt.Sprintf("invalid assetTransferMethod %v on %s%s (only EIP-3009 is permitted); no payment was signed", v, network, offerQuote)
			}
			trimmed := strings.TrimSpace(method)
			if trimmed != "" && !strings.EqualFold(trimmed, "eip3009") {
				return fmt.Sprintf("unsupported assetTransferMethod %q on %s%s (only EIP-3009 transferWithAuthorization is permitted, permit2 is refused); no payment was signed", method, network, offerQuote)
			}
		}
	}
	return ""
}

func validateOfferTimeout(rawTimeout any, network, offerQuote string) string {
	timeout, ok := rawTimeout.(float64)
	if !ok || math.IsNaN(timeout) || math.IsInf(timeout, 0) || timeout != math.Trunc(timeout) {
		return fmt.Sprintf("missing or invalid maxTimeoutSeconds %v on %s%s (must be an integer between 1 and %d); no payment was signed", rawTimeout, network, offerQuote, MaxPaymentTimeoutSeconds)
	}
	if timeout < 1 || timeout > MaxPaymentTimeoutSeconds {
		return fmt.Sprintf("payment maxTimeoutSeconds %.0f on %s%s exceeds allowed range 1..%ds; no payment was signed", timeout, network, offerQuote, MaxPaymentTimeoutSeconds)
	}
	return ""
}

func offerAmountNote(offer map[string]any) string {
	for _, field := range []string{"amount", "maxAmountRequired"} {
		rawVal, exists := offer[field]
		if !exists || rawVal == nil {
			continue
		}
		if raw, ok := rawVal.(string); ok {
			if strings.TrimSpace(raw) == "" {
				continue
			}
			if atomicAmountPattern.MatchString(raw) {
				if n, ok := new(big.Int).SetString(raw, 10); ok {
					return fmt.Sprintf(" (quoted %s USDC [%s])", FormatAtomicUSDC(n), raw)
				}
			}
			return fmt.Sprintf(" (quoted amount %q)", raw)
		}
		return fmt.Sprintf(" (quoted amount %v)", rawVal)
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
