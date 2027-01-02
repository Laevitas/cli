package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPKCEGenerationAndValidation(t *testing.T) {
	p1, err := GeneratePKCE()
	if err != nil {
		t.Fatalf("GeneratePKCE failed: %v", err)
	}
	p2, err := GeneratePKCE()
	if err != nil {
		t.Fatalf("GeneratePKCE second call failed: %v", err)
	}

	if len(p1.Verifier) != 43 {
		t.Fatalf("Verifier length = %d, want 43 (32 random bytes base64url)", len(p1.Verifier))
	}
	if len(p1.State) != 43 {
		t.Fatalf("State length = %d, want 43", len(p1.State))
	}
	if p1.Method != "S256" {
		t.Fatalf("Method = %q, want S256", p1.Method)
	}
	if p1.Verifier == p2.Verifier || p1.State == p2.State {
		t.Fatal("PKCE verifier and state must be unique per invocation")
	}

	sum := sha256.Sum256([]byte(p1.Verifier))
	wantChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
	if p1.Challenge != wantChallenge {
		t.Fatalf("Challenge = %q, want %q", p1.Challenge, wantChallenge)
	}

	if !ValidateState(p1.State, p1.State) {
		t.Fatal("ValidateState failed on matching state")
	}
	if ValidateState(p1.State, p2.State) || ValidateState("", "") || ValidateState(p1.State, "") {
		t.Fatal("ValidateState must reject mismatched or empty state")
	}
}

func TestLoopbackRedirectAndOriginValidation(t *testing.T) {
	validRedirects := []string{
		"http://127.0.0.1:54321/callback",
		"http://[::1]:54321/callback",
	}
	for _, r := range validRedirects {
		if err := ValidateLoopbackRedirectURI(r); err != nil {
			t.Fatalf("expected valid loopback redirect %q, got %v", r, err)
		}
	}

	invalidRedirects := []string{
		"https://127.0.0.1:54321/callback",
		"http://127.0.0.1/callback",
		"http://127.0.0.1:0/callback",
		"http://127.0.0.1:54321/other",
		"http://example.com:54321/callback",
		"http://127.0.0.1:54321/callback?x=1",
		"http://user@127.0.0.1:54321/callback",
	}
	for _, r := range invalidRedirects {
		if err := ValidateLoopbackRedirectURI(r); err == nil {
			t.Fatalf("expected invalid loopback redirect %q to fail", r)
		}
	}

	for _, okOrigin := range []string{
		"https://apiv2.laevitas.ch",
		"http://localhost:8080",
		"http://127.0.0.1:8080",
		"http://[::1]:8080",
	} {
		if _, err := CanonicalOrigin(okOrigin); err != nil {
			t.Fatalf("expected valid origin %q, got %v", okOrigin, err)
		}
	}

	normCases := []struct {
		in   string
		want string
	}{
		{"https://APIV2.Laevitas.CH.:443/", "https://apiv2.laevitas.ch"},
		{"https://apiv2.laevitas.ch:443", "https://apiv2.laevitas.ch"},
		{"https://apiv2.laevitas.ch:8443/", "https://apiv2.laevitas.ch:8443"},
		{"http://LOCALHOST.:80/", "http://localhost"},
		{"http://127.0.0.1:80", "http://127.0.0.1"},
		{"http://[::1]:80/", "http://[::1]"},
		{"http://[::1]:8080/", "http://[::1]:8080"},
	}
	for _, tc := range normCases {
		got, err := CanonicalOrigin(tc.in)
		if err != nil {
			t.Fatalf("CanonicalOrigin(%q) failed: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("CanonicalOrigin(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// Origin pinning: cross-origin and https->http loopback downgrade must be rejected.
	if err := ValidateEndpointForOrigin("https://apiv2.laevitas.ch:443/oauth/token", "https://apiv2.laevitas.ch"); err != nil {
		t.Fatalf("same-origin default port should pass: %v", err)
	}
	for _, bad := range []string{
		"https://evil.example/oauth/token",
		"http://127.0.0.1:8080/oauth/token",
		"http://localhost/oauth/token",
	} {
		if err := ValidateEndpointForOrigin(bad, "https://apiv2.laevitas.ch"); err == nil {
			t.Fatalf("expected ValidateEndpointForOrigin(%q, prod) to fail", bad)
		}
	}

	for _, badOrigin := range []string{
		"http://apiv2.laevitas.ch",
		"http://evil.example",
		"https://user:pass@apiv2.laevitas.ch",
		"https://apiv2.laevitas.ch/api/v1",
		"https://apiv2.laevitas.ch?x=1",
	} {
		if _, err := CanonicalOrigin(badOrigin); err == nil {
			t.Fatalf("expected invalid origin %q to fail", badOrigin)
		}
	}
}

func TestDiscoverRefusesRedirectsAndMergesEndpoints(t *testing.T) {
	t.Run("refuses 307 redirect", func(t *testing.T) {
		targetHits := 0
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetHits++
		}))
		defer target.Close()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		}))
		defer srv.Close()

		_, err := Discover(context.Background(), srv.URL, &http.Client{
			// Even a caller-supplied permissive CheckRedirect must be overridden.
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return nil },
		})
		if err == nil {
			t.Fatal("expected Discover to refuse redirect")
		}
		if targetHits != 0 {
			t.Fatalf("redirect target was contacted %d times", targetHits)
		}
	})

	t.Run("rejects cross-origin issuer and cross-origin endpoints", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			payload map[string]string
		}{
			{"cross-origin issuer", map[string]string{"issuer": "https://evil.example"}},
			{"cross-origin token_endpoint", map[string]string{"token_endpoint": "https://evil.example/oauth/token"}},
			{"cross-origin authorization_endpoint", map[string]string{"authorization_endpoint": "https://evil.example/oauth/authorize"}},
			{"cross-origin userinfo_endpoint", map[string]string{"userinfo_endpoint": "https://evil.example/oauth/userinfo"}},
			{"cross-origin device_authorization_endpoint", map[string]string{"device_authorization_endpoint": "https://evil.example/oauth/device/code"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(tc.payload)
				}))
				defer srv.Close()

				if _, err := Discover(context.Background(), srv.URL, nil); err == nil {
					t.Fatalf("expected Discover to reject %s", tc.name)
				}
			})
		}
	})

	t.Run("merges well-known metadata over defaults", func(t *testing.T) {
		var srvURL string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/.well-known/oauth-authorization-server" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]string{
					"authorization_endpoint": srvURL + "/custom/authorize",
					"token_endpoint":         srvURL + "/custom/token",
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		srvURL = srv.URL

		meta, err := Discover(context.Background(), srv.URL, nil)
		if err != nil {
			t.Fatalf("Discover failed: %v", err)
		}
		if meta.AuthorizationEndpoint != srv.URL+"/custom/authorize" {
			t.Fatalf("AuthorizationEndpoint = %q", meta.AuthorizationEndpoint)
		}
		if meta.TokenEndpoint != srv.URL+"/custom/token" {
			t.Fatalf("TokenEndpoint = %q", meta.TokenEndpoint)
		}
		if meta.UserInfoEndpoint != srv.URL+"/oauth/userinfo" {
			t.Fatalf("UserInfoEndpoint fallback = %q", meta.UserInfoEndpoint)
		}
	})
}

