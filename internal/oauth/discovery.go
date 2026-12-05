package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Metadata holds OAuth 2.0 Authorization Server Metadata (RFC 8414).
type Metadata struct {
	Issuer                      string   `json:"issuer,omitempty"`
	AuthorizationEndpoint       string   `json:"authorization_endpoint"`
	TokenEndpoint               string   `json:"token_endpoint"`
	RevocationEndpoint          string   `json:"revocation_endpoint"`
	UserInfoEndpoint            string   `json:"userinfo_endpoint"`
	DeviceAuthorizationEndpoint string   `json:"device_authorization_endpoint"`
	ScopesSupported             []string `json:"scopes_supported,omitempty"`
}

// DefaultHTTPClient returns a hardened HTTP client for OAuth requests:
// 15s timeout and CheckRedirect refusing all redirects.
func DefaultHTTPClient() *http.Client {
	return &http.Client{
		Timeout:       DefaultHTTPTimeout,
		CheckRedirect: refuseRedirects,
	}
}

func defaultMetadata(canonical string) *Metadata {
	return &Metadata{
		Issuer:                      canonical,
		AuthorizationEndpoint:       canonical + "/oauth/authorize",
		TokenEndpoint:               canonical + "/oauth/token",
		RevocationEndpoint:          canonical + "/oauth/revoke",
		UserInfoEndpoint:            canonical + "/oauth/userinfo",
		DeviceAuthorizationEndpoint: canonical + "/oauth/device/code",
	}
}

// Discover fetches GET ${origin}/.well-known/oauth-authorization-server and
// merges valid endpoint URLs onto safe defaults for ${origin}/oauth/*.
// Enforces HTTPS unless loopback (localhost, 127.0.0.1, ::1), pins issuer and
// every discovered endpoint strictly to canonical origin, and refuses redirects.
func Discover(ctx context.Context, origin string, httpClient *http.Client) (*Metadata, error) {
	canonical, err := CanonicalOrigin(origin)
	if err != nil {
		return nil, err
	}
	meta := defaultMetadata(canonical)

	wellKnownURL := canonical + "/.well-known/oauth-authorization-server"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, wellKnownURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent())

	client := safeHTTPClient(httpClient)
	resp, err := client.Do(req)
	if err != nil {
		// Network failures on discovery fall back to safe defaults so callers
		// surface the actual endpoint failure or work when discovery is disabled.
		return meta, nil
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, &AuthError{
			CodeStr:    ErrCodeOAuthError,
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("OAuth discovery returned unexpected redirect (HTTP %d); redirects are refused.", resp.StatusCode),
			Suggestion: "Verify --base-url / LAEVITAS_API_BASE_URL points directly to the API origin.",
		}
	}

	if resp.StatusCode != http.StatusOK {
		return meta, nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return meta, nil
	}

	var discovered Metadata
	if err := json.Unmarshal(body, &discovered); err != nil {
		return meta, nil
	}

	if iss := strings.TrimSpace(discovered.Issuer); iss != "" {
		issuerOrigin, issErr := CanonicalOrigin(iss)
		if issErr != nil || issuerOrigin != canonical {
			return nil, &AuthError{
				CodeStr:    ErrCodeOAuthError,
				StatusCode: http.StatusBadGateway,
				Message:    fmt.Sprintf("OAuth discovery issuer %q does not match pinned origin %q.", SanitizeTerminalText(iss), canonical),
				Suggestion: "Verify --base-url / LAEVITAS_API_BASE_URL.",
			}
		}
		meta.Issuer = issuerOrigin
	}

	applyEndpoint := func(dst *string, candidate string) error {
		c := strings.TrimSpace(candidate)
		if c == "" {
			return nil
		}
		if err := ValidateEndpointForOrigin(c, canonical); err != nil {
			return &AuthError{
				CodeStr:    ErrCodeOAuthError,
				StatusCode: http.StatusBadGateway,
				Message:    SanitizeTerminalText(err.Error()),
				Suggestion: "Verify --base-url / LAEVITAS_API_BASE_URL.",
			}
		}
		*dst = c
		return nil
	}

	if err := applyEndpoint(&meta.AuthorizationEndpoint, discovered.AuthorizationEndpoint); err != nil {
		return nil, err
	}
	if err := applyEndpoint(&meta.TokenEndpoint, discovered.TokenEndpoint); err != nil {
		return nil, err
	}
	if err := applyEndpoint(&meta.RevocationEndpoint, discovered.RevocationEndpoint); err != nil {
		return nil, err
	}
	if err := applyEndpoint(&meta.UserInfoEndpoint, discovered.UserInfoEndpoint); err != nil {
		return nil, err
	}
	if err := applyEndpoint(&meta.DeviceAuthorizationEndpoint, discovered.DeviceAuthorizationEndpoint); err != nil {
		return nil, err
	}
	if len(discovered.ScopesSupported) > 0 {
		scopes := make([]string, 0, len(discovered.ScopesSupported))
		for _, s := range discovered.ScopesSupported {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				scopes = append(scopes, trimmed)
			}
		}
		if len(scopes) > 0 {
			meta.ScopesSupported = scopes
		}
	}

	return meta, nil
}
