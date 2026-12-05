package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/laevitas/cli/internal/version"
)

const (
	// DefaultClientID is the public OAuth client ID for the native Laevitas CLI.
	DefaultClientID = "laevitas-cli"

	// BrowserClientID is the public OAuth client ID for the browser WebAssembly terminal.
	BrowserClientID = "laevitas-terminal"

	// DefaultScope requests market-data reads, AI assistant asks, and refresh tokens.
	DefaultScope = "read ask offline_access"

	// BrowserScope requests market-data reads and AI assistant asks for browser PKCE sessions.
	BrowserScope = "read ask"

	// DefaultHTTPTimeout caps discovery, token exchange, refresh, revoke, and userinfo calls.
	DefaultHTTPTimeout = 15 * time.Second

	// DefaultBrowserLoginTimeout caps waiting for the local loopback OAuth callback.
	DefaultBrowserLoginTimeout = 5 * time.Minute

	// RefreshSkew proactively refreshes tokens expiring within this window.
	RefreshSkew = 60 * time.Second

	// DeviceGrantType is the RFC 8628 grant_type for OAuth 2.0 Device Authorization Grant.
	DeviceGrantType = "urn:ietf:params:oauth:grant-type:device_code"

	// Stable OAuth error codes surfaced to CLI commands.
	ErrCodeAuthExpired  = "AUTH_EXPIRED"
	ErrCodeAccessDenied = "ACCESS_DENIED"
	ErrCodeOAuthError   = "OAUTH_ERROR"
)

// ErrNotLoggedIn is returned when no local OAuth token exists for the requested origin.
var ErrNotLoggedIn = errors.New("no OAuth session found")

// AuthError represents a structured OAuth failure with a stable code and suggestion.
// Error messages never contain raw access or refresh tokens.
type AuthError struct {
	CodeStr    string
	StatusCode int
	Message    string
	Suggestion string
}

func (e *AuthError) Error() string {
	return e.Message
}

// Code returns the stable machine-readable error code.
func (e *AuthError) Code() string {
	if e.CodeStr != "" {
		return e.CodeStr
	}
	return ErrCodeOAuthError
}

// NullableInt distinguishes between an omitted JSON field, an explicit JSON null,
// and an integer value (e.g. history_months: null = unlimited, 0 = inactive, N = N months).
type NullableInt struct {
	Set   bool
	Valid bool
	Value int
}

// UnmarshalJSON implements json.Unmarshaler.
func (n *NullableInt) UnmarshalJSON(data []byte) error {
	n.Set = true
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "null" {
		n.Valid = false
		n.Value = 0
		return nil
	}
	var v int
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	n.Valid = true
	n.Value = v
	return nil
}

// MarshalJSON implements json.Marshaler.
func (n NullableInt) MarshalJSON() ([]byte, error) {
	if !n.Valid {
		return []byte("null"), nil
	}
	return json.Marshal(n.Value)
}

// UserInfo holds account metadata returned by GET /oauth/userinfo.
type UserInfo struct {
	Sub           string      `json:"sub,omitempty"`
	UserID        string      `json:"user_id,omitempty"`
	Email         string      `json:"email,omitempty"`
	Name          string      `json:"name,omitempty"`
	ClientID      string      `json:"client_id,omitempty"`
	Plan          string      `json:"plan,omitempty"`
	Tier          string      `json:"tier,omitempty"`
	Scopes        []string    `json:"scopes,omitempty"`
	Scope         string      `json:"scope,omitempty"`
	HistoryMonths NullableInt `json:"history_months"`
	HasAPIAccess  *bool       `json:"has_api_access,omitempty"`
	ExpiresAt     string      `json:"expires_at,omitempty"`
	HistoryLimit  string      `json:"history_limit,omitempty"`
	HistoryDays   int         `json:"history_days,omitempty"`
}

