package oauth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/laevitas/cli/internal/browser"
	"github.com/laevitas/cli/internal/config"
)

// Token represents a persisted per-origin OAuth session stored in its own
// 0600 file (~/.config/laevitas/oauth-<sha256(origin)[:16]>.json) — never in config.json.
type Token struct {
	Origin       string    `json:"origin"`
	ClientID     string    `json:"client_id"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	Scope        string    `json:"scope,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitempty"`
	Email        string    `json:"email,omitempty"`
	UserID       string    `json:"user_id,omitempty"`
	Plan         string    `json:"plan,omitempty"`
}

// IsExpired reports whether the access token is empty or expires within skew.
func (t *Token) IsExpired(skew time.Duration) bool {
	if t == nil || strings.TrimSpace(t.AccessToken) == "" {
		return true
	}
	if t.ExpiresAt.IsZero() {
		return false
	}
	return time.Until(t.ExpiresAt) <= skew
}

// isLoopbackHost reports whether host is an explicit loopback hostname or IP.
func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// CanonicalOrigin validates and normalizes an API origin URL.
// Lowercases scheme/host, strips trailing DNS dot, strips default ports
// (443 for https, 80 for http), formats IPv6 cleanly, and enforces HTTPS
// unless the target host is loopback (localhost, 127.0.0.1, ::1).
func CanonicalOrigin(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		trimmed = config.DefaultBaseURL
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("invalid OAuth origin %q", raw)
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return "", fmt.Errorf("invalid OAuth origin %q", raw)
	}
	if scheme != "https" && !(scheme == "http" && isLoopbackHost(host)) {
		return "", fmt.Errorf("OAuth origin %q must use HTTPS (HTTP is only allowed for localhost, 127.0.0.1, or ::1)", raw)
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	var hostPort string
	switch {
	case port != "":
		hostPort = net.JoinHostPort(host, port)
	case strings.Contains(host, ":"):
		hostPort = "[" + host + "]"
	default:
		hostPort = host
	}
	return scheme + "://" + hostPort, nil
}

// ValidateEndpointURL validates an OAuth endpoint URL (which may include a path).
// Enforces HTTPS unless the target host is loopback (localhost, 127.0.0.1, ::1).
func ValidateEndpointURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("invalid OAuth endpoint URL %q", raw)
	}
	_, err = CanonicalOrigin(u.Scheme + "://" + u.Host)
	return err
}

// ValidateEndpointForOrigin validates raw as an OAuth endpoint URL AND pins its
// normalized origin strictly to expectedCanonical (preventing cross-origin
// redirection, SSRF to loopback from HTTPS origins, or scheme downgrades).
func ValidateEndpointForOrigin(raw, expectedCanonical string) error {
	canonicalExpected, err := CanonicalOrigin(expectedCanonical)
	if err != nil {
		return err
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("invalid OAuth endpoint URL %q", raw)
	}
	endpointOrigin, err := CanonicalOrigin(u.Scheme + "://" + u.Host)
	if err != nil {
		return err
	}
	if endpointOrigin != canonicalExpected {
		return fmt.Errorf("OAuth endpoint %q origin %q does not match pinned origin %q", raw, endpointOrigin, canonicalExpected)
	}
	return nil
}

// TokenPath returns the per-origin 0600 token path:
// ~/.config/laevitas/oauth-<sha256(origin)[:16]>.json
func TokenPath(origin string) (string, error) {
	canonical, err := CanonicalOrigin(origin)
	if err != nil {
		return "", err
	}
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(canonical))
	prefix := hex.EncodeToString(sum[:])[:16]
	return filepath.Join(dir, "oauth-"+prefix+".json"), nil
}

// LoadToken reads the stored OAuth token for origin from disk (native) or from
// the tab-local browser bridge (WASM, backed strictly by memory / sessionStorage).
func LoadToken(origin string) (*Token, error) {
	canonical, err := CanonicalOrigin(origin)
	if err != nil {
		return nil, err
	}
	if browser.Enabled {
		bt, ok := browser.CurrentOAuth(canonical)
		if !ok {
			return nil, ErrNotLoggedIn
		}
		clientID := strings.TrimSpace(bt.ClientID)
		if clientID == "" {
			clientID = BrowserClientID
		}
		return &Token{
			Origin:       canonical,
			ClientID:     clientID,
			AccessToken:  bt.AccessToken,
			RefreshToken: bt.RefreshToken,
			Scope:        bt.Scope,
			ExpiresAt:    bt.ExpiresAt,
			Email:        bt.Email,
			UserID:       bt.UserID,
			Plan:         bt.Plan,
		}, nil
	}
	path, err := TokenPath(canonical)
	if err != nil {
		return nil, err
	}
	// #nosec G304 -- path is derived from config.Dir() plus a deterministic sha256 prefix.
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotLoggedIn
		}
		return nil, err
	}
	var tok Token
	if err := json.Unmarshal(data, &tok); err != nil {
		return nil, fmt.Errorf("corrupt OAuth token file: %w", err)
	}
	storedOrigin, originErr := CanonicalOrigin(tok.Origin)
	if originErr != nil || storedOrigin != canonical {
		return nil, ErrNotLoggedIn
	}
	if strings.TrimSpace(tok.AccessToken) == "" && strings.TrimSpace(tok.RefreshToken) == "" {
		return nil, ErrNotLoggedIn
	}
	tok.Origin = canonical
	if tok.ClientID == "" {
		tok.ClientID = DefaultClientID
	}
	return &tok, nil
}

// HasToken reports whether a non-empty OAuth token exists for origin.
func HasToken(origin string) bool {
	tok, err := LoadToken(origin)
	return err == nil && tok != nil
}

// SaveToken persists tok atomically with 0600 permissions via config.WritePrivateFile
// on native platforms, or stores it in tab-local memory/sessionStorage in browser WASM.
func SaveToken(tok *Token) error {
	if tok == nil {
		return errors.New("nil OAuth token")
	}
	canonical, err := CanonicalOrigin(tok.Origin)
	if err != nil {
		return err
	}
	if browser.Enabled {
		clientID := strings.TrimSpace(tok.ClientID)
		if clientID == "" {
			clientID = BrowserClientID
		}
		browser.SaveOAuth(browser.OAuthToken{
			Origin:       canonical,
			ClientID:     clientID,
			AccessToken:  tok.AccessToken,
			RefreshToken: tok.RefreshToken,
			Scope:        tok.Scope,
			ExpiresAt:    tok.ExpiresAt,
			Email:        tok.Email,
			UserID:       tok.UserID,
			Plan:         tok.Plan,
		})
		return nil
	}
	path, err := TokenPath(canonical)
	if err != nil {
		return err
	}
	copyTok := *tok
	copyTok.Origin = canonical
	if copyTok.ClientID == "" {
		copyTok.ClientID = DefaultClientID
	}
	// #nosec G117 -- OAuth tokens are intentionally persisted in a dedicated 0600 file, never config.json.
	data, err := json.MarshalIndent(&copyTok, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return config.WritePrivateFile(path, data)
}

// ClearToken removes the stored OAuth token for origin if it exists.
func ClearToken(origin string) error {
	canonical, err := CanonicalOrigin(origin)
	if err != nil {
		return err
	}
	if browser.Enabled {
		browser.ClearOAuth(canonical)
		return nil
	}
	path, err := TokenPath(canonical)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
