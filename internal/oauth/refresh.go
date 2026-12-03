package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ValidAccessToken loads the stored OAuth token for origin, refreshing it via
// POST /oauth/token if expiring within 60s, and returns a valid access token.
func ValidAccessToken(ctx context.Context, origin string, httpClient *http.Client) (string, error) {
	tok, err := RefreshAccessToken(ctx, origin, httpClient, false)
	if err != nil {
		return "", err
	}
	return tok.AccessToken, nil
}

// RefreshAccessToken loads the stored OAuth token for origin. When forceRefresh
// is true or the access token is empty / expiring within 60s, it exchanges the
// stored refresh token at POST /oauth/token, persists rotated tokens (0600),
// and returns the updated Token.
func RefreshAccessToken(ctx context.Context, origin string, httpClient *http.Client, forceRefresh bool) (*Token, error) {
	canonical, err := CanonicalOrigin(origin)
	if err != nil {
		return nil, err
	}
	tok, err := LoadToken(canonical)
	if err != nil {
		return nil, err
	}

	needsRefresh := forceRefresh ||
		strings.TrimSpace(tok.AccessToken) == "" ||
		(!tok.ExpiresAt.IsZero() && time.Until(tok.ExpiresAt) <= RefreshSkew)

	if !needsRefresh {
		return tok, nil
	}

	if strings.TrimSpace(tok.RefreshToken) == "" {
		return nil, &AuthError{
			CodeStr:    ErrCodeAuthExpired,
			StatusCode: http.StatusUnauthorized,
			Message:    "OAuth session expired and cannot be refreshed.",
			Suggestion: "Run `laevitas login` (or `laevitas login --device` on headless machines).",
		}
	}

	meta, err := Discover(ctx, canonical, httpClient)
	if err != nil {
		return nil, err
	}

	clientID := tok.ClientID
	if clientID == "" {
		clientID = DefaultClientID
	}

	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tok.RefreshToken},
		"client_id":     {clientID},
	}

	status, body, err := postFormJSON(ctx, meta.TokenEndpoint, form, httpClient)
	if err != nil {
		return nil, err
	}

	tr, parseErr := parseTokenResponse(status, body)
	if status < 200 || status >= 300 || (tr != nil && tr.Error != "") {
		detail := fmt.Sprintf("HTTP %d", status)
		if tr != nil && tr.ErrorDescription != "" {
			detail = tr.ErrorDescription
		} else if tr != nil && tr.Error != "" {
			detail = tr.Error
		}
		return nil, &AuthError{
			CodeStr:    ErrCodeAuthExpired,
			StatusCode: http.StatusUnauthorized,
			Message:    fmt.Sprintf("OAuth session expired or revoked (%s).", detail),
			Suggestion: "Run `laevitas login` (or `laevitas login --device` on headless machines).",
		}
	}
	if parseErr != nil || tr == nil || strings.TrimSpace(tr.AccessToken) == "" {
		return nil, &AuthError{
			CodeStr:    ErrCodeAuthExpired,
			StatusCode: http.StatusUnauthorized,
			Message:    "OAuth refresh response did not contain a valid access token.",
			Suggestion: "Run `laevitas login` (or `laevitas login --device` on headless machines).",
		}
	}

	updated := *tok
	updated.Origin = canonical
	updated.ClientID = clientID
	updated.AccessToken = tr.AccessToken
	if strings.TrimSpace(tr.RefreshToken) != "" {
		updated.RefreshToken = tr.RefreshToken
	}
	if strings.TrimSpace(tr.Scope) != "" {
		updated.Scope = strings.TrimSpace(tr.Scope)
	}
	if tr.ExpiresIn > 0 {
		updated.ExpiresAt = time.Now().UTC().Add(time.Duration(tr.ExpiresIn) * time.Second)
	} else {
		updated.ExpiresAt = time.Time{}
	}

	if err := SaveToken(&updated); err != nil {
		return nil, fmt.Errorf("saving refreshed OAuth token: %w", err)
	}
	return &updated, nil
}

// RevokeAndClear revokes both refresh_token and access_token at POST /oauth/revoke
// (best-effort) and always deletes the local 0600 token file for origin.
func RevokeAndClear(ctx context.Context, origin string, httpClient *http.Client) error {
	canonical, err := CanonicalOrigin(origin)
	if err != nil {
		return err
	}

	tok, loadErr := LoadToken(canonical)
	// Always clear the local token file regardless of remote revocation outcome.
	defer func() {
		_ = ClearToken(canonical)
	}()

	if loadErr == nil && tok != nil {
		meta, discErr := Discover(ctx, canonical, httpClient)
		if discErr == nil && meta != nil && meta.RevocationEndpoint != "" {
			clientID := tok.ClientID
			if clientID == "" {
				clientID = DefaultClientID
			}
			if strings.TrimSpace(tok.RefreshToken) != "" {
				_, _, _ = postFormJSON(ctx, meta.RevocationEndpoint, url.Values{
					"token":           {tok.RefreshToken},
					"token_type_hint": {"refresh_token"},
					"client_id":       {clientID},
				}, httpClient)
			}
			if strings.TrimSpace(tok.AccessToken) != "" {
				_, _, _ = postFormJSON(ctx, meta.RevocationEndpoint, url.Values{
					"token":           {tok.AccessToken},
					"token_type_hint": {"access_token"},
					"client_id":       {clientID},
				}, httpClient)
			}
		}
	}

	return ClearToken(canonical)
}

// WhoAmI fetches account metadata from GET /oauth/userinfo using accessToken.
func WhoAmI(ctx context.Context, origin, accessToken string, httpClient *http.Client) (*UserInfo, error) {
	canonical, err := CanonicalOrigin(origin)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(accessToken) == "" {
		return nil, &AuthError{
			CodeStr:    ErrCodeAuthExpired,
			StatusCode: http.StatusUnauthorized,
			Message:    "No access token available.",
			Suggestion: "Run `laevitas login` (or `laevitas login --device` on headless machines).",
		}
	}

	meta, err := Discover(ctx, canonical, httpClient)
	if err != nil {
		return nil, err
	}
	if err := ValidateEndpointURL(meta.UserInfoEndpoint); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, meta.UserInfoEndpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent())

	client := safeHTTPClient(httpClient)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, &AuthError{
			CodeStr:    ErrCodeOAuthError,
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("Userinfo endpoint returned unexpected redirect (HTTP %d); redirects are refused.", resp.StatusCode),
			Suggestion: "Verify --base-url / LAEVITAS_API_BASE_URL points directly to the API origin.",
		}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, &AuthError{
			CodeStr:    ErrCodeAuthExpired,
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("OAuth session rejected by userinfo endpoint (HTTP %d).", resp.StatusCode),
			Suggestion: "Run `laevitas login` (or `laevitas login --device` on headless machines).",
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &AuthError{
			CodeStr:    ErrCodeOAuthError,
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("Userinfo request failed (HTTP %d).", resp.StatusCode),
		}
	}

	var info UserInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, fmt.Errorf("decoding userinfo response: %w", err)
	}
	return &info, nil
}
