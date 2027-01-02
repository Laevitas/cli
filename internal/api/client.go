package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	stdpath "path"
	"strconv"
	"strings"
	"time"

	"github.com/laevitas/cli/internal/browser"
	"github.com/laevitas/cli/internal/config"
	"github.com/laevitas/cli/internal/oauth"
	"github.com/laevitas/cli/internal/version"
	"github.com/laevitas/cli/internal/x402"
)

// Payment method constants for tracking how each request was authenticated.
const (
	PaymentMethodAPIKey   = "api-key"
	PaymentMethodOAuth    = "oauth"
	PaymentMethodCredit   = "credit"
	PaymentMethodOnChain  = "on-chain"
	PaymentMethodInternal = "internal"
)

// RequestMeta holds metadata from the last API request.
type RequestMeta struct {
	Duration      time.Duration
	PaymentMethod string // "api-key", "oauth", "credit", "on-chain", "internal"
	Credits       string // remaining credits (x402)
	Retries       int    // number of 429 retries before success
	ResponseSize  int    // response body size in bytes
}

// Client is the LAEVITAS API client.
type Client struct {
	baseURL       string
	apiKey        string
	internalToken string
	useOAuth      bool
	httpClient    *http.Client
	Verbose       bool

	// x402 payment support
	paymentClient    *x402.PaymentClient
	paymentConfigErr error
	creditToken      string // cached JWT credit token
	creditOnly       bool

	// LastMeta contains metadata from the most recent request.
	LastMeta RequestMeta
}

// HasWallet returns true if x402 wallet payment is configured.
func (c *Client) HasWallet() bool {
	return c.paymentClient != nil
}

// NewClient creates a new API client from config.
// Auth precedence:
//  1. LAEVITAS_INTERNAL_TOKEN (in-cluster harness only, mutually exclusive)
//  2. Explicit LAEVITAS_API_KEY or configured API key
//  3. Stored OAuth session (internal/oauth) for the active BaseURL origin
//  4. Existing wallet / x402 fallback
//
// The auth config field overrides automatic precedence:
//   - "auto" (default): API key > OAuth session > x402 wallet
//   - "api-key": only use API key, ignore OAuth and wallet
//   - "oauth": only use OAuth Bearer session, ignore API key and wallet
//   - "credits" / "x402": only use wallet / prepaid credits, ignore API key and OAuth
func NewClient(cfg *config.Config) *Client {
	c := &Client{
		baseURL: strings.TrimRight(cfg.BaseURL, "/"),
		httpClient: &http.Client{
			Timeout:       30 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
	}

	if browser.Enabled {
		if oauth.HasToken(cfg.BaseURL) {
			c.useOAuth = true
			return c
		}
		c.creditOnly = true
		c.creditToken = cfg.BrowserCreditToken
		return c
	}

	if cfg.InternalToken != "" {
		// In-cluster internal-token mode: never inspect or send customer API keys, OAuth files, or x402.
		c.internalToken = cfg.InternalToken
		return c
	}

	authType := cfg.Auth
	if authType == "" {
		authType = config.AuthTypeAuto
	}

	apiKey := cfg.APIKey
	apiKeyFromEnv := cfg.APIKeyFromEnv || (apiKey != "" && os.Getenv("LAEVITAS_API_KEY") != "")
	authFromEnv := cfg.AuthFromEnv || os.Getenv("LAEVITAS_AUTH") != ""

	// Explicit LAEVITAS_API_KEY env var takes precedence over disk config.json "auth": "oauth"
	// unless LAEVITAS_AUTH env var explicitly requested oauth.
	if authType == config.AuthTypeOAuth && apiKeyFromEnv && !authFromEnv {
		authType = config.AuthTypeAPIKey
	}

	useWallet := cfg.WalletKey != ""
	useOAuth := false

	// Apply auth preference
	switch authType {
	case config.AuthTypeAPIKey:
		useWallet = false
		useOAuth = false
	case config.AuthTypeOAuth:
		apiKey = ""
		useWallet = false
		useOAuth = true
	case config.AuthTypeX402, config.AuthTypeCredits:
		apiKey = "" // don't send API key — use wallet only
		useOAuth = false
	default: // auto
		if apiKey == "" && oauth.HasToken(cfg.BaseURL) {
			useOAuth = true
			useWallet = false
		}
	}

	c.creditOnly = authType == config.AuthTypeCredits
	c.apiKey = apiKey
	c.useOAuth = useOAuth

	// Initialize x402 payment client if wallet key is configured and not disabled
	if useWallet {
		maxCap := new(big.Int).Set(x402.DefaultMaxAmountAtomic)
		if cfg.X402MaxUSDC != "" {
			parsedCap, capErr := x402.ParseAutomaticCapUSDC(cfg.X402MaxUSDC)
			if capErr != nil {
				c.paymentConfigErr = fmt.Errorf("invalid x402_max_usdc %q: %w", cfg.X402MaxUSDC, capErr)
				fmt.Fprintf(os.Stderr, "\033[33m⚠ %s\033[0m\n", c.paymentConfigErr)
			} else {
				maxCap = parsedCap
				x402.WarnAutomaticCapOnce(os.Stderr, maxCap)
			}
		}
		var sessionBudget *big.Int
		if c.paymentConfigErr == nil {
			if cfg.X402MaxSessionUSDC != "" {
				parsedBudget, budgetErr := x402.ParseSessionBudgetUSDC(cfg.X402MaxSessionUSDC)
				if budgetErr != nil {
					c.paymentConfigErr = fmt.Errorf("invalid x402_max_session_usdc %q: %w", cfg.X402MaxSessionUSDC, budgetErr)
					fmt.Fprintf(os.Stderr, "\033[33m⚠ %s\033[0m\n", c.paymentConfigErr)
				} else {
					sessionBudget = parsedBudget
				}
			} else {
				sessionBudget = x402.DefaultSessionBudget(maxCap)
			}
		}
		if c.paymentConfigErr == nil {
			pc, err := x402.NewPaymentClientWithOptions(cfg.WalletKey, x402.PaymentOptions{
				MaxAmountAtomic:     maxCap,
				SessionBudgetAtomic: sessionBudget,
				UseProcessBudget:    true,
				AllowTestnet:        isDevOrLocalBaseURL(c.baseURL),
			})
			if err != nil {
				fmt.Fprintf(os.Stderr, "\033[33m⚠ Invalid wallet key: %s\033[0m\n", err)
			} else {
				c.paymentClient = pc
				c.creditToken = config.LoadCreditTokenFor(cfg.BaseURL, pc.Address())
				if authType == config.AuthTypeAuto && c.creditToken != "" {
					c.creditOnly = true
				}
			}
		}
	}

	return c
}

// isDevOrLocalBaseURL returns true strictly for explicit dev/local origins where
// Base Sepolia testnet (eip155:84532) x402 quotes are permitted. Production
// (https://apiv2.laevitas.ch) and all other hosts allow Base mainnet only.
func isDevOrLocalBaseURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.User != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if scheme == "https" && host == "apiv2.devitas.ch" && (port == "" || port == "443") {
		return true
	}
	if scheme == "http" && (host == "localhost" || host == "127.0.0.1") {
		return true
	}
	return false
}

