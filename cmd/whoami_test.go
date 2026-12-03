package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	internalConfig "github.com/laevitas/cli/internal/config"
	"github.com/laevitas/cli/internal/oauth"
)

func TestResolveWhoAmIHistoryMonthsVerifiedWarningAndPrecedence(t *testing.T) {
	t.Run("parses history_months null/0/N and has_api_access from /oauth/userinfo", func(t *testing.T) {
		cases := []struct {
			name        string
			payload     string
			wantLimit   string
			wantAPIAcc  bool
			wantRawJSON string
		}{
			{
				name:        "null = unlimited",
				payload:     `{"sub":"u1","email":"pro@laevitas.ch","plan":"pro","scopes":["read","ask"],"history_months":null,"has_api_access":true}`,
				wantLimit:   "unlimited",
				wantAPIAcc:  true,
				wantRawJSON: `"history_months":null`,
			},
			{
				name:        "0 = none (inactive)",
				payload:     `{"sub":"u2","email":"free@laevitas.ch","plan":"free","scopes":["read"],"history_months":0,"has_api_access":false}`,
				wantLimit:   "none (inactive)",
				wantAPIAcc:  false,
				wantRawJSON: `"history_months":0`,
			},
			{
				name:        "12 = 12 months",
				payload:     `{"sub":"u3","email":"std@laevitas.ch","plan":"standard","scopes":["read","ask"],"history_months":12,"has_api_access":true}`,
				wantLimit:   "12 months",
				wantAPIAcc:  true,
				wantRawJSON: `"history_months":12`,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
				t.Setenv("LAEVITAS_INTERNAL_TOKEN", "")
				t.Setenv("LAEVITAS_API_KEY", "")
				t.Setenv("LAEVITAS_AUTH", "")

				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/oauth/userinfo" {
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(tc.payload))
						return
					}
					w.WriteHeader(http.StatusNotFound)
				}))
				defer srv.Close()

				if err := oauth.SaveToken(&oauth.Token{
					Origin:      srv.URL,
					ClientID:    oauth.DefaultClientID,
					AccessToken: "live-oauth-token",
					Scope:       oauth.DefaultScope,
					ExpiresAt:   time.Now().UTC().Add(1 * time.Hour),
				}); err != nil {
					t.Fatal(err)
				}

				c := &cobra.Command{}
				c.SetContext(context.Background())
				res, err := resolveWhoAmI(c, &internalConfig.Config{BaseURL: srv.URL})
				if err != nil {
					t.Fatalf("resolveWhoAmI failed: %v", err)
				}
				if res.AuthMethod != "oauth" || res.HistoryLimit != tc.wantLimit {
					t.Fatalf("got method=%q limit=%q, want oauth / %q", res.AuthMethod, res.HistoryLimit, tc.wantLimit)
				}
				if res.HasAPIAccess == nil || *res.HasAPIAccess != tc.wantAPIAcc {
					t.Fatalf("HasAPIAccess = %v, want %v", res.HasAPIAccess, tc.wantAPIAcc)
				}
				if res.Verified == nil || !*res.Verified || res.Warning != "" {
					t.Fatalf("expected verified=true and empty warning, got verified=%v warning=%q", res.Verified, res.Warning)
				}
				raw, err := json.Marshal(res)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(raw), tc.wantRawJSON) {
					t.Fatalf("JSON %s missing %s", string(raw), tc.wantRawJSON)
				}
			})
		}
	})

	t.Run("sets verified=false and warning when /oauth/userinfo returns 500", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		t.Setenv("LAEVITAS_INTERNAL_TOKEN", "")
		t.Setenv("LAEVITAS_API_KEY", "")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/oauth/userinfo" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		if err := oauth.SaveToken(&oauth.Token{
			Origin:      srv.URL,
			ClientID:    oauth.DefaultClientID,
			AccessToken: "cached-token",
			Email:       "cached@laevitas.ch",
			Plan:        "pro",
			ExpiresAt:   time.Now().UTC().Add(1 * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}

		c := &cobra.Command{}
		c.SetContext(context.Background())
		res, err := resolveWhoAmI(c, &internalConfig.Config{BaseURL: srv.URL})
		if err != nil {
			t.Fatalf("resolveWhoAmI failed: %v", err)
		}
		if res.Verified == nil || *res.Verified {
			t.Fatalf("expected verified=false on userinfo 500, got %v", res.Verified)
		}
		if res.Warning == "" {
			t.Fatal("expected non-empty warning when userinfo fails")
		}
		if res.Email != "cached@laevitas.ch" {
			t.Fatalf("expected cached email fallback, got %q", res.Email)
		}
	})

	t.Run("LAEVITAS_INTERNAL_TOKEN isolated and LAEVITAS_API_KEY overrides config oauth", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())

		c := &cobra.Command{}
		c.SetContext(context.Background())

		resInternal, err := resolveWhoAmI(c, &internalConfig.Config{
			BaseURL:       "https://apiv2.laevitas.ch",
			InternalToken: "internal-secret",
			Auth:          internalConfig.AuthTypeOAuth,
		})
		if err != nil || resInternal.AuthMethod != "internal" {
			t.Fatalf("expected internal auth, got res=%+v err=%v", resInternal, err)
		}

		t.Setenv("LAEVITAS_API_KEY", "env-key")
		t.Setenv("LAEVITAS_AUTH", "")
		resAPIKey, err := resolveWhoAmI(c, &internalConfig.Config{
			BaseURL:       "https://apiv2.laevitas.ch",
			APIKey:        "env-key",
			APIKeyFromEnv: true,
			Auth:          internalConfig.AuthTypeOAuth,
			AuthFromEnv:   false,
		})
		if err != nil || resAPIKey.AuthMethod != "api-key" || resAPIKey.Source != "env" {
			t.Fatalf("expected env api-key override, got res=%+v err=%v", resAPIKey, err)
		}
	})
}
