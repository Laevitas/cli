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

	"github.com/laevitas/cli/internal/browser"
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
// is true or the access token is empty / expiring within 60s, it acquires both
// an in-process per-origin mutex and a cross-process OS file lock, reloads disk
// state, exchanges the refresh token at POST /oauth/token, persists rotated
// tokens (0600), and returns the updated Token.
// On invalid_grant, it reloads disk state first and only clears the local file
// if disk still holds the exact refresh token that failed.
func RefreshAccessToken(ctx context.Context, origin string, httpClient *http.Client, forceRefresh bool) (*Token, error) {
	canonical, err := CanonicalOrigin(origin)
	if err != nil {
		return nil, err
	}
	tok, err := LoadToken(canonical)
	if err != nil {
		return nil, err
	}

	if !forceRefresh && !tok.IsExpired(RefreshSkew) {
		return tok, nil
	}

	initialAccess := tok.AccessToken
	initialRefresh := tok.RefreshToken

	mu := originRefreshMutex(canonical)
	mu.Lock()
	defer mu.Unlock()

	if !browser.Enabled {
		tokenPath, err := TokenPath(canonical)
		if err != nil {
			return nil, err
		}
		unlockFile, err := acquireRefreshFileLock(ctx, tokenPath+".lock")
		if err != nil {
			return nil, err
		}
		defer unlockFile()
	}

	// Reload after acquiring both locks in case another goroutine or process
	// already rotated the single-use refresh token while we waited.
	latest, err := LoadToken(canonical)
	if err != nil {
		return nil, err
	}
	if !forceRefresh && !latest.IsExpired(RefreshSkew) {
		return latest, nil
	}
	if strings.TrimSpace(latest.RefreshToken) != "" && strings.TrimSpace(initialRefresh) != "" &&
		latest.RefreshToken != initialRefresh && strings.TrimSpace(latest.AccessToken) != "" {
		return latest, nil
	}
	if forceRefresh && strings.TrimSpace(latest.AccessToken) != "" && latest.AccessToken != initialAccess {
		return latest, nil
	}
	tok = latest

	oldRefreshToken := strings.TrimSpace(tok.RefreshToken)
	if oldRefreshToken == "" {
		oldRefreshToken = strings.TrimSpace(initialRefresh)
	}
	if oldRefreshToken == "" {
		if forceRefresh {
			_ = ClearToken(canonical)
		}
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
		if browser.Enabled {
			clientID = BrowserClientID
		} else {
			clientID = DefaultClientID
		}
	}

	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {oldRefreshToken},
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
			// Reload disk state before deleting: never clobber a newer rotated
			// token written by another process.
			onDisk, loadErr := LoadToken(canonical)
			if loadErr == nil && onDisk != nil && strings.TrimSpace(onDisk.RefreshToken) != "" && onDisk.RefreshToken != oldRefreshToken {
				if !onDisk.IsExpired(RefreshSkew) {
					return onDisk, nil
				}
				return nil, &AuthError{
					CodeStr:    ErrCodeAuthExpired,
					StatusCode: http.StatusUnauthorized,
					Message:    "OAuth refresh failed (invalid_grant), but a newer local session exists and was preserved.",
					Suggestion: "Retry your command or run `laevitas login`.",
				}
			}
			if loadErr == nil && onDisk != nil && onDisk.RefreshToken == oldRefreshToken {
				_ = ClearToken(canonical)
			}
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

	// Re-read under lock before saving to preserve any fresher account metadata.
	updated := *tok
	if onDisk, loadErr := LoadToken(canonical); loadErr == nil && onDisk != nil {
		if updated.Email == "" {
			updated.Email = onDisk.Email
		}
		if updated.UserID == "" {
			updated.UserID = onDisk.UserID
		}
		if updated.Plan == "" {
			updated.Plan = onDisk.Plan
		}
	}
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

// UpdateTokenMetadata updates ONLY non-empty account metadata (email, userID,
// plan) on the stored per-origin token file while holding both the in-process
// per-origin mutex and the cross-process OS file lock. It reloads disk state
// first so it never overwrites concurrently rotated access/refresh tokens or
// resurrects a session that was logged out.
func UpdateTokenMetadata(ctx context.Context, origin, email, userID, plan string) error {
	canonical, err := CanonicalOrigin(origin)
	if err != nil {
		return err
	}
	email = strings.TrimSpace(email)
	userID = strings.TrimSpace(userID)
	plan = strings.TrimSpace(plan)
	if email == "" && userID == "" && plan == "" {
		return nil
	}

	mu := originRefreshMutex(canonical)
	mu.Lock()
	defer mu.Unlock()

	if !browser.Enabled {
		tokenPath, err := TokenPath(canonical)
		if err != nil {
			return err
		}
		unlockFile, err := acquireRefreshFileLock(ctx, tokenPath+".lock")
		if err != nil {
			return err
		}
		defer unlockFile()
	}

	disk, err := LoadToken(canonical)
	if err != nil {
		if errors.Is(err, ErrNotLoggedIn) {
			return nil
		}
		return err
	}
	if disk == nil {
		return nil
	}

	changed := false
	if email != "" && disk.Email != email {
		disk.Email = email
		changed = true
	}
	if userID != "" && disk.UserID != userID {
		disk.UserID = userID
		changed = true
	}
	if plan != "" && disk.Plan != plan {
		disk.Plan = plan
		changed = true
	}
	if !changed {
		return nil
	}
	return SaveToken(disk)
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
				if browser.Enabled {
					clientID = BrowserClientID
				} else {
					clientID = DefaultClientID
				}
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
