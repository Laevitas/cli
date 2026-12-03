package cmd

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/laevitas/cli/internal/browser"
	"github.com/laevitas/cli/internal/cmdutil"
	internalConfig "github.com/laevitas/cli/internal/config"
	"github.com/laevitas/cli/internal/oauth"
	"github.com/laevitas/cli/internal/output"
	"github.com/laevitas/cli/internal/x402"
)

type whoamiResult struct {
	Authenticated bool     `json:"authenticated"`
	AuthMethod    string   `json:"auth_method"`
	Source        string   `json:"source,omitempty"`
	Origin        string   `json:"origin"`
	Email         string   `json:"email,omitempty"`
	UserID        string   `json:"user_id,omitempty"`
	Plan          string   `json:"plan,omitempty"`
	Scopes        []string `json:"scopes,omitempty"`
	HistoryLimit  string   `json:"history_limit,omitempty"`
	HistoryDays   int      `json:"history_days,omitempty"`
	ExpiresAt     string   `json:"expires_at,omitempty"`
	WalletAddress string   `json:"wallet_address,omitempty"`
}

var whoamiCmd = &cobra.Command{
	Use:   "whoami",
	Short: "Show the active authentication method, account metadata, scopes, and plan",
	Long: `Display the active authentication method (oauth, api-key, internal, or
wallet) and account metadata for the configured API origin. When signed in via
OAuth, fetches live account details, scopes, plan, and history limit from
GET /oauth/userinfo. Secrets and tokens are never printed.`,
	Example: `  laevitas whoami
  laevitas whoami -o json`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if browser.Enabled {
			return &cmdutil.CLIError{
				CodeStr:    cmdutil.ErrCodeInvalidArgs,
				StatusCode: http.StatusNotImplemented,
				Message:    "whoami is unavailable in the browser runtime.",
				Suggestion: "Use `laevitas agent account` or `laevitas doctor` in the browser terminal.",
			}
		}

		cfg, err := cmdutil.LoadConfig()
		if err != nil {
			return err
		}

		authPref := cfg.Auth
		if authPref == "" {
			authPref = internalConfig.AuthTypeAuto
		}

		res := whoamiResult{
			Authenticated: true,
			Origin:        strings.TrimRight(cfg.BaseURL, "/"),
		}

		switch {
		case cfg.InternalToken != "":
			res.AuthMethod = "internal"
			res.Source = "env"

		case cfg.APIKey != "" && authPref != internalConfig.AuthTypeOAuth && authPref != internalConfig.AuthTypeX402 && authPref != internalConfig.AuthTypeCredits:
			res.AuthMethod = "api-key"
			if os.Getenv("LAEVITAS_API_KEY") != "" {
				res.Source = "env"
			} else {
				res.Source = "config"
			}

		case authPref == internalConfig.AuthTypeOAuth || (authPref == internalConfig.AuthTypeAuto && oauth.HasToken(cfg.BaseURL)):
			tok, err := oauth.RefreshAccessToken(cmd.Context(), cfg.BaseURL, nil, false)
			if err != nil {
				if errors.Is(err, oauth.ErrNotLoggedIn) {
					return &cmdutil.CLIError{
						CodeStr:    cmdutil.ErrCodeAuthMissing,
						StatusCode: http.StatusUnauthorized,
						Message:    "No OAuth session found for " + res.Origin + ".",
						Suggestion: "Run `laevitas login` (or `laevitas login --device` on headless machines).",
					}
				}
				return oauthToCLIError(err)
			}

			info, infoErr := oauth.WhoAmI(cmd.Context(), cfg.BaseURL, tok.AccessToken, nil)
			if infoErr != nil {
				var authErr *oauth.AuthError
				if errors.As(infoErr, &authErr) && authErr.StatusCode == http.StatusUnauthorized {
					if refreshed, refErr := oauth.RefreshAccessToken(cmd.Context(), cfg.BaseURL, nil, true); refErr == nil && refreshed != nil {
						tok = refreshed
						info, infoErr = oauth.WhoAmI(cmd.Context(), cfg.BaseURL, tok.AccessToken, nil)
					}
				}
			}
			if infoErr != nil {
				var authErr *oauth.AuthError
				if errors.As(infoErr, &authErr) && (authErr.StatusCode == http.StatusUnauthorized || authErr.StatusCode == http.StatusForbidden) {
					return oauthToCLIError(infoErr)
				}
			}

			res.AuthMethod = "oauth"
			res.Origin = tok.Origin
			res.Email = tok.Email
			res.UserID = tok.UserID
			res.Plan = tok.Plan
			res.Scopes = oauth.SplitScopes(tok.Scope)
			if !tok.ExpiresAt.IsZero() {
				res.ExpiresAt = tok.ExpiresAt.UTC().Format(time.RFC3339)
			}

			if info != nil {
				if strings.TrimSpace(info.Email) != "" {
					res.Email = strings.TrimSpace(info.Email)
				}
				if uid := info.EffectiveUserID(); uid != "" {
					res.UserID = uid
				}
				if plan := info.EffectivePlan(); plan != "" {
					res.Plan = plan
				}
				if scopes := info.EffectiveScopes(); len(scopes) > 0 {
					res.Scopes = scopes
				}
				res.HistoryLimit = strings.TrimSpace(info.HistoryLimit)
				res.HistoryDays = info.HistoryDays

				// Refresh cached account metadata locally if anything changed.
				if res.Email != tok.Email || res.UserID != tok.UserID || res.Plan != tok.Plan {
					tok.Email = res.Email
					tok.UserID = res.UserID
					tok.Plan = res.Plan
					_ = oauth.SaveToken(tok)
				}
			}

		case cfg.WalletKey != "":
			res.AuthMethod = "wallet"
			if os.Getenv("LAEVITAS_WALLET_KEY") != "" {
				res.Source = "env"
			} else {
				res.Source = "config"
			}
			if pc, pcErr := x402.NewPaymentClient(cfg.WalletKey); pcErr == nil {
				res.WalletAddress = pc.Address()
			}

		default:
			return &cmdutil.CLIError{
				CodeStr:    cmdutil.ErrCodeAuthMissing,
				StatusCode: http.StatusUnauthorized,
				Message:    "Not authenticated.",
				Suggestion: "Run `laevitas login` (or `laevitas login --device` on headless machines).",
			}
		}

		printer := cmdutil.MustPrinter()
		if printer.Format == output.FormatJSON {
			return writeAuthJSON(cmd.OutOrStdout(), "laevitas whoami", res)
		}

		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "Auth method:    %s\n", res.AuthMethod)
		fmt.Fprintf(out, "Origin:         %s\n", res.Origin)
		if res.Source != "" {
			fmt.Fprintf(out, "Source:         %s\n", res.Source)
		}
		if res.Email != "" {
			fmt.Fprintf(out, "Email:          %s\n", res.Email)
		}
		if res.UserID != "" {
			fmt.Fprintf(out, "User ID:        %s\n", res.UserID)
		}
		if res.Plan != "" {
			fmt.Fprintf(out, "Plan:           %s\n", res.Plan)
		}
		if len(res.Scopes) > 0 {
			fmt.Fprintf(out, "Scopes:         %s\n", strings.Join(res.Scopes, ", "))
		}
		if res.HistoryLimit != "" {
			fmt.Fprintf(out, "History limit:  %s\n", res.HistoryLimit)
		} else if res.HistoryDays > 0 {
			fmt.Fprintf(out, "History limit:  %d days\n", res.HistoryDays)
		}
		if res.ExpiresAt != "" {
			fmt.Fprintf(out, "Token expires:  %s\n", res.ExpiresAt)
		}
		if res.WalletAddress != "" {
			fmt.Fprintf(out, "Wallet:         %s\n", res.WalletAddress)
		}
		return nil
	},
}
