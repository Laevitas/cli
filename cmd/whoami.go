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
	Authenticated bool               `json:"authenticated"`
	AuthMethod    string             `json:"auth_method"`
	Source        string             `json:"source,omitempty"`
	Origin        string             `json:"origin"`
	Email         string             `json:"email,omitempty"`
	UserID        string             `json:"user_id,omitempty"`
	Plan          string             `json:"plan,omitempty"`
	Scopes        []string           `json:"scopes,omitempty"`
	HistoryMonths *oauth.NullableInt `json:"history_months,omitempty"`
	HistoryLimit  string             `json:"history_limit,omitempty"`
	HasAPIAccess  *bool              `json:"has_api_access,omitempty"`
	ExpiresAt     string             `json:"expires_at,omitempty"`
	WalletAddress string             `json:"wallet_address,omitempty"`
	Verified      *bool              `json:"verified,omitempty"`
	Warning       string             `json:"warning,omitempty"`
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

		res, err := resolveWhoAmI(cmd, cfg)
		if err != nil {
			return err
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
		}
		if res.HasAPIAccess != nil {
			if *res.HasAPIAccess {
				fmt.Fprintf(out, "API access:     yes\n")
			} else {
				fmt.Fprintf(out, "API access:     no\n")
			}
		}
		if res.ExpiresAt != "" {
			fmt.Fprintf(out, "Token expires:  %s\n", res.ExpiresAt)
		}
		if res.WalletAddress != "" {
			fmt.Fprintf(out, "Wallet:         %s\n", res.WalletAddress)
		}
		if res.Warning != "" {
			output.Warnf("%s", res.Warning)
		}
		return nil
	},
}

func resolveWhoAmI(cmd *cobra.Command, cfg *internalConfig.Config) (*whoamiResult, error) {
	authPref := cfg.Auth
	if authPref == "" {
		authPref = internalConfig.AuthTypeAuto
	}

	res := &whoamiResult{
		Authenticated: true,
		Origin:        strings.TrimRight(cfg.BaseURL, "/"),
	}

	// 1. In-cluster internal token — strictly isolated, never inspects disk OAuth files.
	if cfg.InternalToken != "" {
		res.AuthMethod = "internal"
		res.Source = "env"
		return res, nil
	}

	apiKeyFromEnv := cfg.APIKeyFromEnv || (cfg.APIKey != "" && os.Getenv("LAEVITAS_API_KEY") != "")
	authFromEnv := cfg.AuthFromEnv || os.Getenv("LAEVITAS_AUTH") != ""
	if authPref == internalConfig.AuthTypeOAuth && apiKeyFromEnv && !authFromEnv {
		authPref = internalConfig.AuthTypeAPIKey
	}

	switch {
	case cfg.APIKey != "" && authPref != internalConfig.AuthTypeOAuth && authPref != internalConfig.AuthTypeX402 && authPref != internalConfig.AuthTypeCredits:
		res.AuthMethod = "api-key"
		if apiKeyFromEnv {
			res.Source = "env"
		} else {
			res.Source = "config"
		}

	case authPref == internalConfig.AuthTypeOAuth || (authPref == internalConfig.AuthTypeAuto && oauth.HasToken(cfg.BaseURL)):
		tok, err := oauth.RefreshAccessToken(cmd.Context(), cfg.BaseURL, nil, false)
		if err != nil {
			if errors.Is(err, oauth.ErrNotLoggedIn) {
				return nil, &cmdutil.CLIError{
					CodeStr:    cmdutil.ErrCodeAuthMissing,
					StatusCode: http.StatusUnauthorized,
					Message:    "No OAuth session found for " + res.Origin + ".",
					Suggestion: "Run `laevitas login` (or `laevitas login --device` on headless machines).",
				}
			}
			return nil, oauthToCLIError(err)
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
				return nil, oauthToCLIError(infoErr)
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

		if infoErr != nil {
			verified := false
			res.Verified = &verified
			res.Warning = fmt.Sprintf("could not verify live account metadata from /oauth/userinfo (%s); displaying cached local metadata", oauth.SanitizeTerminalText(infoErr.Error()))
		} else if info != nil {
			verified := true
			res.Verified = &verified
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
			if info.HistoryMonths.Set {
				hm := info.HistoryMonths
				res.HistoryMonths = &hm
			}
			if hl := info.FormatHistoryLimit(); hl != "" {
				res.HistoryLimit = hl
			}
			res.HasAPIAccess = info.HasAPIAccess
			if res.ExpiresAt == "" && strings.TrimSpace(info.ExpiresAt) != "" {
				res.ExpiresAt = strings.TrimSpace(info.ExpiresAt)
			}

			// Refresh cached account metadata under lock without ever overwriting rotated tokens.
			if res.Email != tok.Email || res.UserID != tok.UserID || res.Plan != tok.Plan {
				_ = oauth.UpdateTokenMetadata(cmd.Context(), tok.Origin, res.Email, res.UserID, res.Plan)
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
		return nil, &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeAuthMissing,
			StatusCode: http.StatusUnauthorized,
			Message:    "Not authenticated.",
			Suggestion: "Run `laevitas login` (or `laevitas login --device` on headless machines).",
		}
	}

	return res, nil
}
