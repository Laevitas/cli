package oauth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

// isLoopbackHost reports whether host is an explicit loopback hostname or IP.
func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// CanonicalOrigin validates and normalizes an API origin URL.
// Enforces HTTPS unless the target host is loopback (localhost, 127.0.0.1, ::1).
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
	if scheme != "https" && !(scheme == "http" && isLoopbackHost(u.Hostname())) {
		return "", fmt.Errorf("OAuth origin %q must use HTTPS (HTTP is only allowed for localhost, 127.0.0.1, or ::1)", raw)
	}
	return strings.ToLower(scheme + "://" + u.Host), nil
}

// ValidateEndpointURL validates an OAuth endpoint URL (which may include a path).
// Enforces HTTPS unless the target host is loopback (localhost, 127.0.0.1, ::1).
func ValidateEndpointURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("invalid OAuth endpoint URL %q", raw)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && !(scheme == "http" && isLoopbackHost(u.Hostname())) {
		return fmt.Errorf("OAuth endpoint %q must use HTTPS (HTTP is only allowed for localhost, 127.0.0.1, or ::1)", raw)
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

// LoadToken reads the stored OAuth token for origin from disk.
func LoadToken(origin string) (*Token, error) {
	if browser.Enabled {
		return nil, ErrNotLoggedIn
	}
	canonical, err := CanonicalOrigin(origin)
	if err != nil {
		return nil, err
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
	if !strings.EqualFold(strings.TrimRight(tok.Origin, "/"), canonical) {
		return nil, ErrNotLoggedIn
	}
	if strings.TrimSpace(tok.AccessToken) == "" && strings.TrimSpace(tok.RefreshToken) == "" {
		return nil, ErrNotLoggedIn
	}
	if tok.ClientID == "" {
		tok.ClientID = DefaultClientID
	}
	return &tok, nil
}

// HasToken reports whether a non-empty local OAuth token file exists for origin.
func HasToken(origin string) bool {
	if browser.Enabled {
		return false
	}
	tok, err := LoadToken(origin)
	return err == nil && tok != nil
}

// SaveToken persists tok atomically with 0600 permissions via config.WritePrivateFile.
func SaveToken(tok *Token) error {
	if browser.Enabled {
		return fmt.Errorf("OAuth login storage is unavailable in browser mode")
	}
	if tok == nil {
		return errors.New("nil OAuth token")
	}
	canonical, err := CanonicalOrigin(tok.Origin)
	if err != nil {
		return err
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

// ClearToken removes the stored OAuth token file for origin if it exists.
func ClearToken(origin string) error {
	if browser.Enabled {
		return nil
	}
	path, err := TokenPath(origin)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