// EffectiveUserID returns user_id falling back to OIDC sub.
func (u *UserInfo) EffectiveUserID() string {
	if u == nil {
		return ""
	}
	if strings.TrimSpace(u.UserID) != "" {
		return strings.TrimSpace(u.UserID)
	}
	return strings.TrimSpace(u.Sub)
}

// EffectivePlan returns plan falling back to tier.
func (u *UserInfo) EffectivePlan() string {
	if u == nil {
		return ""
	}
	if strings.TrimSpace(u.Plan) != "" {
		return strings.TrimSpace(u.Plan)
	}
	return strings.TrimSpace(u.Tier)
}

// EffectiveScopes returns scopes normalized as a slice of non-empty tokens.
func (u *UserInfo) EffectiveScopes() []string {
	if u == nil {
		return nil
	}
	if len(u.Scopes) > 0 {
		out := make([]string, 0, len(u.Scopes))
		for _, s := range u.Scopes {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	}
	return SplitScopes(u.Scope)
}

// FormatHistoryLimit renders history_months (null = "unlimited", 0 = "none (inactive)",
// > 0 = "%d months") with fallback to legacy history_limit / history_days fields.
func (u *UserInfo) FormatHistoryLimit() string {
	if u == nil {
		return ""
	}
	if u.HistoryMonths.Set {
		if !u.HistoryMonths.Valid {
			return "unlimited"
		}
		if u.HistoryMonths.Value <= 0 {
			return "none (inactive)"
		}
		return fmt.Sprintf("%d months", u.HistoryMonths.Value)
	}
	if s := strings.TrimSpace(u.HistoryLimit); s != "" {
		return s
	}
	if u.HistoryDays > 0 {
		return fmt.Sprintf("%d days", u.HistoryDays)
	}
	return ""
}

// SplitScopes parses a space-separated OAuth scope string into distinct tokens.
func SplitScopes(scope string) []string {
	fields := strings.Fields(scope)
	if len(fields) == 0 {
		return nil
	}
	return fields
}

// HasScope reports whether the space-separated OAuth scope string contains target.
func HasScope(scope, target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return false
	}
	for _, s := range SplitScopes(scope) {
		if s == target {
			return true
		}
	}
	return false
}

// NegotiateScope resolves the OAuth scope string to request during login.
// When requested is non-empty (caller supplied an explicit custom scope), it is
// returned as-is. Otherwise, when scopesSupported is non-empty (advertised via
// RFC 8414 discovery), defaultScope is filtered to only scopes present in
// scopesSupported while preserving order. If scopesSupported is empty or yields
// no overlap, defaultScope is returned unchanged.
func NegotiateScope(requested, defaultScope string, scopesSupported []string) string {
	if trimmed := strings.TrimSpace(requested); trimmed != "" {
		return trimmed
	}
	if len(scopesSupported) == 0 {
		return defaultScope
	}
	supported := make(map[string]struct{}, len(scopesSupported))
	for _, s := range scopesSupported {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			supported[trimmed] = struct{}{}
		}
	}
	if len(supported) == 0 {
		return defaultScope
	}
	var kept []string
	for _, tok := range SplitScopes(defaultScope) {
		if _, ok := supported[tok]; ok {
			kept = append(kept, tok)
		}
	}
	if len(kept) == 0 {
		return defaultScope
	}
	return strings.Join(kept, " ")
}

// BrowserLoginOptions configures the interactive browser PKCE login flow.
type BrowserLoginOptions struct {
	Origin         string
	ClientID       string
	Scope          string
	NoBrowser      bool
	Timeout        time.Duration
	HTTPClient     *http.Client
	OpenBrowser    func(string) error
	OnAuthorizeURL func(string)
}

