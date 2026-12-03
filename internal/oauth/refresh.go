package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

var (
	refreshMuMapLock  sync.Mutex
	refreshMuByOrigin = map[string]*sync.Mutex{}
)

func originRefreshMutex(canonical string) *sync.Mutex {
	refreshMuMapLock.Lock()
	defer refreshMuMapLock.Unlock()
	mu, ok := refreshMuByOrigin[canonical]
	if !ok {
		mu = &sync.Mutex{}
		refreshMuByOrigin[canonical] = mu
	}
	return mu
}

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
// is true or the access token is empty / expiring within 60s, it acquires a
// per-origin lock, re-checks disk state, exchanges the refresh token at
// POST /oauth/token, persists rotated tokens (0600), and returns the updated Token.
// On invalid_grant, it immediately clears the dead local token file.
func RefreshAccessToken(ctx context.Context, origin string, httpClient *http.Client, forceRefresh bool) (*Token, error) {
	canonical, err := CanonicalOrigin(origin)
	if err != nil {
		return nil, err
	}
	tok, err := LoadToken(canonical)
	if err != nil {
		return nil, err
	}

	tokenIsFresh := func(t *Token) bool {
		return strings.TrimSpace(t.AccessToken) != "" &&
			(t.ExpiresAt.IsZero() || time.Until(t.ExpiresAt) > RefreshSkew)
	}

	if !forceRefresh && tokenIsFresh(tok) {
		return tok, nil
	}

	initialAccess := tok.AccessToken

	mu := originRefreshMutex(canonical)
	mu.Lock()
	defer mu.Unlock()

	// Re-read after acquiring lock in case a concurrent caller already rotated the token.
	latest, err := LoadToken(canonical)
	if err != nil {
		return nil, err
	}
	if !forceRefresh && tokenIsFresh(latest) {
		return latest, nil
	}
	if forceRefresh && strings.TrimSpace(latest.AccessToken) != "" && latest.AccessToken != initialAccess {
		return latest, nil
	}
	tok = latest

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

	status, body, err := postFormJSON(ctx, meta.TokenEndpoint, canonical, form, httpClient)
	if err != nil {
		return nil, err
	}

	tr, parseErr := parseTokenResponse(status, body)
	if status < 200 || status >= 300 || (tr != nil && tr.Error != "") {
		errCode := ""
		errDesc := ""
		if tr != nil {
			errCode = SanitizeTerminalText(tr.Error)
			errDesc = SanitizeTerminalText(tr.ErrorDescription)
		}
		if strings.EqualFold(errCode, "invalid_grant") {
			_ = ClearToken(canonical)
			return nil, &AuthError{
				CodeStr:    ErrCodeAuthExpired,
				StatusCode: http.StatusUnauthorized,
				Message:    "OAuth session expired or revoked (invalid_grant); cleared local session.",
				Suggestion: "Run `laevitas login` (or `laevitas login --device` on headless machines).",
			}
		}
		detail := fmt.Sprintf("HTTP %d", status)
		if errDesc != "" {
			detail = errDesc
		} else if errCode != "" {
			detail = errCode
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
// and always deletes the local 0600 token file for origin. Returns RevokeResult so
// callers can warn when remote revocation failed while local cleanup succeeded.
func RevokeAndClear(ctx context.Context, origin string, httpClient *http.Client) (*RevokeResult, error) {
	canonical, err := CanonicalOrigin(origin)
	if err != nil {
		return nil, err
	}

	res := &RevokeResult{RemoteRevoked: true}
	tok, loadErr := LoadToken(canonical)
	// Always clear the local token file regardless of remote revocation outcome.
	defer func() {
		_ = ClearToken(canonical)
	}()

	if loadErr != nil {
		if !errors.Is(loadErr, ErrNotLoggedIn) {
			res.RemoteRevoked = false
			res.Warning = fmt.Sprintf("could not read local OAuth session (%s); local file was cleared, but server-side tokens may remain active until expiry", SanitizeTerminalText(loadErr.Error()))
		}
		return res, ClearToken(canonical)
	}

	if tok != nil {
		res.HadLocalToken = true
		meta, discErr := Discover(ctx, canonical, httpClient)
		if discErr != nil || meta == nil || meta.RevocationEndpoint == "" {
			res.RemoteRevoked = false
			detail := "discovery failed"
			if discErr != nil {
				detail = SanitizeTerminalText(discErr.Error())
			}
			res.Warning = fmt.Sprintf("could not revoke tokens remotely (%s); local session was cleared, but server-side tokens may remain active until expiry", detail)
		} else {
			clientID := tok.ClientID
			if clientID == "" {
				clientID = DefaultClientID
			}
			var failures []string
			revokeOne := func(tokenVal, hint string) {
				if strings.TrimSpace(tokenVal) == "" {
					return
				}
				status, _, revErr := postFormJSON(ctx, meta.RevocationEndpoint, canonical, url.Values{
					"token":           {tokenVal},
					"token_type_hint": {hint},
					"client_id":       {clientID},
				}, httpClient)
				if revErr != nil {
					failures = append(failures, fmt.Sprintf("%s (%s)", hint, SanitizeTerminalText(revErr.Error())))
				} else if status < 200 || status >= 300 {
					failures = append(failures, fmt.Sprintf("%s (HTTP %d)", hint, status))
				}
			}
			revokeOne(tok.RefreshToken, "refresh_token")
			revokeOne(tok.AccessToken, "access_token")
			if len(failures) > 0 {
				res.RemoteRevoked = false
				res.Warning = fmt.Sprintf("remote token revocation failed for %s; local session was cleared, but server-side tokens may remain active until expiry", strings.Join(failures, ", "))
			}
		}
	}

	return res, ClearToken(canonical)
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
	if err := ValidateEndpointForOrigin(meta.UserInfoEndpoint, canonical); err != nil {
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