func TestStorePermissionsAndPerOriginFilename(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("LAEVITAS_CONFIG_DIR", cfgDir)

	origin := "https://apiv2.laevitas.ch"
	tok := &Token{
		Origin:       origin,
		ClientID:     DefaultClientID,
		AccessToken:  "access-secret-123",
		RefreshToken: "refresh-secret-456",
		Scope:        DefaultScope,
		ExpiresAt:    time.Now().UTC().Add(1 * time.Hour).Truncate(time.Second),
		Email:        "trader@laevitas.ch",
		UserID:       "usr_42",
		Plan:         "pro",
	}

	if err := SaveToken(tok); err != nil {
		t.Fatalf("SaveToken failed: %v", err)
	}

	sum := sha256.Sum256([]byte(origin))
	wantName := "oauth-" + hex.EncodeToString(sum[:])[:16] + ".json"
	wantPath := filepath.Join(cfgDir, wantName)

	gotPath, err := TokenPath(origin)
	if err != nil {
		t.Fatalf("TokenPath failed: %v", err)
	}
	if gotPath != wantPath {
		t.Fatalf("TokenPath = %q, want %q", gotPath, wantPath)
	}

	info, err := os.Stat(wantPath)
	if err != nil {
		t.Fatalf("expected token file at %s: %v", wantPath, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("token file mode = %o, want 0600", info.Mode().Perm())
	}

	// Ensure config.json was never touched.
	if _, err := os.Stat(filepath.Join(cfgDir, "config.json")); !os.IsNotExist(err) {
		t.Fatal("SaveToken must never create or write config.json")
	}

	loaded, err := LoadToken(origin)
	if err != nil {
		t.Fatalf("LoadToken failed: %v", err)
	}
	if loaded.AccessToken != tok.AccessToken || loaded.RefreshToken != tok.RefreshToken || loaded.Email != tok.Email || loaded.Plan != tok.Plan {
		t.Fatalf("loaded token mismatch: %+v", loaded)
	}

	// Different origin must not load this token.
	if HasToken("https://dev.laevitas.ch") {
		t.Fatal("HasToken must isolate tokens per origin")
	}
}

func TestLoginBrowserPKCEAndStateValidation(t *testing.T) {
	t.Run("success flow validates PKCE challenge, exchanges code, populates userinfo, persists 0600", func(t *testing.T) {
		cfgDir := t.TempDir()
		t.Setenv("LAEVITAS_CONFIG_DIR", cfgDir)

		var (
			mu            sync.Mutex
			seenChallenge string
			seenVerifier  string
			seenRedirect  string
		)

		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/.well-known/oauth-authorization-server":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]string{
					"authorization_endpoint": srv.URL + "/oauth/authorize",
					"token_endpoint":         srv.URL + "/oauth/token",
					"userinfo_endpoint":      srv.URL + "/oauth/userinfo",
				})
			case "/oauth/token":
				_ = r.ParseForm()
				if r.FormValue("grant_type") != "authorization_code" {
					t.Errorf("grant_type = %q", r.FormValue("grant_type"))
				}
				if r.FormValue("client_id") != DefaultClientID {
					t.Errorf("client_id = %q", r.FormValue("client_id"))
				}
				if r.FormValue("code") != "auth-code-xyz" {
					t.Errorf("code = %q", r.FormValue("code"))
				}
				mu.Lock()
				seenVerifier = r.FormValue("code_verifier")
				seenRedirect = r.FormValue("redirect_uri")
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "browser-access-token",
					"refresh_token": "browser-refresh-token",
					"scope":         DefaultScope,
					"expires_in":    3600,
				})
			case "/oauth/userinfo":
				if r.Header.Get("Authorization") != "Bearer browser-access-token" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"sub":           "user-101",
					"email":         "alice@laevitas.ch",
					"plan":          "enterprise",
					"history_limit": "unlimited",
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		tok, err := LoginBrowser(context.Background(), BrowserLoginOptions{
			Origin:    srv.URL,
			NoBrowser: false,
			Timeout:   10 * time.Second,
			OpenBrowser: func(authURL string) error {
				u, parseErr := url.Parse(authURL)
				if parseErr != nil {
					t.Errorf("invalid authorize URL: %v", parseErr)
					return nil
				}
				q := u.Query()
				if q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("client_id") != DefaultClientID {
					t.Errorf("unexpected authorize params: %v", q)
				}
				if q.Get("scope") != DefaultScope {
					t.Errorf("scope = %q, want %q", q.Get("scope"), DefaultScope)
				}
				mu.Lock()
				seenChallenge = q.Get("code_challenge")
				mu.Unlock()

				callbackURL := q.Get("redirect_uri") + "?code=auth-code-xyz&state=" + url.QueryEscape(q.Get("state"))
				go func() {
					resp, reqErr := http.Get(callbackURL)
					if reqErr == nil {
						if resp.Header.Get("Cache-Control") != "no-store" ||
							resp.Header.Get("Referrer-Policy") != "no-referrer" ||
							resp.Header.Get("X-Content-Type-Options") != "nosniff" {
							t.Errorf("missing callback security headers: %v", resp.Header)
						}
						_ = resp.Body.Close()
					}
				}()
				return nil
			},
		})
		if err != nil {
			t.Fatalf("LoginBrowser failed: %v", err)
		}

		mu.Lock()
		gotChallenge, gotVerifier, gotRedirect := seenChallenge, seenVerifier, seenRedirect
		mu.Unlock()

		if ComputeS256Challenge(gotVerifier) != gotChallenge {
			t.Fatalf("PKCE S256 mismatch: challenge=%q verifier=%q", gotChallenge, gotVerifier)
		}
		if err := ValidateLoopbackRedirectURI(gotRedirect); err != nil {
			t.Fatalf("redirect URI not loopback: %v", err)
		}
		if tok.AccessToken != "browser-access-token" || tok.RefreshToken != "browser-refresh-token" {
			t.Fatalf("unexpected tokens: %+v", tok)
		}
		if tok.Email != "alice@laevitas.ch" || tok.UserID != "user-101" || tok.Plan != "enterprise" {
			t.Fatalf("userinfo not populated: %+v", tok)
		}

		stored, err := LoadToken(srv.URL)
		if err != nil || stored.AccessToken != "browser-access-token" {
			t.Fatalf("token not persisted: err=%v stored=%+v", err, stored)
		}
	})

	t.Run("ignores wrong or missing state with 400 and keeps waiting for valid callback", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

		var gotCode string
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/oauth/token":
				_ = r.ParseForm()
				gotCode = r.FormValue("code")
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"good-browser-access","refresh_token":"good-browser-refresh","expires_in":3600}`))
			case "/oauth/userinfo":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"email":"ok@laevitas.ch"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		var wrongStatus, missingStatus int
		tok, err := LoginBrowser(context.Background(), BrowserLoginOptions{
			Origin:  srv.URL,
			Timeout: 10 * time.Second,
			OpenBrowser: func(authURL string) error {
				u, _ := url.Parse(authURL)
				redirectURI := u.Query().Get("redirect_uri")
				validState := u.Query().Get("state")
				go func() {
					// 1. Mismatched state must return 400 and NOT abort the login.
					if resp, reqErr := http.Get(redirectURI + "?code=evil&state=wrong"); reqErr == nil {
						wrongStatus = resp.StatusCode
						_ = resp.Body.Close()
					}
					// 2. Missing state with error param must also return 400 and NOT abort.
					if resp, reqErr := http.Get(redirectURI + "?error=access_denied"); reqErr == nil {
						missingStatus = resp.StatusCode
						_ = resp.Body.Close()
					}
					// 3. Legitimate callback with matching state succeeds.
					if resp, reqErr := http.Get(redirectURI + "?code=good-after-bogus&state=" + url.QueryEscape(validState)); reqErr == nil {
						_ = resp.Body.Close()
					}
				}()
				return nil
			},
		})
		if err != nil {
			t.Fatalf("expected LoginBrowser to ignore wrong-state probes and succeed, got %v", err)
		}
		if wrongStatus != http.StatusBadRequest || missingStatus != http.StatusBadRequest {
			t.Fatalf("expected 400 for wrong/missing state probes, got wrong=%d missing=%d", wrongStatus, missingStatus)
		}
		if gotCode != "good-after-bogus" || tok.AccessToken != "good-browser-access" {
			t.Fatalf("unexpected exchange result: code=%q tok=%+v", gotCode, tok)
		}
	})
}

func TestLoginDeviceFlowPendingSlowDownAndErrors(t *testing.T) {
	t.Run("authorization_pending -> slow_down -> token success", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

		pollCount := 0
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/.well-known/oauth-authorization-server":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]string{
					"device_authorization_endpoint": srv.URL + "/oauth/device/code",
					"token_endpoint":                srv.URL + "/oauth/token",
					"userinfo_endpoint":             srv.URL + "/oauth/userinfo",
				})
			case "/oauth/device/code":
				_ = r.ParseForm()
				if r.FormValue("client_id") != DefaultClientID || r.FormValue("scope") != DefaultScope {
					t.Errorf("unexpected device/code form: %v", r.Form)
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"device_code":      "dev-code-123",
					"user_code":        "ABCD-EFGH",
					"verification_uri": srv.URL + "/oauth/device",
					"expires_in":       300,
					"interval":         2,
				})
			case "/oauth/token":
				_ = r.ParseForm()
				if r.FormValue("grant_type") != DeviceGrantType || r.FormValue("device_code") != "dev-code-123" {
					t.Errorf("unexpected device poll form: %v", r.Form)
				}
				pollCount++
				w.Header().Set("Content-Type", "application/json")
				switch pollCount {
				case 1:
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
				case 2:
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"slow_down"}`))
				default:
					_, _ = w.Write([]byte(`{"access_token":"dev-access-tok","refresh_token":"dev-refresh-tok","scope":"read ask offline_access","expires_in":3600}`))
				}
			case "/oauth/userinfo":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"user_id":"usr-dev","email":"dev@laevitas.ch","plan":"pro"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		var sleeps []time.Duration
		var gotPrompt DeviceCodePrompt
		tok, err := LoginDevice(context.Background(), DeviceLoginOptions{
			Origin: srv.URL,
			OnPrompt: func(p DeviceCodePrompt) {
				gotPrompt = p
			},
			Sleep: func(_ context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				return nil
			},
		})
		if err != nil {
			t.Fatalf("LoginDevice failed: %v", err)
		}
		if gotPrompt.UserCode != "ABCD-EFGH" || gotPrompt.VerificationURI != srv.URL+"/oauth/device" {
			t.Fatalf("unexpected prompt: %+v", gotPrompt)
		}
		if pollCount != 3 {
			t.Fatalf("pollCount = %d, want 3", pollCount)
		}
		if len(sleeps) != 3 || sleeps[0] != 2*time.Second || sleeps[1] != 2*time.Second || sleeps[2] != 7*time.Second {
			t.Fatalf("unexpected sleep intervals (slow_down should add 5s): %v", sleeps)
		}
		if tok.AccessToken != "dev-access-tok" || tok.Email != "dev@laevitas.ch" {
			t.Fatalf("unexpected token: %+v", tok)
		}
		if !HasToken(srv.URL) {
			t.Fatal("device login did not persist token file")
		}
	})

	t.Run("expired_token and access_denied errors", func(t *testing.T) {
		for _, tc := range []struct {
			oauthErr string
			wantCode string
		}{
			{"expired_token", ErrCodeAuthExpired},
			{"access_denied", ErrCodeAccessDenied},
		} {
			t.Run(tc.oauthErr, func(t *testing.T) {
				t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
				var srv *httptest.Server
				srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/oauth/device/code":
						w.Header().Set("Content-Type", "application/json")
						_ = json.NewEncoder(w).Encode(map[string]any{
							"device_code":      "dev-err",
							"user_code":        "WXYZ-1234",
							"verification_uri": srv.URL + "/oauth/device",
							"expires_in":       60,
							"interval":         1,
						})
					case "/oauth/token":
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":"` + tc.oauthErr + `"}`))
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				defer srv.Close()

				_, err := LoginDevice(context.Background(), DeviceLoginOptions{
					Origin: srv.URL,
					Sleep:  func(_ context.Context, _ time.Duration) error { return nil },
				})
				var authErr *AuthError
				if !errors.As(err, &authErr) || authErr.Code() != tc.wantCode {
					t.Fatalf("got err=%v, want AuthError with code %s", err, tc.wantCode)
				}
			})
		}
	})

	t.Run("rejects untrusted or query-bearing verification_uri", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			uri  func(srvURL string) string
		}{
			{"cross-origin verification_uri", func(_ string) string { return "https://evil.example/device" }},
			{"dashboard URI on loopback origin", func(_ string) string { return "https://app.laevitas.ch/oauth/device" }},
			{"verification_uri with user_code query", func(srvURL string) string { return srvURL + "/oauth/device?user_code=ABCD-1234" }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
				var srv *httptest.Server
				srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/oauth/device/code" {
						w.Header().Set("Content-Type", "application/json")
						_ = json.NewEncoder(w).Encode(map[string]any{
							"device_code":      "dev-x",
							"user_code":        "ABCD-1234",
							"verification_uri": tc.uri(srv.URL),
							"expires_in":       60,
							"interval":         1,
						})
						return
					}
					w.WriteHeader(http.StatusNotFound)
				}))
				defer srv.Close()

				if _, err := LoginDevice(context.Background(), DeviceLoginOptions{
					Origin: srv.URL,
					Sleep:  func(_ context.Context, _ time.Duration) error { return nil },
				}); err == nil {
					t.Fatalf("expected LoginDevice to reject %s", tc.name)
				}
			})
		}
	})

	t.Run("survives transient 502 error followed by authorization_pending and token success", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

		polls := 0
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/oauth/device/code":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"device_code":      "dev-transient",
					"user_code":        "TRAN-1234",
					"verification_uri": srv.URL + "/oauth/device",
					"expires_in":       300,
					"interval":         1,
				})
			case "/oauth/token":
				polls++
				switch polls {
				case 1:
					w.WriteHeader(http.StatusBadGateway)
					_, _ = w.Write([]byte(`bad gateway`))
				case 2:
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
				default:
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"access_token":"recovered-access","refresh_token":"recovered-refresh","expires_in":3600}`))
				}
			case "/oauth/userinfo":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"email":"resilient@laevitas.ch"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		tok, err := LoginDevice(context.Background(), DeviceLoginOptions{
			Origin: srv.URL,
			Sleep:  func(_ context.Context, _ time.Duration) error { return nil },
		})
		if err != nil {
			t.Fatalf("LoginDevice should survive transient 502, got %v", err)
		}
		if polls != 3 || tok.AccessToken != "recovered-access" {
			t.Fatalf("polls=%d tok=%+v", polls, tok)
		}
	})
}

func TestAutoRefreshRotationRevokeAndWhoAmI(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

	var revoked []string
	refreshCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			_ = r.ParseForm()
			if r.FormValue("grant_type") != "refresh_token" {
				t.Errorf("grant_type = %q", r.FormValue("grant_type"))
			}
			refreshCalls++
			if r.FormValue("refresh_token") == "old-refresh" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"rotated-access","refresh_token":"rotated-refresh","expires_in":3600}`))
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"refresh token revoked"}`))
		case "/oauth/userinfo":
			if r.Header.Get("Authorization") != "Bearer rotated-access" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"user_id":"u-99","email":"ops@laevitas.ch","plan":"pro","scopes":["read","ask","offline_access"],"history_limit":"3y"}`))
		case "/oauth/revoke":
			_ = r.ParseForm()
			revoked = append(revoked, r.FormValue("token_type_hint")+":"+r.FormValue("token"))
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Seed token expiring in 30s (within 60s refresh skew).
	if err := SaveToken(&Token{
		Origin:       srv.URL,
		ClientID:     DefaultClientID,
		AccessToken:  "expiring-access",
		RefreshToken: "old-refresh",
		Scope:        DefaultScope,
		ExpiresAt:    time.Now().UTC().Add(30 * time.Second),
	}); err != nil {
		t.Fatalf("SaveToken failed: %v", err)
	}

	gotAccess, err := ValidAccessToken(context.Background(), srv.URL, nil)
	if err != nil {
		t.Fatalf("ValidAccessToken failed: %v", err)
	}
	if gotAccess != "rotated-access" || refreshCalls != 1 {
		t.Fatalf("gotAccess=%q refreshCalls=%d", gotAccess, refreshCalls)
	}

	persisted, err := LoadToken(srv.URL)
	if err != nil || persisted.RefreshToken != "rotated-refresh" {
		t.Fatalf("rotated refresh token not persisted: err=%v persisted=%+v", err, persisted)
	}

	info, err := WhoAmI(context.Background(), srv.URL, gotAccess, nil)
	if err != nil {
		t.Fatalf("WhoAmI failed: %v", err)
	}
	if info.Email != "ops@laevitas.ch" || info.EffectiveUserID() != "u-99" || info.EffectivePlan() != "pro" || info.HistoryLimit != "3y" {
		t.Fatalf("unexpected WhoAmI response: %+v", info)
	}

	// RevokeAndClear must revoke both refresh_token and access_token and delete file.
	revRes, err := RevokeAndClear(context.Background(), srv.URL, nil)
	if err != nil {
		t.Fatalf("RevokeAndClear failed: %v", err)
	}
	if revRes == nil || !revRes.RemoteRevoked || revRes.Warning != "" {
		t.Fatalf("expected clean remote revocation, got %+v", revRes)
	}
	if HasToken(srv.URL) {
		t.Fatal("expected local OAuth token file to be deleted after RevokeAndClear")
	}
	if len(revoked) != 2 || revoked[0] != "refresh_token:rotated-refresh" || revoked[1] != "access_token:rotated-access" {
		t.Fatalf("unexpected revoke calls: %v", revoked)
	}

	// Expired refresh token (invalid_grant) must return AUTH_EXPIRED AND clear local token file.
	if err := SaveToken(&Token{
		Origin:       srv.URL,
		ClientID:     DefaultClientID,
		AccessToken:  "dead-access",
		RefreshToken: "dead-refresh",
		ExpiresAt:    time.Now().UTC().Add(-10 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	_, err = ValidAccessToken(context.Background(), srv.URL, nil)
	var authErr *AuthError
	if !errors.As(err, &authErr) || authErr.Code() != ErrCodeAuthExpired {
		t.Fatalf("expected AUTH_EXPIRED, got %v", err)
	}
	if HasToken(srv.URL) {
		t.Fatal("invalid_grant must immediately clear the dead local token file")
	}
}

func TestRevokeAndClearSurfacesWarningOnRemoteFailure(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/revoke" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	if err := SaveToken(&Token{
		Origin:       srv.URL,
		ClientID:     DefaultClientID,
		AccessToken:  "acc-fail-revoke",
		RefreshToken: "ref-fail-revoke",
		ExpiresAt:    time.Now().UTC().Add(1 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	res, err := RevokeAndClear(context.Background(), srv.URL, nil)
	if err != nil {
		t.Fatalf("RevokeAndClear returned error: %v", err)
	}
	if HasToken(srv.URL) {
		t.Fatal("local token file must still be deleted when remote revoke fails")
	}
	if res == nil || res.RemoteRevoked || res.Warning == "" {
		t.Fatalf("expected RemoteRevoked=false with warning, got %+v", res)
	}
}

func TestConcurrentRefreshSerializesPerOrigin(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

	var (
		mu           sync.Mutex
		refreshCalls int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			time.Sleep(30 * time.Millisecond)
			mu.Lock()
			refreshCalls++
			call := refreshCalls
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if call == 1 {
				_, _ = w.Write([]byte(`{"access_token":"concurrent-fresh","refresh_token":"concurrent-ref-2","expires_in":3600}`))
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	if err := SaveToken(&Token{
		Origin:       srv.URL,
		ClientID:     DefaultClientID,
		AccessToken:  "expiring-soon",
		RefreshToken: "single-use-refresh",
		ExpiresAt:    time.Now().UTC().Add(10 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 5)
	tokens := make(chan string, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tok, err := ValidAccessToken(context.Background(), srv.URL, nil)
			if err != nil {
				errs <- err
				return
			}
			tokens <- tok
		}()
	}
	wg.Wait()
	close(errs)
	close(tokens)

	for err := range errs {
		t.Fatalf("concurrent ValidAccessToken failed: %v", err)
	}
	for tok := range tokens {
		if tok != "concurrent-fresh" {
			t.Fatalf("unexpected token %q", tok)
		}
	}
	mu.Lock()
	gotCalls := refreshCalls
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("expected exactly 1 refresh call across concurrent callers, got %d", gotCalls)
	}
}

func TestUserInfoHistoryMonthsAndSanitizeTerminalText(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		wantText string
		wantSet  bool
		wantVal  bool
	}{
		{"explicit null = unlimited", `{"history_months":null,"has_api_access":true}`, "unlimited", true, false},
		{"zero = none (inactive)", `{"history_months":0,"has_api_access":false}`, "none (inactive)", true, true},
		{"positive = N months", `{"history_months":12,"has_api_access":true}`, "12 months", true, true},
		{"omitted falls back to history_limit", `{"history_limit":"3y"}`, "3y", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var info UserInfo
			if err := json.Unmarshal([]byte(tc.raw), &info); err != nil {
				t.Fatalf("unmarshal failed: %v", err)
			}
			if info.HistoryMonths.Set != tc.wantSet || info.HistoryMonths.Valid != tc.wantVal {
				t.Fatalf("HistoryMonths = %+v, want Set=%v Valid=%v", info.HistoryMonths, tc.wantSet, tc.wantVal)
			}
			if got := info.FormatHistoryLimit(); got != tc.wantText {
				t.Fatalf("FormatHistoryLimit() = %q, want %q", got, tc.wantText)
			}
		})
	}

	sanitized := SanitizeTerminalText("\x1b[31merror\x1b[0m\x1b]0;title\x07\x00\nbad")
	if strings.Contains(sanitized, "\x1b") || strings.Contains(sanitized, "\x00") || sanitized != "error bad" {
		t.Fatalf("SanitizeTerminalText returned %q", sanitized)
	}
}

func TestSaveTokenTightensExistingDirectoryPermissionsTo0700(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX directory permission check not applicable on Windows")
	}
	cfgDir := filepath.Join(t.TempDir(), "laevitas-loose")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LAEVITAS_CONFIG_DIR", cfgDir)

	origin := "https://apiv2.laevitas.ch"
	if err := SaveToken(&Token{
		Origin:       origin,
		ClientID:     DefaultClientID,
		AccessToken:  "tighten-dir-access",
		RefreshToken: "tighten-dir-refresh",
		ExpiresAt:    time.Now().UTC().Add(1 * time.Hour),
	}); err != nil {
		t.Fatalf("SaveToken failed: %v", err)
	}

	dirInfo, err := os.Stat(cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("config dir mode = %o, want 0700", dirInfo.Mode().Perm())
	}

	tokPath, err := TokenPath(origin)
	if err != nil {
		t.Fatal(err)
	}
	fileInfo, err := os.Stat(tokPath)
	if err != nil {
		t.Fatal(err)
	}
	if fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode = %o, want 0600", fileInfo.Mode().Perm())
	}
}

func TestCrossProcessFileLockReloadHitSkipsNetwork(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

	var (
		mu         sync.Mutex
		tokenCalls int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			mu.Lock()
			tokenCalls++
			mu.Unlock()
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	// Seed an expired token that needs refresh.
	if err := SaveToken(&Token{
		Origin:       srv.URL,
		ClientID:     DefaultClientID,
		AccessToken:  "stale-access",
		RefreshToken: "refresh-v1",
		ExpiresAt:    time.Now().UTC().Add(-1 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	tokPath, err := TokenPath(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate another process holding the OS file lock while rotating the token.
	unlockOther, err := acquireRefreshFileLock(context.Background(), tokPath+".lock")
	if err != nil {
		t.Fatalf("acquireRefreshFileLock failed: %v", err)
	}

	done := make(chan struct {
		tok *Token
		err error
	}, 1)
	go func() {
		tok, rErr := RefreshAccessToken(context.Background(), srv.URL, nil, false)
		done <- struct {
			tok *Token
			err error
		}{tok, rErr}
	}()

	// Wait briefly to confirm RefreshAccessToken blocks on the OS lock.
	select {
	case res := <-done:
		unlockOther()
		t.Fatalf("RefreshAccessToken did not wait for OS file lock: tok=%+v err=%v", res.tok, res.err)
	case <-time.After(60 * time.Millisecond):
	}

	// Simulate the other process persisting a freshly rotated token before unlocking.
	if err := SaveToken(&Token{
		Origin:       srv.URL,
		ClientID:     DefaultClientID,
		AccessToken:  "rotated-by-other-process",
		RefreshToken: "refresh-v2",
		ExpiresAt:    time.Now().UTC().Add(1 * time.Hour),
	}); err != nil {
		unlockOther()
		t.Fatal(err)
	}
	unlockOther()

	res := <-done
	if res.err != nil {
		t.Fatalf("RefreshAccessToken failed after lock release: %v", res.err)
	}
	if res.tok == nil || res.tok.AccessToken != "rotated-by-other-process" || res.tok.RefreshToken != "refresh-v2" {
		t.Fatalf("expected rotated token from disk, got %+v", res.tok)
	}
	mu.Lock()
	gotCalls := tokenCalls
	mu.Unlock()
	if gotCalls != 0 {
		t.Fatalf("expected 0 /oauth/token network calls on reload hit, got %d", gotCalls)
	}
}

func TestInvalidGrantConditionalDeletePreservesNewerToken(t *testing.T) {
	t.Run("deletes local file when disk still holds failed refresh token", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/oauth/token" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		if err := SaveToken(&Token{
			Origin:       srv.URL,
			ClientID:     DefaultClientID,
			AccessToken:  "old-acc",
			RefreshToken: "same-old-refresh",
			ExpiresAt:    time.Now().UTC().Add(-5 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}

		_, err := RefreshAccessToken(context.Background(), srv.URL, nil, false)
		var authErr *AuthError
		if !errors.As(err, &authErr) || authErr.Code() != ErrCodeAuthExpired {
			t.Fatalf("expected AUTH_EXPIRED, got %v", err)
		}
		if HasToken(srv.URL) {
			t.Fatal("expected dead token file to be cleared when disk still has same failed refresh token")
		}
	})

	t.Run("preserves newer fresh token written concurrently during invalid_grant", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/oauth/token" {
				// Simulate a newer login/rotation writing a different refresh token to disk
				// before invalid_grant arrives.
				_ = SaveToken(&Token{
					Origin:       srv.URL,
					ClientID:     DefaultClientID,
					AccessToken:  "newer-fresh-access",
					RefreshToken: "newer-refresh-v2",
					ExpiresAt:    time.Now().UTC().Add(1 * time.Hour),
				})
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		if err := SaveToken(&Token{
			Origin:       srv.URL,
			ClientID:     DefaultClientID,
			AccessToken:  "old-acc",
			RefreshToken: "old-refresh-v1",
			ExpiresAt:    time.Now().UTC().Add(-5 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}

		tok, err := RefreshAccessToken(context.Background(), srv.URL, nil, false)
		if err != nil {
			t.Fatalf("expected newer fresh token to be returned instead of error, got %v", err)
		}
		if tok == nil || tok.AccessToken != "newer-fresh-access" || tok.RefreshToken != "newer-refresh-v2" {
			t.Fatalf("unexpected token: %+v", tok)
		}
		stored, loadErr := LoadToken(srv.URL)
		if loadErr != nil || stored.RefreshToken != "newer-refresh-v2" {
			t.Fatalf("newer token file was clobbered: err=%v stored=%+v", loadErr, stored)
		}
	})

	t.Run("preserves newer expired token without deleting on invalid_grant", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/oauth/token" {
				_ = SaveToken(&Token{
					Origin:       srv.URL,
					ClientID:     DefaultClientID,
					AccessToken:  "newer-but-expired-access",
					RefreshToken: "newer-refresh-v3",
					ExpiresAt:    time.Now().UTC().Add(-1 * time.Minute),
				})
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		if err := SaveToken(&Token{
			Origin:       srv.URL,
			ClientID:     DefaultClientID,
			AccessToken:  "old-acc",
			RefreshToken: "old-refresh-v1",
			ExpiresAt:    time.Now().UTC().Add(-5 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}

		_, err := RefreshAccessToken(context.Background(), srv.URL, nil, false)
		var authErr *AuthError
		if !errors.As(err, &authErr) || authErr.Code() != ErrCodeAuthExpired {
			t.Fatalf("expected AUTH_EXPIRED, got %v", err)
		}
		stored, loadErr := LoadToken(srv.URL)
		if loadErr != nil || stored.RefreshToken != "newer-refresh-v3" {
			t.Fatalf("newer token file must be preserved when refresh token differs: err=%v stored=%+v", loadErr, stored)
		}
	})
}

func TestUpdateTokenMetadataPreservesRotatedTokensAndRespectsLogout(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

	origin := "https://apiv2.laevitas.ch"
	exp := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)

	// Initial stale token that a caller like `whoami` might have read earlier.
	if err := SaveToken(&Token{
		Origin:       origin,
		ClientID:     DefaultClientID,
		AccessToken:  "stale-access-v1",
		RefreshToken: "stale-refresh-v1",
		Scope:        DefaultScope,
		ExpiresAt:    exp,
		Email:        "old@laevitas.ch",
		UserID:       "usr-old",
		Plan:         "free",
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate another process rotating the access/refresh tokens on disk.
	if err := SaveToken(&Token{
		Origin:       origin,
		ClientID:     DefaultClientID,
		AccessToken:  "rotated-access-v2",
		RefreshToken: "rotated-refresh-v2",
		Scope:        DefaultScope,
		ExpiresAt:    exp.Add(1 * time.Hour),
		Email:        "old@laevitas.ch",
		UserID:       "usr-old",
		Plan:         "free",
	}); err != nil {
		t.Fatal(err)
	}

	// UpdateTokenMetadata must merge ONLY email/userID/plan without touching rotated tokens.
	if err := UpdateTokenMetadata(context.Background(), origin, "new@laevitas.ch", "usr-new", "enterprise"); err != nil {
		t.Fatalf("UpdateTokenMetadata failed: %v", err)
	}

	disk, err := LoadToken(origin)
	if err != nil {
		t.Fatalf("LoadToken failed: %v", err)
	}
	if disk.AccessToken != "rotated-access-v2" || disk.RefreshToken != "rotated-refresh-v2" {
		t.Fatalf("UpdateTokenMetadata clobbered rotated tokens: %+v", disk)
	}
	if disk.Email != "new@laevitas.ch" || disk.UserID != "usr-new" || disk.Plan != "enterprise" {
		t.Fatalf("UpdateTokenMetadata did not update metadata: %+v", disk)
	}

	// If the user logged out concurrently, UpdateTokenMetadata must be a no-op and never recreate the file.
	if err := ClearToken(origin); err != nil {
		t.Fatal(err)
	}
	if err := UpdateTokenMetadata(context.Background(), origin, "ghost@laevitas.ch", "usr-ghost", "pro"); err != nil {
		t.Fatalf("UpdateTokenMetadata after logout returned error: %v", err)
	}
	if HasToken(origin) {
		t.Fatal("UpdateTokenMetadata must not resurrect a logged-out token file")
	}
}

func TestClampDeviceTimingAndSlowDownCap(t *testing.T) {
	cases := []struct {
		name         string
		inInterval   int
		inExpiry     int
		wantInterval time.Duration
		wantExpiry   time.Duration
	}{
		{"defaults for zero", 0, 0, 5 * time.Second, 10 * time.Minute},
		{"defaults for negative", -5, -10, 5 * time.Second, 10 * time.Minute},
		{"clamps tiny expiry up to 30s", 1, 5, 1 * time.Second, 30 * time.Second},
		{"clamps oversized interval and expiry", 9999, 999999, 60 * time.Second, 30 * time.Minute},
		{"preserves normal bounds", 7, 300, 7 * time.Second, 300 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotInt, gotExp := clampDeviceTiming(tc.inInterval, tc.inExpiry)
			if gotInt != tc.wantInterval || gotExp != tc.wantExpiry {
				t.Fatalf("clampDeviceTiming(%d, %d) = (%v, %v), want (%v, %v)",
					tc.inInterval, tc.inExpiry, gotInt, gotExp, tc.wantInterval, tc.wantExpiry)
			}
		})
	}

	// Verify LoginDevice clamps oversized server interval/expires_in and caps slow_down at 60s.
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
	polls := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/device/code":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":      "dev-cap",
				"user_code":        "CAPS-9999",
				"verification_uri": srv.URL + "/oauth/device",
				"expires_in":       999999,
				"interval":         9999,
			})
		case "/oauth/token":
			polls++
			w.Header().Set("Content-Type", "application/json")
			if polls == 1 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"slow_down"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"capped-access","refresh_token":"capped-refresh","expires_in":3600}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var gotPrompt DeviceCodePrompt
	var sleeps []time.Duration
	tok, err := LoginDevice(context.Background(), DeviceLoginOptions{
		Origin: srv.URL,
		OnPrompt: func(p DeviceCodePrompt) {
			gotPrompt = p
		},
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("LoginDevice failed: %v", err)
	}
	if gotPrompt.Interval != 60 || gotPrompt.ExpiresIn != 1800 {
		t.Fatalf("expected clamped prompt (60s, 1800s), got %+v", gotPrompt)
	}
	if len(sleeps) != 2 || sleeps[0] != 60*time.Second || sleeps[1] != 60*time.Second {
		t.Fatalf("expected capped 60s sleeps even after slow_down, got %v", sleeps)
	}
	if tok.AccessToken != "capped-access" {
		t.Fatalf("unexpected token: %+v", tok)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func jsonHTTPResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestValidateDeviceVerificationURI(t *testing.T) {
	validCases := []struct {
		name   string
		uri    string
		origin string
	}{
		{"prod dashboard for prod api", "https://app.laevitas.ch/oauth/device", "https://apiv2.laevitas.ch"},
		{"dev dashboard for dev api", "https://app.devitas.ch/oauth/device", "https://apiv2.devitas.ch"},
		{"normalized case and default port", "https://APP.LAEVITAS.CH:443/oauth/device", "https://APIV2.LAEVITAS.CH/"},
		{"canonical prod api origin", "https://apiv2.laevitas.ch/oauth/device", "https://apiv2.laevitas.ch"},
		{"canonical dev api origin", "https://apiv2.devitas.ch/oauth/device", "https://apiv2.devitas.ch"},
		{"loopback origin for unit tests", "http://127.0.0.1:12345/oauth/device", "http://127.0.0.1:12345"},
	}
	for _, tc := range validCases {
		t.Run("accepts/"+tc.name, func(t *testing.T) {
			if err := ValidateDeviceVerificationURI(tc.uri, tc.origin); err != nil {
				t.Fatalf("ValidateDeviceVerificationURI(%q, %q) unexpected error: %v", tc.uri, tc.origin, err)
			}
		})
	}

	invalidCases := []struct {
		name   string
		uri    string
		origin string
	}{
		{"cross-env dev dashboard for prod api", "https://app.devitas.ch/oauth/device", "https://apiv2.laevitas.ch"},
		{"cross-env prod dashboard for dev api", "https://app.laevitas.ch/oauth/device", "https://apiv2.devitas.ch"},
		{"untrusted host for prod", "https://evil.example/oauth/device", "https://apiv2.laevitas.ch"},
		{"untrusted host for dev", "https://evil.example/oauth/device", "https://apiv2.devitas.ch"},
		{"lookalike subdomain host", "https://app.laevitas.ch.evil.example/oauth/device", "https://apiv2.laevitas.ch"},
		{"non-default port on dashboard", "https://app.laevitas.ch:8443/oauth/device", "https://apiv2.laevitas.ch"},
		{"user_code query param on prod dashboard", "https://app.laevitas.ch/oauth/device?user_code=ABCD-1234", "https://apiv2.laevitas.ch"},
		{"uppercase USER_CODE query param on dev dashboard", "https://app.devitas.ch/oauth/device?USER_CODE=ABCD-1234", "https://apiv2.devitas.ch"},
		{"user_code query param on canonical api", "https://apiv2.laevitas.ch/oauth/device?user_code=ABCD-1234", "https://apiv2.laevitas.ch"},
		{"arbitrary query param on dashboard", "https://app.laevitas.ch/oauth/device?next=https://evil.example", "https://apiv2.laevitas.ch"},
		{"wrong path on dashboard", "https://app.laevitas.ch/other", "https://apiv2.laevitas.ch"},
		{"wrong path on canonical prod api", "https://apiv2.laevitas.ch/other", "https://apiv2.laevitas.ch"},
		{"authorize path on canonical prod api", "https://apiv2.laevitas.ch/oauth/authorize", "https://apiv2.laevitas.ch"},
		{"encoded path on canonical prod api", "https://apiv2.laevitas.ch/oauth%2Fdevice", "https://apiv2.laevitas.ch"},
		{"arbitrary query param on canonical prod api", "https://apiv2.laevitas.ch/oauth/device?next=https://evil.example", "https://apiv2.laevitas.ch"},
		{"wrong path on loopback api", "http://127.0.0.1:8080/evil", "http://127.0.0.1:8080"},
		{"trailing slash on dashboard", "https://app.laevitas.ch/oauth/device/", "https://apiv2.laevitas.ch"},
		{"encoded slash in dashboard path", "https://app.laevitas.ch/oauth%2Fdevice", "https://apiv2.laevitas.ch"},
		{"http prod dashboard", "http://app.laevitas.ch/oauth/device", "https://apiv2.laevitas.ch"},
		{"http dev dashboard", "http://app.devitas.ch/oauth/device", "https://apiv2.devitas.ch"},
		{"http prod api", "http://apiv2.laevitas.ch/oauth/device", "https://apiv2.laevitas.ch"},
		{"loopback URI for prod api", "http://127.0.0.1:8080/oauth/device", "https://apiv2.laevitas.ch"},
		{"embedded credentials on dashboard", "https://user:pass@app.laevitas.ch/oauth/device", "https://apiv2.laevitas.ch"},
		{"embedded credentials on api", "https://user@apiv2.laevitas.ch/oauth/device", "https://apiv2.laevitas.ch"},
		{"fragment on dashboard", "https://app.laevitas.ch/oauth/device#frag", "https://apiv2.laevitas.ch"},
		{"empty URI", "", "https://apiv2.laevitas.ch"},
	}
	for _, tc := range invalidCases {
		t.Run("rejects/"+tc.name, func(t *testing.T) {
			if err := ValidateDeviceVerificationURI(tc.uri, tc.origin); err == nil {
				t.Fatalf("expected ValidateDeviceVerificationURI(%q, %q) to fail", tc.uri, tc.origin)
			}
		})
	}
}

func TestLoginDeviceDashboardVerificationURIAndSingleStepInstructions(t *testing.T) {
	t.Run("succeeds with dashboard verification_uri and prints single-step instructions", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

		const origin = "https://apiv2.laevitas.ch"
		const dashboardURI = "https://app.laevitas.ch/oauth/device"
		const userCode = "WXYZ-5678"

		polls := 0
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Scheme+"://"+r.URL.Host != origin {
					t.Errorf("unexpected request host: %s", r.URL.String())
					return jsonHTTPResponse(http.StatusBadRequest, `{}`), nil
				}
				switch r.URL.Path {
				case "/.well-known/oauth-authorization-server":
					return jsonHTTPResponse(http.StatusOK, `{
						"issuer": "https://apiv2.laevitas.ch",
						"device_authorization_endpoint": "https://apiv2.laevitas.ch/oauth/device/code",
						"token_endpoint": "https://apiv2.laevitas.ch/oauth/token",
						"userinfo_endpoint": "https://apiv2.laevitas.ch/oauth/userinfo"
					}`), nil
				case "/oauth/device/code":
					return jsonHTTPResponse(http.StatusOK, `{
						"device_code": "dev-code-dashboard",
						"user_code": "WXYZ-5678",
						"verification_uri": "https://app.laevitas.ch/oauth/device",
						"expires_in": 600,
						"interval": 5
					}`), nil
				case "/oauth/token":
					polls++
					if polls == 1 {
						return jsonHTTPResponse(http.StatusBadRequest, `{"error":"authorization_pending"}`), nil
					}
					return jsonHTTPResponse(http.StatusOK, `{
						"access_token": "dashboard-access-tok",
						"refresh_token": "dashboard-refresh-tok",
						"scope": "read ask offline_access",
						"expires_in": 3600
					}`), nil
				case "/oauth/userinfo":
					return jsonHTTPResponse(http.StatusOK, `{
						"sub": "usr-dash",
						"email": "dash@laevitas.ch",
						"plan": "pro"
					}`), nil
				default:
					return jsonHTTPResponse(http.StatusNotFound, `{}`), nil
				}
			}),
		}

		var gotPrompt DeviceCodePrompt
		var instructions string
		tok, err := LoginDevice(context.Background(), DeviceLoginOptions{
			Origin:     origin,
			HTTPClient: client,
			OnPrompt: func(p DeviceCodePrompt) {
				gotPrompt = p
				instructions = p.FormatInstructions("", "")
			},
			Sleep: func(_ context.Context, _ time.Duration) error { return nil },
		})
		if err != nil {
			t.Fatalf("LoginDevice failed: %v", err)
		}
		if gotPrompt.Origin != origin || gotPrompt.VerificationURI != dashboardURI || gotPrompt.UserCode != userCode {
			t.Fatalf("unexpected prompt: %+v", gotPrompt)
		}
		wantMain := "Open " + dashboardURI + " in your browser and enter code: " + userCode
		if !strings.Contains(instructions, wantMain) {
			t.Fatalf("instructions %q missing %q", instructions, wantMain)
		}
		wantFallback := origin + "/oauth/device"
		if !strings.Contains(instructions, wantFallback) {
			t.Fatalf("instructions %q missing API key fallback %q", instructions, wantFallback)
		}
		if strings.Contains(instructions, "user_code=") || strings.Contains(instructions, "Direct link") {
			t.Fatalf("instructions must not print a prefilled verification_uri_complete: %q", instructions)
		}
		for _, field := range strings.Fields(instructions) {
			if strings.HasPrefix(field, "http://") || strings.HasPrefix(field, "https://") {
				if strings.Contains(field, userCode) || strings.Contains(field, "?") {
					t.Fatalf("URL %q in instructions must not embed user code or query params", field)
				}
			}
		}
		if tok.AccessToken != "dashboard-access-tok" || tok.Email != "dash@laevitas.ch" {
			t.Fatalf("unexpected token: %+v", tok)
		}
		if !HasToken(origin) {
			t.Fatal("expected token to be persisted for prod origin")
		}
	})

	t.Run("ignores legacy verification_uri_complete and never embeds code in printed URLs", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/.well-known/oauth-authorization-server":
					return jsonHTTPResponse(http.StatusNotFound, `{}`), nil
				case "/oauth/device/code":
					return jsonHTTPResponse(http.StatusOK, `{
						"device_code": "dev-legacy",
						"user_code": "LEAK-9999",
						"verification_uri": "https://app.devitas.ch/oauth/device",
						"verification_uri_complete": "https://app.devitas.ch/oauth/device?user_code=LEAK-9999",
						"expires_in": 300,
						"interval": 5
					}`), nil
				case "/oauth/token":
					return jsonHTTPResponse(http.StatusOK, `{"access_token":"dev-tok","refresh_token":"dev-ref","expires_in":3600}`), nil
				case "/oauth/userinfo":
					return jsonHTTPResponse(http.StatusOK, `{"email":"dev@laevitas.ch"}`), nil
				default:
					return jsonHTTPResponse(http.StatusNotFound, `{}`), nil
				}
			}),
		}

		var instructions string
		_, err := LoginDevice(context.Background(), DeviceLoginOptions{
			Origin:     "https://apiv2.devitas.ch",
			HTTPClient: client,
			OnPrompt: func(p DeviceCodePrompt) {
				instructions = p.FormatInstructions("", "")
			},
			Sleep: func(_ context.Context, _ time.Duration) error { return nil },
		})
		if err != nil {
			t.Fatalf("LoginDevice failed: %v", err)
		}
		if strings.Contains(instructions, "user_code=") {
			t.Fatalf("instructions leaked verification_uri_complete: %q", instructions)
		}
		if !strings.Contains(instructions, "https://app.devitas.ch/oauth/device") || !strings.Contains(instructions, "https://apiv2.devitas.ch/oauth/device") {
			t.Fatalf("instructions missing expected dev URLs: %q", instructions)
		}
	})

	t.Run("rejects cross-environment dashboard verification_uri", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/.well-known/oauth-authorization-server":
					return jsonHTTPResponse(http.StatusNotFound, `{}`), nil
				case "/oauth/device/code":
					return jsonHTTPResponse(http.StatusOK, `{
						"device_code": "dev-cross",
						"user_code": "XENV-1111",
						"verification_uri": "https://app.devitas.ch/oauth/device",
						"expires_in": 300,
						"interval": 5
					}`), nil
				default:
					return jsonHTTPResponse(http.StatusNotFound, `{}`), nil
				}
			}),
		}

		if _, err := LoginDevice(context.Background(), DeviceLoginOptions{
			Origin:     "https://apiv2.laevitas.ch",
			HTTPClient: client,
			Sleep:      func(_ context.Context, _ time.Duration) error { return nil },
		}); err == nil {
			t.Fatal("expected LoginDevice to reject cross-environment dashboard verification_uri")
		}
	})
}