// WalletAddress returns the x402 wallet address, or empty if not configured.
func (c *Client) WalletAddress() string {
	if c.paymentClient == nil {
		return ""
	}
	return c.paymentClient.Address()
}

// Stable error codes surfaced in the JSON error envelope. These are the
// contract agents key off of — values must not change without a major bump.
const (
	ErrCodeAuthInvalid   = "AUTH_INVALID"
	ErrCodeAuthForbidden = "AUTH_FORBIDDEN"
	ErrCodeRateLimited   = "RATE_LIMITED"
	ErrCodePaymentReq    = "PAYMENT_REQUIRED"
	ErrCodeBadRequest    = "BAD_REQUEST"
	ErrCodeNotFound      = "NOT_FOUND"
	ErrCodeServerError   = "SERVER_ERROR"
	ErrCodeNetworkError  = "NETWORK_ERROR"
	ErrCodeUnknown       = "UNKNOWN_ERROR"

	// x402-specific. Distinguish *why* a payment-required path failed so
	// agents can branch deterministically without parsing human-readable text.
	ErrCodeWalletNotConfigured = "WALLET_NOT_CONFIGURED" // 402 hit, no wallet key set
	ErrCodeInsufficientBalance = "INSUFFICIENT_BALANCE"  // wallet exists, lacks USDC on Base
	ErrCodePaymentRejected     = "PAYMENT_REJECTED"      // signed payment validated server-side and bounced
	ErrCodePaymentUnconfirmed  = "PAYMENT_UNCONFIRMED"   // signed payment sent, outcome not known; do not pay again
)

