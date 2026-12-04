package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
)

// PKCE holds an RFC 7636 S256 verifier, challenge, and CSRF state token.
type PKCE struct {
	Verifier  string
	Challenge string
	Method    string
	State     string
}

// GeneratePKCE generates a 32-byte base64url PKCE verifier (43 chars),
// its S256 code challenge, and a 32-byte base64url state token.
func GeneratePKCE() (*PKCE, error) {
	verifierBytes := make([]byte, 32)
	if _, err := rand.Read(verifierBytes); err != nil {
		return nil, fmt.Errorf("generating PKCE verifier: %w", err)
	}
	stateBytes := make([]byte, 32)
	if _, err := rand.Read(stateBytes); err != nil {
		return nil, fmt.Errorf("generating OAuth state: %w", err)
	}
	verifier := base64.RawURLEncoding.EncodeToString(verifierBytes)
	state := base64.RawURLEncoding.EncodeToString(stateBytes)
	return &PKCE{
		Verifier:  verifier,
		Challenge: ComputeS256Challenge(verifier),
		Method:    "S256",
		State:     state,
	}, nil
}

// ComputeS256Challenge computes BASE64URL-ENCODE(SHA256(ASCII(verifier))).
func ComputeS256Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// ValidateState compares expected and received OAuth state values in constant time.
func ValidateState(expected, actual string) bool {
	if expected == "" || actual == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(actual)) == 1
}

// ValidateLoopbackRedirectURI checks that redirectURI is an explicit loopback
// HTTP callback URI with a non-zero port and /callback path (RFC 8252).
func ValidateLoopbackRedirectURI(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("invalid redirect URI: %w", err)
	}
	if strings.ToLower(u.Scheme) != "http" {
		return fmt.Errorf("loopback redirect URI must use http scheme: %q", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("loopback redirect URI must not contain userinfo, query, or fragment: %q", raw)
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "::1" {
		return fmt.Errorf("loopback redirect URI must bind to 127.0.0.1 or ::1, got %q", host)
	}
	if u.Port() == "" || u.Port() == "0" {
		return fmt.Errorf("loopback redirect URI must include an explicit non-zero port: %q", raw)
	}
	if u.Path != "/callback" {
		return fmt.Errorf("loopback redirect URI must use /callback path, got %q", u.Path)
	}
	return nil
}

// ValidateBrowserRedirectURI checks that redirectURI is an exact /oauth/callback
// URI on HTTPS (or HTTP loopback for local development / Playwright tests) with
// no userinfo, query parameters, or fragment.
func ValidateBrowserRedirectURI(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("invalid browser redirect URI: %w", err)
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("browser redirect URI must not contain userinfo, query, or fragment: %q", raw)
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return fmt.Errorf("invalid browser redirect URI host: %q", raw)
	}
	if scheme != "https" && !(scheme == "http" && isLoopbackHost(host)) {
		return fmt.Errorf("browser redirect URI must use https (or http on loopback): %q", raw)
	}
	if u.Path != "/oauth/callback" {
		return fmt.Errorf("browser redirect URI must use /oauth/callback path, got %q", u.Path)
	}
	return nil
}