func TestBrowserRedirectURIAndTerminalClientLifecycle(t *testing.T) {
	if BrowserClientID != "laevitas-terminal" {
		t.Fatalf("BrowserClientID = %q, want laevitas-terminal", BrowserClientID)
	}
	if BrowserScope != "read ask" {
		t.Fatalf("BrowserScope = %q, want 'read ask'", BrowserScope)
	}

	valid := []string{
		"https://terminal.laevitas.ch/oauth/callback",
		"https://terminal.devitas.ch/oauth/callback",
		"http://127.0.0.1:4173/oauth/callback",
		"http://localhost:4173/oauth/callback",
		"http://[::1]:4173/oauth/callback",
	}
	for _, r := range valid {
		if err := ValidateBrowserRedirectURI(r); err != nil {
			t.Fatalf("expected valid browser redirect URI %q, got %v", r, err)
		}
	}

	invalid := []string{
		"http://terminal.laevitas.ch/oauth/callback",
		"https://terminal.laevitas.ch/callback",
		"https://terminal.laevitas.ch/oauth/callback?code=1",
		"https://terminal.laevitas.ch/oauth/callback#frag",
		"https://user@terminal.laevitas.ch/oauth/callback",
		"javascript:alert(1)",
		"",
	}
	for _, r := range invalid {
		if err := ValidateBrowserRedirectURI(r); err == nil {
			t.Fatalf("expected invalid browser redirect URI %q to fail", r)
		}
	}

	// Verify laevitas-terminal access-only token (scopes "read ask", no refresh_token)
	// works cleanly through RefreshAccessToken (non-expired), WhoAmI, and RevokeAndClear.
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
	const secretToken = "lvt_terminal_secret_access_tok"
	var revokedClientID, revokedToken, revokedHint string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/userinfo":
			if r.Header.Get("Authorization") != "Bearer "+secretToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sub":"usr-term","email":"term@laevitas.ch","plan":"pro","scopes":["read","ask"],"history_months":null,"has_api_access":true}`))
		case "/oauth/revoke":
			if err := r.ParseForm(); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			revokedClientID = r.FormValue("client_id")
			revokedToken = r.FormValue("token")
			revokedHint = r.FormValue("token_type_hint")
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	if err := SaveToken(&Token{
		Origin:      srv.URL,
		ClientID:    BrowserClientID,
		AccessToken: secretToken,
		Scope:       BrowserScope,
		ExpiresAt:   time.Now().UTC().Add(30 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	got, err := RefreshAccessToken(context.Background(), srv.URL, nil, false)
	if err != nil || got.AccessToken != secretToken || got.ClientID != BrowserClientID {
		t.Fatalf("RefreshAccessToken = (%+v, %v), want valid terminal token", got, err)
	}

	info, err := WhoAmI(context.Background(), srv.URL, got.AccessToken, nil)
	if err != nil || info.Email != "term@laevitas.ch" || info.EffectivePlan() != "pro" {
		t.Fatalf("WhoAmI = (%+v, %v), want term@laevitas.ch / pro", info, err)
	}

	revRes, err := RevokeAndClear(context.Background(), srv.URL, nil)
	if err != nil || !revRes.RemoteRevoked || !revRes.HadLocalToken {
		t.Fatalf("RevokeAndClear = (%+v, %v), want RemoteRevoked=true", revRes, err)
	}
	if revokedClientID != BrowserClientID || revokedToken != secretToken || revokedHint != "access_token" {
		t.Fatalf("revoke form = (client_id=%q, token=%q, hint=%q)", revokedClientID, revokedToken, revokedHint)
	}
	if HasToken(srv.URL) {
		t.Fatal("expected token cleared after RevokeAndClear")
	}

	// Expired access-only token without refresh_token must return AUTH_EXPIRED without leaking token.
	if err := SaveToken(&Token{
		Origin:      srv.URL,
		ClientID:    BrowserClientID,
		AccessToken: secretToken,
		Scope:       BrowserScope,
		ExpiresAt:   time.Now().UTC().Add(-5 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	_, err = RefreshAccessToken(context.Background(), srv.URL, nil, false)
	var authErr *AuthError
	if !errors.As(err, &authErr) || authErr.Code() != ErrCodeAuthExpired {
		t.Fatalf("expected AUTH_EXPIRED for expired access-only token, got %v", err)
	}
	if strings.Contains(authErr.Error(), secretToken) {
		t.Fatalf("error message leaked access token: %s", authErr.Error())
	}

	// L2: forceRefresh=true (e.g. after HTTP 401 server-side revocation) on a token
	// with no refresh_token must clear the stored token immediately and return AUTH_EXPIRED.
	if err := SaveToken(&Token{
		Origin:      srv.URL,
		ClientID:    BrowserClientID,
		AccessToken: secretToken,
		Scope:       BrowserScope,
		ExpiresAt:   time.Now().UTC().Add(30 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if !HasToken(srv.URL) {
		t.Fatal("expected stored token before forceRefresh")
	}
	_, err = RefreshAccessToken(context.Background(), srv.URL, nil, true)
	var forceErr *AuthError
	if !errors.As(err, &forceErr) || forceErr.Code() != ErrCodeAuthExpired {
		t.Fatalf("expected AUTH_EXPIRED on forceRefresh with no refresh_token, got %v", err)
	}
	if HasToken(srv.URL) {
		t.Fatal("expected stale access-only token to be cleared on forceRefresh=true")
	}
}

func TestNegotiateScopeAndHasScope(t *testing.T) {
	if !HasScope("read ask offline_access", "ask") {
		t.Fatal("expected HasScope to match ask")
	}
	if HasScope("read offline_access", "ask") {
		t.Fatal("expected HasScope to return false when ask is absent")
	}
	if HasScope("read ask_extra offline_access", "ask") {
		t.Fatal("expected HasScope not to match partial token")
	}
	if HasScope("", "ask") || HasScope("read ask", "") {
		t.Fatal("expected HasScope to return false for empty inputs")
	}

	cases := []struct {
		name      string
		requested string
		def       string
		supported []string
		want      string
	}{
		{
			name:      "prod scopes_supported omits ask for CLI",
			def:       DefaultScope,
			supported: []string{"read", "mcp:tools", "offline_access"},
			want:      "read offline_access",
		},
		{
			name:      "dev scopes_supported includes ask for CLI",
			def:       DefaultScope,
			supported: []string{"read", "mcp:tools", "ask", "offline_access"},
			want:      "read ask offline_access",
		},
		{
			name:      "the permission to approve is requested once the server offers it",
			def:       DefaultScope,
			supported: []string{"read", "mcp:tools", "ask", "approve", "offline_access"},
			want:      "read ask approve offline_access",
		},
		{
			name:      "prod scopes_supported omits ask for browser terminal",
			def:       BrowserScope,
			supported: []string{"read", "mcp:tools", "offline_access"},
			want:      "read",
		},
		{
			name:      "dev scopes_supported includes ask for browser terminal",
			def:       BrowserScope,
			supported: []string{"read", "mcp:tools", "ask", "offline_access"},
			want:      "read ask",
		},
		{
			name:      "empty scopes_supported falls back to default",
			def:       DefaultScope,
			supported: nil,
			want:      DefaultScope,
		},
		{
			name:      "explicit custom scope overrides scopes_supported",
			requested: "read custom_scope",
			def:       DefaultScope,
			supported: []string{"read", "offline_access"},
			want:      "read custom_scope",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NegotiateScope(tc.requested, tc.def, tc.supported); got != tc.want {
				t.Fatalf("NegotiateScope(%q, %q, %v) = %q, want %q", tc.requested, tc.def, tc.supported, got, tc.want)
			}
		})
	}
}

func TestLoginBrowserAndDeviceScopeNegotiation(t *testing.T) {
	cases := []struct {
		name            string
		scopesSupported []string
		wantScope       string
	}{
		{
			name:            "prod scopes_supported omits ask",
			scopesSupported: []string{"read", "mcp:tools", "offline_access"},
			wantScope:       "read offline_access",
		},
		{
			name:            "dev scopes_supported includes ask",
			scopesSupported: []string{"read", "mcp:tools", "ask", "offline_access"},
			wantScope:       "read ask offline_access",
		},
		{
			name:            "omitted scopes_supported falls back to DefaultScope",
			scopesSupported: nil,
			wantScope:       DefaultScope,
		},
	}

	for _, tc := range cases {
		t.Run("browser/"+tc.name, func(t *testing.T) {
			t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

			var gotAuthorizeScope string
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/.well-known/oauth-authorization-server":
					w.Header().Set("Content-Type", "application/json")
					payload := map[string]any{
						"issuer":                 srv.URL,
						"authorization_endpoint": srv.URL + "/oauth/authorize",
						"token_endpoint":         srv.URL + "/oauth/token",
						"userinfo_endpoint":      srv.URL + "/oauth/userinfo",
					}
					if tc.scopesSupported != nil {
						payload["scopes_supported"] = tc.scopesSupported
					}
					_ = json.NewEncoder(w).Encode(payload)
				case "/oauth/token":
					w.Header().Set("Content-Type", "application/json")
					// Deliberately omit "scope" in token response to verify finalized token uses negotiated scope.
					_ = json.NewEncoder(w).Encode(map[string]any{
						"access_token":  "browser-scope-access",
						"refresh_token": "browser-scope-refresh",
						"expires_in":    3600,
					})
				case "/oauth/userinfo":
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"email": "user@laevitas.ch"})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			tok, err := LoginBrowser(context.Background(), BrowserLoginOptions{
				Origin:  srv.URL,
				Timeout: 10 * time.Second,
				OpenBrowser: func(authURL string) error {
					u, parseErr := url.Parse(authURL)
					if parseErr != nil {
						t.Errorf("invalid authURL: %v", parseErr)
						return nil
					}
					q := u.Query()
					gotAuthorizeScope = q.Get("scope")
					callbackURL := q.Get("redirect_uri") + "?code=scope-code&state=" + url.QueryEscape(q.Get("state"))
					go func() {
						if resp, reqErr := http.Get(callbackURL); reqErr == nil {
							_ = resp.Body.Close()
						}
					}()
					return nil
				},
			})
			if err != nil {
				t.Fatalf("LoginBrowser failed: %v", err)
			}
			if gotAuthorizeScope != tc.wantScope {
				t.Fatalf("authorize scope = %q, want %q", gotAuthorizeScope, tc.wantScope)
			}
			if tok.Scope != tc.wantScope {
				t.Fatalf("persisted token scope = %q, want %q", tok.Scope, tc.wantScope)
			}
		})

		t.Run("device/"+tc.name, func(t *testing.T) {
			t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

			var gotDeviceScope string
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/.well-known/oauth-authorization-server":
					w.Header().Set("Content-Type", "application/json")
					payload := map[string]any{
						"issuer":                        srv.URL,
						"device_authorization_endpoint": srv.URL + "/oauth/device/code",
						"token_endpoint":                srv.URL + "/oauth/token",
						"userinfo_endpoint":             srv.URL + "/oauth/userinfo",
					}
					if tc.scopesSupported != nil {
						payload["scopes_supported"] = tc.scopesSupported
					}
					_ = json.NewEncoder(w).Encode(payload)
				case "/oauth/device/code":
					_ = r.ParseForm()
					gotDeviceScope = r.FormValue("scope")
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"device_code":      "dev-scope-code",
						"user_code":        "SCOP-1234",
						"verification_uri": srv.URL + "/oauth/device",
						"expires_in":       300,
						"interval":         1,
					})
				case "/oauth/token":
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"access_token":  "device-scope-access",
						"refresh_token": "device-scope-refresh",
						"expires_in":    3600,
					})
				case "/oauth/userinfo":
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"email": "user@laevitas.ch"})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			tok, err := LoginDevice(context.Background(), DeviceLoginOptions{
				Origin: srv.URL,
				Sleep:  func(_ context.Context, _ time.Duration) error { return nil },
			})
			if err != nil {
				t.Fatalf("LoginDevice failed: %v", err)
			}
			if gotDeviceScope != tc.wantScope {
				t.Fatalf("device/code scope = %q, want %q", gotDeviceScope, tc.wantScope)
			}
			if tok.Scope != tc.wantScope {
				t.Fatalf("persisted device token scope = %q, want %q", tok.Scope, tc.wantScope)
			}
		})
	}
}