// DeviceCodePrompt carries the verification URL and short user code for headless login.
type DeviceCodePrompt struct {
	Origin          string `json:"origin,omitempty"`
	VerificationURI string `json:"verification_uri"`
	UserCode        string `json:"user_code"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

// APIKeyFallbackURI returns the canonical API-hosted device verification URL
// (<origin>/oauth/device) for users who prefer signing in with an API key.
func (p DeviceCodePrompt) APIKeyFallbackURI() string {
	origin := strings.TrimRight(strings.TrimSpace(p.Origin), "/")
	if origin == "" {
		return ""
	}
	return origin + "/oauth/device"
}

// FormatInstructions renders clean single-step CLI device login instructions
// without ever embedding the user code in a URL.
func (p DeviceCodePrompt) FormatInstructions(codeStart, codeEnd string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n  Open %s in your browser and enter code: %s%s%s\n",
		p.VerificationURI, codeStart, p.UserCode, codeEnd)
	if fallback := p.APIKeyFallbackURI(); fallback != "" && !strings.EqualFold(p.VerificationURI, fallback) {
		fmt.Fprintf(&b, "  Signing in with an API key instead? Use %s\n", fallback)
	}
	b.WriteString("  Waiting for authorization...\n")
	return b.String()
}

// DeviceLoginOptions configures the RFC 8628 device authorization flow.
type DeviceLoginOptions struct {
	Origin     string
	ClientID   string
	Scope      string
	HTTPClient *http.Client
	OnPrompt   func(DeviceCodePrompt)
	Sleep      func(context.Context, time.Duration) error
}

// RevokeResult reports both local cleanup and remote revocation status.
type RevokeResult struct {
	HadLocalToken bool
	RemoteRevoked bool
	Warning       string
}

type tokenResponse struct {
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	TokenType        string `json:"token_type"`
	Scope            string `json:"scope"`
	ExpiresIn        int64  `json:"expires_in"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

var (
	ansiOSCRe = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	ansiCSIRe = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
)

// SanitizeTerminalText removes ANSI escape sequences and ASCII control characters
// from untrusted remote strings (e.g. OAuth error/error_description) before display.
func SanitizeTerminalText(s string) string {
	if s == "" {
		return ""
	}
	s = ansiOSCRe.ReplaceAllString(s, "")
	s = ansiCSIRe.ReplaceAllString(s, "")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\t' || r == '\n' || r == '\r' {
			b.WriteByte(' ')
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func userAgent() string {
	return fmt.Sprintf("laevitas-cli/%s (+https://github.com/laevitas/cli)", version.Version)
}

// safeHTTPClient clones base (or creates a default client) and ALWAYS enforces
// redirect refusal and a bounded timeout so credentials can never follow redirects.
func safeHTTPClient(base *http.Client) *http.Client {
	if base == nil {
		return DefaultHTTPClient()
	}
	copied := *base
	if copied.Timeout <= 0 {
		copied.Timeout = DefaultHTTPTimeout
	}
	copied.CheckRedirect = refuseRedirects
	return &copied
}

func refuseRedirects(_ *http.Request, _ []*http.Request) error {
	return http.ErrUseLastResponse
}

func postFormJSON(ctx context.Context, endpoint, canonicalOrigin string, form url.Values, httpClient *http.Client) (int, []byte, error) {
	if err := ValidateEndpointForOrigin(endpoint, canonicalOrigin); err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent())

	client := safeHTTPClient(httpClient)
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return resp.StatusCode, nil, &AuthError{
			CodeStr:    ErrCodeOAuthError,
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("OAuth endpoint returned unexpected redirect (HTTP %d); redirects are refused.", resp.StatusCode),
			Suggestion: "Verify --base-url / LAEVITAS_API_BASE_URL points directly to the API origin.",
		}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

func parseTokenResponse(status int, body []byte) (*tokenResponse, error) {
	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		if status >= 400 {
			return nil, fmt.Errorf("token endpoint returned HTTP %d", status)
		}
		return nil, fmt.Errorf("invalid token response: %w", err)
	}
	return &tr, nil
}
