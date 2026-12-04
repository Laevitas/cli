// Package browser connects the browser build to its tab-local wallet and OAuth sessions.
// Native binaries never read browser credentials or use the JavaScript bridge.
package browser

import (
	"strings"
	"time"
)

type Session struct {
	Origin       string         `json:"origin"`
	Wallet       string         `json:"wallet"`
	Network      string         `json:"network"`
	SessionToken string         `json:"sessionToken"`
	CreditToken  string         `json:"creditToken"`
	ExpiresAt    time.Time      `json:"expiresAt"`
	Account      map[string]any `json:"account"`
}

// OAuthToken mirrors the tab-local OAuth session passed from the browser worker.
// It lives strictly in worker memory / browser sessionStorage (never localStorage).
type OAuthToken struct {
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

func valid(s Session, origin string) bool {
	return s.Origin == origin && s.Wallet != "" && s.SessionToken != "" && time.Until(s.ExpiresAt) > 0 && time.Until(s.ExpiresAt) <= 16*time.Minute
}

func validOAuth(t OAuthToken, origin string) bool {
	if strings.TrimSpace(t.Origin) == "" || !strings.EqualFold(strings.TrimRight(t.Origin, "/"), strings.TrimRight(origin, "/")) {
		return false
	}
	return strings.TrimSpace(t.AccessToken) != "" || strings.TrimSpace(t.RefreshToken) != ""
}