// APIError represents a structured error from the API.
type APIError struct {
	StatusCode int    `json:"status_code"`
	Message    string `json:"message"`
	Endpoint   string `json:"endpoint,omitempty"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("API error %d: %s", e.StatusCode, e.Message)
}

// Code returns the stable error code for this APIError, derived from
// StatusCode. Used to populate the error envelope.
func (e *APIError) Code() string {
	switch {
	case e.StatusCode == http.StatusUnauthorized:
		return ErrCodeAuthInvalid
	case e.StatusCode == http.StatusForbidden:
		return ErrCodeAuthForbidden
	case e.StatusCode == http.StatusTooManyRequests:
		return ErrCodeRateLimited
	case e.StatusCode == http.StatusPaymentRequired:
		return ErrCodePaymentReq
	case e.StatusCode == http.StatusNotFound:
		return ErrCodeNotFound
	case e.StatusCode >= 500:
		return ErrCodeServerError
	case e.StatusCode >= 400:
		return ErrCodeBadRequest
	}
	return ErrCodeUnknown
}

// IsAuthError returns true for 401/403 responses.
func (e *APIError) IsAuthError() bool {
	return e.StatusCode == http.StatusUnauthorized || e.StatusCode == http.StatusForbidden
}

// IsRateLimit returns true for 429 responses.
func (e *APIError) IsRateLimit() bool {
	return e.StatusCode == http.StatusTooManyRequests
}

// PaymentError represents an x402-specific failure. Carries a stable code so
// the JSON error envelope can branch deterministically. Wraps the upstream
// HTTP status and any server-supplied detail.
type PaymentError struct {
	StatusCode  int
	CodeStr     string // one of ErrCodeWalletNotConfigured / InsufficientBalance / PaymentRejected / PaymentUnconfirmed
	Message     string
	Endpoint    string
	WalletAddr  string // optional, included in envelope when known
	ServerReply string // optional, raw server message body
	Err         error  // optional, what ended the connection after the payment was sent
}

func (e *PaymentError) Unwrap() error {
	return e.Err
}

func (e *PaymentError) Error() string {
	return fmt.Sprintf("x402 %s: %s", e.CodeStr, e.Message)
}

// Code returns the stable error code for the JSON error envelope.
func (e *PaymentError) Code() string {
	if e.CodeStr != "" {
		return e.CodeStr
	}
	return ErrCodePaymentReq
}

// NetworkError wraps connectivity failures with a user-friendly message.
type NetworkError struct {
	Err     error
	BaseURL string
}

func (e *NetworkError) Error() string {
	target := e.BaseURL
	if target == "" {
		target = config.DefaultBaseURL
	}
	return fmt.Sprintf("Cannot reach %s. Check network connectivity or --base-url / LAEVITAS_API_BASE_URL.", target)
}

func (e *NetworkError) Unwrap() error {
	return e.Err
}

// Code returns the stable error code for the JSON error envelope.
func (e *NetworkError) Code() string {
	return ErrCodeNetworkError
}

// Response wraps the raw API response with pagination info.
type Response struct {
	Data       json.RawMessage `json:"data"`
	NextCursor string          `json:"next_cursor,omitempty"`
}

// RequestParams holds common query parameters.
type RequestParams struct {
	Exchange       string
	InstrumentName string
	Currency       string
	QuoteCurrency  string
	Start          string
	End            string
	Resolution     string
	Limit          int
	Cursor         string

	// Options / catalog filters
	Direction   string
	OptionType  string
	Maturity    string
	StrikeMin   float64
	StrikeMax   float64
	MinPremium  float64
	Sort        string
	SortDir     string
	BlockOnly   bool
	OpeningOnly bool

	// Predictions-specific
	Category  string
	EventSlug string
	Keyword   string

	// Snapshot-specific
	Date string

	// Liquidation / flow / trades-summary specific
	PositionSide   string
	MinAmountUsd   float64
	GroupBy        string
	Strategy       string
	MinAmount      float64
	MinQuoteAmount float64
	TopN           int
	MinNotional    float64
	BlockTradeID   string
	SortBy         string

	// Options GEX filters
	Expiry             string
	ProfileGroup       string
	ContributionBasis  string
	MinAbsContribution float64
	IncludeExpiries    bool

	// Cross-product instruments registry. BaseCurrency is distinct from
	// Currency: the registry endpoint uses ?base_currency, while product
	// catalogs use ?currency. Both can coexist in a single request without
	// clobbering each other.
	MarketType   string
	Status       string
	MarginType   string
	ExpiryFrom   string
	ExpiryTo     string
	BaseCurrency string

	// Analytics: realized volatility
	Frequency  string
	WindowDays int
	Estimator  string

	// Extra allows arbitrary key-value params
	Extra map[string]string
}

// buildURL constructs the full request URL with query params.
func (c *Client) buildURL(path string, params *RequestParams) string {
	u := fmt.Sprintf("%s%s", c.baseURL, path)

	if params == nil {
		return u
	}

	q := url.Values{}

	if params.Exchange != "" {
		q.Set("exchange", params.Exchange)
	}
	if params.InstrumentName != "" {
		q.Set("instrument_name", NormalizeInstrument(requestMarket(path, params), params.InstrumentName))
	}
	if params.Currency != "" {
		q.Set("currency", params.Currency)
	}
	if params.QuoteCurrency != "" {
		q.Set("quote_currency", params.QuoteCurrency)
	}
	if params.Start != "" {
		q.Set("start", params.Start)
	}
	if params.End != "" {
		q.Set("end", params.End)
	}
	if params.Resolution != "" {
		q.Set("resolution", params.Resolution)
	}
	if params.Limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", params.Limit))
	}
	if params.Cursor != "" {
		q.Set("cursor", params.Cursor)
	}
	if params.Direction != "" {
		q.Set("direction", params.Direction)
	}
	if params.OptionType != "" {
		q.Set("option_type", params.OptionType)
	}
	if params.Maturity != "" {
		q.Set("maturity", params.Maturity)
	}
	if params.StrikeMin > 0 {
		q.Set("strike_min", fmt.Sprintf("%g", params.StrikeMin))
	}
	if params.StrikeMax > 0 {
		q.Set("strike_max", fmt.Sprintf("%g", params.StrikeMax))
	}
	if params.MinPremium > 0 {
		q.Set("min_premium_usd", fmt.Sprintf("%.0f", params.MinPremium))
	}
	if params.Sort != "" {
		q.Set("sort", params.Sort)
	}
	if params.SortDir != "" {
		q.Set("sort_dir", params.SortDir)
	}
	if params.BlockOnly {
		q.Set("block_only", "true")
	}
	if params.OpeningOnly {
		q.Set("opening_only", "true")
	}
	if params.PositionSide != "" {
		q.Set("position_side", params.PositionSide)
	}
	if params.MinAmountUsd > 0 {
		q.Set("min_amount_usd", fmt.Sprintf("%.0f", params.MinAmountUsd))
	}
	if params.GroupBy != "" {
		q.Set("group_by", params.GroupBy)
	}
	if params.Strategy != "" {
		q.Set("strategy", params.Strategy)
	}
	if params.MinAmount > 0 {
		q.Set("min_amount", fmt.Sprintf("%.0f", params.MinAmount))
	}
	if params.MinQuoteAmount > 0 {
		q.Set("min_quote_amount", fmt.Sprintf("%.0f", params.MinQuoteAmount))
	}
	if params.TopN > 0 {
		q.Set("top_n", fmt.Sprintf("%d", params.TopN))
	}
	if params.MinNotional > 0 {
		q.Set("min_notional", fmt.Sprintf("%.0f", params.MinNotional))
	}
	if params.BlockTradeID != "" {
		q.Set("block_trade_id", params.BlockTradeID)
	}
	if params.SortBy != "" {
		q.Set("sort_by", params.SortBy)
	}
	if params.Expiry != "" {
		q.Set("expiry", params.Expiry)
	}
	if params.ProfileGroup != "" {
		q.Set("profile_group", params.ProfileGroup)
	}
	if params.ContributionBasis != "" {
		q.Set("contribution_basis", params.ContributionBasis)
	}
	if params.MinAbsContribution > 0 {
		q.Set("min_abs_contribution", fmt.Sprintf("%g", params.MinAbsContribution))
	}
	if params.IncludeExpiries {
		q.Set("include_expiries", "true")
	}
	if params.Category != "" {
		q.Set("category", params.Category)
	}
	if params.EventSlug != "" {
		q.Set("event_slug", params.EventSlug)
	}
	if params.Keyword != "" {
		q.Set("keyword", params.Keyword)
	}
	if params.Date != "" {
		q.Set("date", params.Date)
	}
	if params.MarketType != "" {
		q.Set("market_type", params.MarketType)
	}
	if params.Status != "" {
		q.Set("status", params.Status)
	}
	if params.MarginType != "" {
		q.Set("margin_type", params.MarginType)
	}
	if params.ExpiryFrom != "" {
		q.Set("expiry_from", params.ExpiryFrom)
	}
	if params.ExpiryTo != "" {
		q.Set("expiry_to", params.ExpiryTo)
	}
	if params.BaseCurrency != "" {
		q.Set("base_currency", params.BaseCurrency)
	}
	if params.Frequency != "" {
		q.Set("frequency", params.Frequency)
	}
	if params.WindowDays > 0 {
		q.Set("window_days", fmt.Sprintf("%d", params.WindowDays))
	}
	if params.Estimator != "" {
		q.Set("estimator", params.Estimator)
	}

	for k, v := range params.Extra {
		q.Set(k, v)
	}

	if len(q) > 0 {
		return u + "?" + q.Encode()
	}
	return u
}

func requestMarket(path string, params *RequestParams) string {
	if market := MarketFromEndpoint(path); market != "" {
		return market
	}
	if params != nil && params.MarketType != "" {
		if canonical, ok := NormalizeMarket(params.MarketType); ok {
			return canonical
		}
	}
	return ""
}

// isNetworkError checks if an error is a connectivity issue (DNS, TCP, timeout).
func isNetworkError(err error) bool {
	if err == nil {
		return false
	}
	// net.Error covers timeouts and DNS failures
	if _, ok := err.(net.Error); ok {
		return true
	}
	// Check wrapped errors
	if urlErr, ok := err.(*url.Error); ok {
		return isNetworkError(urlErr.Err)
	}
	return false
}

const maxRetries = 3

// isAllowedInternalHost validates that rawURL targets an explicit API v2
// in-cluster service host or loopback host before X-Internal-Service is ever
// attached. Any other host (including other in-cluster services) is refused
// fail-closed so the internal token can never leak outside API v2.
func isAllowedInternalHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	switch host {
	case "svc-apiv2.prod.svc.cluster.local",
		"svc-apiv2-dev.dev.svc.cluster.local",
		"localhost",
		"127.0.0.1",
		"::1":
		return true
	default:
		return false
	}
}

// isOAuthBlockedPath returns true for payment, wallet, or agent key-management
// routes (/x402/* or /agents/*) where OAuth Bearer tokens must never be sent.
// Percent-decodes and cleans the path fail-closed so encoded bypasses like
// /api/v1/%78402/... or /api/v1/%61gents/... are blocked client-side.
func isOAuthBlockedPath(rawPath string) bool {
	p := strings.TrimSpace(rawPath)
	if idx := strings.IndexAny(p, "?#"); idx >= 0 {
		p = p[:idx]
	}
	checkSegments := func(s string) bool {
		for _, seg := range strings.Split(strings.ToLower(s), "/") {
			if seg == "x402" || seg == "agents" {
				return true
			}
		}
		return false
	}
	checkPath := func(s string) bool {
		if checkSegments(s) {
			return true
		}
		return checkSegments(stdpath.Clean("/" + s))
	}
	if checkPath(p) {
		return true
	}
	decoded, err := url.PathUnescape(p)
	if err != nil {
		// Fail closed on malformed percent-encoding.
		return true
	}
	if checkPath(decoded) {
		return true
	}
	decoded2, err := url.PathUnescape(decoded)
	if err != nil {
		return true
	}
	if decoded2 != decoded && checkPath(decoded2) {
		return true
	}
	return false
}

func redactAuthorizationHeader(dumpStr, oauthToken string) string {
	if oauthToken != "" {
		dumpStr = strings.ReplaceAll(dumpStr, oauthToken, "[redacted]")
	}
	lines := strings.Split(dumpStr, "\n")
	for i, line := range lines {
		trimmed := strings.TrimRight(line, "\r")
		if colon := strings.IndexByte(trimmed, ':'); colon > 0 {
			if strings.EqualFold(strings.TrimSpace(trimmed[:colon]), "Authorization") {
				suffix := ""
				if strings.HasSuffix(line, "\r") {
					suffix = "\r"
				}
				lines[i] = trimmed[:colon+1] + " [redacted]" + suffix
			}
		}
	}
	return strings.Join(lines, "\n")
}

// Do performs an authenticated API request and returns the raw body.
// It automatically retries on 429 with exponential backoff and wraps
// network errors with user-friendly messages.
func (c *Client) Do(method, path string, params *RequestParams) ([]byte, error) {
	if c.internalToken != "" && !isAllowedInternalHost(c.baseURL) {
		return nil, &APIError{
			StatusCode: http.StatusForbidden,
			Message:    fmt.Sprintf("Refused to send internal service token to non-allowlisted host %q. Allowed hosts: svc-apiv2.prod.svc.cluster.local, svc-apiv2-dev.dev.svc.cluster.local, localhost, 127.0.0.1, ::1.", c.baseURL),
			Endpoint:   path,
		}
	}

	if c.useOAuth && isOAuthBlockedPath(path) {
		return nil, &APIError{
			StatusCode: http.StatusForbidden,
			Message:    "Refused to send OAuth Bearer token to payment, wallet, or agent management endpoint (/x402/* or /agents/*). Run `laevitas login` for data reads or use wallet auth for `/x402/*` and `/agents/*`.",
			Endpoint:   path,
		}
	}

	var oauthToken string
	if c.useOAuth {
		tok, err := oauth.ValidAccessToken(context.Background(), c.baseURL, c.httpClient)
		if err != nil {
			return nil, &APIError{
				StatusCode: http.StatusUnauthorized,
				Message:    fmt.Sprintf("OAuth session invalid or expired: %s. Run `laevitas login`.", err),
				Endpoint:   path,
			}
		}
		oauthToken = tok
	}

	fullURL := c.buildURL(path, params)
	c.LastMeta = RequestMeta{} // reset for each call
	startTime := time.Now()

	usedCredit := false
	oauthRefreshed := false

	for attempt := 0; attempt <= maxRetries; attempt++ {
		req, err := http.NewRequest(method, fullURL, nil)
		if err != nil {
			return nil, fmt.Errorf("creating request: %w", err)
		}

		// Auth — mutually exclusive: X-Internal-Service > apiKey > OAuth Bearer > X-Credit-Token
		if c.internalToken != "" {
			req.Header.Set("X-Internal-Service", c.internalToken)
		} else if c.apiKey != "" {
			req.Header.Set("apiKey", c.apiKey)
		} else if c.useOAuth {
			req.Header.Set("Authorization", "Bearer "+oauthToken)
		} else if c.creditToken != "" {
			req.Header.Set("X-Credit-Token", c.creditToken)
			usedCredit = true
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", fmt.Sprintf("laevitas-cli/%s (+https://github.com/laevitas/cli)", version.Version))

		if c.Verbose {
			dump, _ := httputil.DumpRequestOut(req, false)
			// Redact sensitive headers before printing
			dumpStr := string(dump)
			if c.internalToken != "" {
				dumpStr = strings.ReplaceAll(dumpStr, c.internalToken, "[redacted]")
			}
			if c.apiKey != "" {
				dumpStr = strings.Replace(dumpStr, c.apiKey, config.MaskKey(c.apiKey), -1)
			}
			if c.useOAuth || oauthToken != "" {
				dumpStr = redactAuthorizationHeader(dumpStr, oauthToken)
			}
			if c.creditToken != "" {
				dumpStr = strings.Replace(dumpStr, c.creditToken, config.MaskKey(c.creditToken), -1)
			}
			fmt.Fprintf(os.Stderr, "\n--- REQUEST ---\n%s", dumpStr)
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			if isNetworkError(err) {
				return nil, &NetworkError{Err: err, BaseURL: c.baseURL}
			}
			return nil, fmt.Errorf("request failed: %w", err)
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("reading response: %w", err)
		}

		if c.Verbose {
			fmt.Fprintf(os.Stderr, "\n--- RESPONSE %d ---\n", resp.StatusCode)
			// Print headers
			for k, vals := range resp.Header {
				for _, v := range vals {
					if strings.EqualFold(k, "Authorization") || strings.EqualFold(k, "X-Credit-Token") || strings.EqualFold(k, "Set-Cookie") || strings.EqualFold(k, "X-Internal-Service") {
						v = "[redacted]"
					}
					fmt.Fprintf(os.Stderr, "%s: %s\n", k, v)
				}
			}
			// Print body (redacted and truncated at 2000 chars for readability)
			bodyStr := string(body)
			if c.internalToken != "" {
				bodyStr = strings.ReplaceAll(bodyStr, c.internalToken, "[redacted]")
			}
			if oauthToken != "" {
				bodyStr = strings.ReplaceAll(bodyStr, oauthToken, "[redacted]")
			}
			if c.apiKey != "" {
				bodyStr = strings.ReplaceAll(bodyStr, c.apiKey, config.MaskKey(c.apiKey))
			}
			if c.creditToken != "" {
				bodyStr = strings.ReplaceAll(bodyStr, c.creditToken, config.MaskKey(c.creditToken))
			}
			if len(bodyStr) > 2000 {
				bodyStr = bodyStr[:2000] + "\n... (truncated)"
			}
			fmt.Fprintf(os.Stderr, "\n%s\n", bodyStr)
		}

		// Cache credit token and credits remaining from any response (never in internal-token or OAuth mode)
		if c.internalToken == "" && !c.useOAuth {
			c.extractCreditHeaders(resp)
		}

		if resp.StatusCode == http.StatusOK {
			// Track request metadata
			c.LastMeta.Duration = time.Since(startTime)
			c.LastMeta.ResponseSize = len(body)
			c.LastMeta.Retries = attempt
			if c.internalToken != "" {
				c.LastMeta.PaymentMethod = PaymentMethodInternal
			} else if c.apiKey != "" {
				c.LastMeta.PaymentMethod = PaymentMethodAPIKey
			} else if c.useOAuth {
				c.LastMeta.PaymentMethod = PaymentMethodOAuth
			} else if usedCredit {
				c.LastMeta.PaymentMethod = PaymentMethodCredit
			}
			return body, nil
		}

		// 402: Payment Required — try x402 payment (never in internal-token or OAuth mode)
		if resp.StatusCode == http.StatusPaymentRequired {
			if c.internalToken != "" {
				return nil, &APIError{
					StatusCode: resp.StatusCode,
					Message:    "Internal service request received HTTP 402; x402 payment is disabled in internal-token mode.",
					Endpoint:   path,
				}
			}
			if c.useOAuth {
				return nil, &APIError{
					StatusCode: resp.StatusCode,
					Message:    "OAuth request received HTTP 402; x402 payment fallback is disabled in OAuth mode. Run `laevitas login` or check your plan.",
					Endpoint:   path,
				}
			}
			result, err := c.handlePaymentRequired(method, fullURL, resp, body, path)
			c.LastMeta.Duration = time.Since(startTime)
			return result, err
		}

		apiErr := &APIError{
			StatusCode: resp.StatusCode,
			Message:    string(body),
			Endpoint:   path,
		}

		// 401/403: auth error
		if apiErr.IsAuthError() {
			// Never attempt x402 fallback when using internal-service authentication.
			if c.internalToken != "" {
				apiErr.Message = fmt.Sprintf("Internal service authentication failed (HTTP %d). Check LAEVITAS_INTERNAL_TOKEN.", resp.StatusCode)
				return nil, apiErr
			}
			// OAuth mode: auto-refresh once on 401 and retry; never fall back to x402.
			if c.useOAuth {
				if resp.StatusCode == http.StatusUnauthorized && !oauthRefreshed {
					oauthRefreshed = true
					refreshed, refErr := oauth.RefreshAccessToken(context.Background(), c.baseURL, c.httpClient, true)
					if refErr == nil && refreshed != nil && refreshed.AccessToken != "" {
						oauthToken = refreshed.AccessToken
						attempt--
						continue
					}
				}
				if resp.StatusCode == http.StatusForbidden {
					apiErr.Message = "OAuth access forbidden (HTTP 403). Run `laevitas login`."
				} else {
					apiErr.Message = "OAuth authentication invalid or expired (HTTP 401). Run `laevitas login`."
				}
				return nil, apiErr
			}
			// If wallet is configured (no API key), treat 401 as 402 — trigger x402 payment
			if c.apiKey == "" && (c.paymentClient != nil || c.paymentConfigErr != nil) {
				result, err := c.handlePaymentRequired(method, fullURL, resp, body, path)
				c.LastMeta.Duration = time.Since(startTime)
				return result, err
			}
			apiErr.Message = "API key invalid or expired. Run `laevitas config init` to update."
			return nil, apiErr
		}

		// 429: rate limited — retry with backoff
		if apiErr.IsRateLimit() && attempt < maxRetries {
			wait := retryDelay(resp, attempt)
			fmt.Fprintf(os.Stderr, "\033[33m⚠ Rate limited. Retrying in %s...\033[0m\n", wait.Round(time.Second))
			time.Sleep(wait)
			continue
		}

		return nil, apiErr
	}

	return nil, &APIError{
		StatusCode: http.StatusTooManyRequests,
		Message:    "Rate limited. Max retries exceeded.",
		Endpoint:   path,
	}
}

// extractCreditHeaders caches x402 credit token and remaining credits from response.
func (c *Client) extractCreditHeaders(resp *http.Response) {
	if token := resp.Header.Get("X-Credit-Token"); token != "" {
		c.creditToken = token
		_ = config.SaveCreditTokenFor(c.baseURL, c.WalletAddress(), token)
	}
	if remaining := resp.Header.Get("X-Credits-Remaining"); remaining != "" {
		c.LastMeta.Credits = remaining
	}
}

// handlePaymentRequired processes a 402 response by signing an x402 payment and retrying.
func (c *Client) handlePaymentRequired(method, fullURL string, resp *http.Response, body []byte, path string) ([]byte, error) {
	if c.creditOnly {
		return nil, &PaymentError{StatusCode: http.StatusPaymentRequired, CodeStr: ErrCodePaymentReq,
			Message: "Prepaid credits are unavailable. Run laevitas agent login and agent balance; purchase more with agent quote and agent pay. No payment was signed.", Endpoint: path}
	}
	// If we sent a credit token that was rejected, clear it
	if c.creditToken != "" {
		c.creditToken = ""
		config.ClearCreditTokenFor(c.baseURL, c.WalletAddress())
	}

	// Fail closed if x402 cap configuration was invalid
	if c.paymentConfigErr != nil {
		return nil, &PaymentError{
			StatusCode:  http.StatusPaymentRequired,
			CodeStr:     ErrCodePaymentRejected,
			Message:     fmt.Sprintf("%s; no payment was signed.", c.paymentConfigErr),
			Endpoint:    path,
			ServerReply: string(body),
		}
	}

	// No wallet configured — can't pay
	if c.paymentClient == nil {
		return nil, &PaymentError{
			StatusCode: http.StatusPaymentRequired,
			CodeStr:    ErrCodeWalletNotConfigured,
			Message:    "Payment required but no wallet is configured. Set a wallet key with `laevitas wallet set-key <hex>` or `LAEVITAS_WALLET_KEY=<hex>`, or configure an API key.",
			Endpoint:   path,
		}
	}

	walletAddr := c.paymentClient.Address()

	// Sign payment using x402 protocol
	if c.Verbose {
		fmt.Fprintf(os.Stderr, "\n--- x402: Signing payment with wallet %s ---\n", walletAddr)
	}

	paymentHeaders, err := c.paymentClient.HandlePaymentRequiredForURL(resp, body, fullURL)
	if err != nil {
		var refused *x402.PaymentRefusedError
		if errors.As(err, &refused) {
			return nil, &PaymentError{
				StatusCode:  http.StatusPaymentRequired,
				CodeStr:     ErrCodePaymentRejected,
				Message:     fmt.Sprintf("x402 payment refused: %s", refused.Reason),
				Endpoint:    path,
				WalletAddr:  walletAddr,
				ServerReply: string(body),
			}
		}
		// The x402 SDK returns "insufficient_funds" / "insufficient_balance" when
		// the wallet can't cover the payment. Distinguish that from generic
		// signing failures so agents can branch on .error.code.
		errStr := strings.ToLower(err.Error())
		code := ErrCodePaymentRejected
		humanMsg := fmt.Sprintf("x402 payment signing failed: %s\n  Wallet: %s\n  If this persists, verify the private key is a valid EVM key (0x-prefixed).", err, walletAddr)
		if strings.Contains(errStr, "insufficient") {
			code = ErrCodeInsufficientBalance
			humanMsg = fmt.Sprintf("Insufficient USDC on Base for x402 payment.\n  Wallet: %s\n  Fund this address with USDC on Base mainnet, then retry.", walletAddr)
		}
		return nil, &PaymentError{
			StatusCode:  http.StatusPaymentRequired,
			CodeStr:     code,
			Message:     humanMsg,
			Endpoint:    path,
			WalletAddr:  walletAddr,
			ServerReply: string(body),
		}
	}

	// Retry request with payment signature
	retryReq, err := http.NewRequest(method, fullURL, nil)
	if err != nil {
		return nil, fmt.Errorf("creating retry request: %w", err)
	}

	if c.apiKey != "" {
		retryReq.Header.Set("apiKey", c.apiKey)
	}
	retryReq.Header.Set("Accept", "application/json")
	retryReq.Header.Set("User-Agent", fmt.Sprintf("laevitas-cli/%s (+https://github.com/laevitas/cli)", version.Version))

	// Add payment signature headers
	for k, v := range paymentHeaders {
		retryReq.Header.Set(k, v)
	}

	if c.Verbose {
		dump, _ := httputil.DumpRequestOut(retryReq, false)
		// Redact sensitive headers before printing
		dumpStr := string(dump)
		if c.apiKey != "" {
			dumpStr = strings.Replace(dumpStr, c.apiKey, config.MaskKey(c.apiKey), -1)
		}
		for _, value := range paymentHeaders {
			dumpStr = strings.ReplaceAll(dumpStr, value, "[redacted]")
		}
		fmt.Fprintf(os.Stderr, "\n--- x402 RETRY REQUEST ---\n%s", dumpStr)
	}

	// Go resends a GET by itself when a reused connection drops. The server would refuse the used signature,
	// and a charged payment would look rejected, so a payment gets a new connection.
	c.httpClient.CloseIdleConnections()
	retryResp, err := c.httpClient.Do(retryReq)
	if err != nil {
		return nil, unansweredPayment(err, path, walletAddr)
	}

	retryBody, err := io.ReadAll(retryResp.Body)
	retryResp.Body.Close()
	if err != nil {
		return nil, unansweredPayment(err, path, walletAddr)
	}

	if c.Verbose {
		fmt.Fprintf(os.Stderr, "\n--- x402 RETRY RESPONSE %d ---\n", retryResp.StatusCode)
		for k, vals := range retryResp.Header {
			for _, v := range vals {
				if strings.EqualFold(k, "X-Credit-Token") || strings.EqualFold(k, "Set-Cookie") {
					v = "[redacted]"
				}
				fmt.Fprintf(os.Stderr, "%s: %s\n", k, v)
			}
		}
	}

	// Cache credit token from retry response
	c.extractCreditHeaders(retryResp)

	if retryResp.StatusCode == http.StatusOK {
		c.LastMeta.PaymentMethod = PaymentMethodOnChain
		c.LastMeta.ResponseSize = len(retryBody)
		return retryBody, nil
	}

	// Payment was signed but server rejected it — build a helpful error
	msg := c.buildPaymentErrorMessage(retryResp.StatusCode, retryBody, walletAddr)
	code := ErrCodePaymentRejected
	// A server error does not say what happened to the payment.
	if retryResp.StatusCode == http.StatusConflict || retryResp.StatusCode >= http.StatusInternalServerError {
		code = ErrCodePaymentUnconfirmed
	}
	return nil, &PaymentError{
		StatusCode:  retryResp.StatusCode,
		CodeStr:     code,
		Message:     msg,
		Endpoint:    path,
		WalletAddr:  walletAddr,
		ServerReply: string(retryBody),
	}
}

// unansweredPayment reports a signed payment whose answer was lost, so nobody knows whether it was charged.
func unansweredPayment(err error, path, walletAddr string) *PaymentError {
	return &PaymentError{
		CodeStr:    ErrCodePaymentUnconfirmed,
		Message:    fmt.Sprintf("Your payment is not confirmed, because the connection failed after it was sent. It may have been charged. Do not pay again before you have checked your wallet.\n  Wallet: %s", walletAddr),
		Endpoint:   path,
		WalletAddr: walletAddr,
		Err:        err,
	}
}

// buildPaymentErrorMessage creates a user-friendly error for rejected x402 payments.
func (c *Client) buildPaymentErrorMessage(statusCode int, body []byte, walletAddr string) string {
	// Try to extract error details from response body
	var parsed struct {
		Message      string `json:"message"`
		Error        string `json:"error"`
		ErrorMessage string `json:"errorMessage"`
		ErrorReason  string `json:"errorReason"`
	}
	serverMsg := ""
	if json.Unmarshal(body, &parsed) == nil {
		if parsed.ErrorMessage != "" {
			serverMsg = parsed.ErrorMessage
		} else if parsed.ErrorReason != "" {
			serverMsg = parsed.ErrorReason
		} else if parsed.Message != "" {
			serverMsg = parsed.Message
		} else if parsed.Error != "" {
			serverMsg = parsed.Error
		}
	}
	if serverMsg == "" && len(body) > 2 {
		// Use raw body if it's not just "{}"
		serverMsg = string(body)
	}

	switch statusCode {
	case http.StatusPaymentRequired:
		msg := "Payment rejected by server."
		if serverMsg != "" {
			msg = fmt.Sprintf("Payment rejected: %s", serverMsg)
		}
		msg += fmt.Sprintf("\n  Wallet:  %s", walletAddr)
		msg += "\n  Check:   Does this wallet have USDC on Base chain?"
		msg += "\n  Verify:  Run `laevitas config show` to confirm wallet address"
		return msg
	case http.StatusForbidden:
		return fmt.Sprintf("Payment forbidden: %s\n  The server rejected the payment signature.", serverMsg)
	case http.StatusConflict:
		if serverMsg != "" {
			return serverMsg
		}
		return "Your payment is still being confirmed. Do not pay again."
	default:
		if statusCode >= http.StatusInternalServerError {
			if parsed.Message != "" {
				return fmt.Sprintf("Request failed (HTTP %d): %s\n  Check your wallet before you pay again.", statusCode, parsed.Message)
			}
			return fmt.Sprintf("Request failed (HTTP %d) after your payment was sent. It may have been charged. Do not pay again before you have checked your wallet.\n  Wallet: %s", statusCode, walletAddr)
		}
		if serverMsg != "" {
			return fmt.Sprintf("Payment failed (HTTP %d): %s", statusCode, serverMsg)
		}
		return fmt.Sprintf("Payment failed (HTTP %d). Run with --verbose for details.", statusCode)
	}
}

// retryDelay calculates how long to wait before retrying a 429.
// Uses Retry-After header if present, otherwise exponential backoff.
func retryDelay(resp *http.Response, attempt int) time.Duration {
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		if secs, err := strconv.Atoi(ra); err == nil {
			return time.Duration(secs) * time.Second
		}
	}
	// Exponential backoff: 2s, 4s, 8s
	return time.Duration(1<<uint(attempt+1)) * time.Second
}

// APIResponse is the standard V2 API response wrapper.
type APIResponse struct {
	Data       json.RawMessage `json:"data"`
	Count      int             `json:"count,omitempty"`
	Meta       *ResponseMeta   `json:"meta,omitempty"`
	NextCursor string          `json:"next_cursor,omitempty"`
}

// ResponseMeta contains pagination metadata.
type ResponseMeta struct {
	NextCursor string `json:"next_cursor,omitempty"`
}

// Get is a convenience wrapper for GET requests.
func (c *Client) Get(path string, params *RequestParams) ([]byte, error) {
	return c.Do(http.MethodGet, path, params)
}

// GetJSON performs a GET and unmarshals into the provided target.
func (c *Client) GetJSON(path string, params *RequestParams, target interface{}) error {
	body, err := c.Get(path, params)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, target)
}
