package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/laevitas/cli/internal/browser"
	"github.com/laevitas/cli/internal/cmdutil"
	"github.com/laevitas/cli/internal/oauth"
	"github.com/laevitas/cli/internal/output"
)

var (
	loginDevice    bool
	loginNoBrowser bool
)

type loginResult struct {
	Authenticated bool     `json:"authenticated"`
	AuthMethod    string   `json:"auth_method"`
	Origin        string   `json:"origin"`
	Email         string   `json:"email,omitempty"`
	UserID        string   `json:"user_id,omitempty"`
	Plan          string   `json:"plan,omitempty"`
	Scopes        []string `json:"scopes,omitempty"`
	ExpiresAt     string   `json:"expires_at,omitempty"`
}

var loginCmd = &cobra.Command{
	Use:   "login",
	Short: "Sign in to your Laevitas account via OAuth (browser PKCE or --device)",
	Long: `Sign in with your Laevitas account using OAuth 2.0 to authenticate both
market-data REST commands and ` + "`laevitas ask`" + ` with a single login.

By default, opens your browser using Authorization Code + PKCE (S256) on an
ephemeral 127.0.0.1 loopback callback. Pass --device on headless, SSH, or CI
machines to sign in with a short verification code instead.

Tokens are stored per API origin with 0600 permissions in ~/.config/laevitas/
and are never written to config.json or printed to terminal output.`,
	Example: `  laevitas login
  laevitas login --no-browser
  laevitas login --device
  laevitas login --device -o json`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if browser.Enabled {
			if loginDevice {
				return &cmdutil.CLIError{
					CodeStr:    cmdutil.ErrCodeInvalidArgs,
					StatusCode: http.StatusNotImplemented,
					Message:    "Device-code login is unavailable in the browser terminal.",
					Suggestion: "Run `laevitas login` to sign in directly in your browser.",
				}
			}
			if loginNoBrowser {
				return &cmdutil.CLIError{
					CodeStr:    cmdutil.ErrCodeInvalidArgs,
					StatusCode: http.StatusBadRequest,
					Message:    "`--no-browser` is unavailable in the browser terminal.",
					Suggestion: "Run `laevitas login` to sign in directly in your browser.",
				}
			}

			cfg, err := cmdutil.LoadConfig()
			if err != nil {
				return err
			}
			canonical, err := oauth.CanonicalOrigin(cfg.BaseURL)
			if err != nil {
				return &cmdutil.CLIError{
					CodeStr:    cmdutil.ErrCodeInvalidArgs,
					Message:    err.Error(),
					Suggestion: "Verify --base-url / LAEVITAS_API_BASE_URL.",
				}
			}

			negotiatedScope, err := browser.StartOAuthLogin(cmd.Context(), canonical)
			if err != nil {
				return oauthToCLIError(err)
			}
			if strings.TrimSpace(negotiatedScope) == "" {
				negotiatedScope = oauth.BrowserScope
			}

			printer := cmdutil.MustPrinter()
			if printer.Format == output.FormatJSON {
				return writeAuthJSON(cmd.OutOrStdout(), "laevitas login", map[string]any{
					"redirecting": true,
					"origin":      canonical,
					"client_id":   oauth.BrowserClientID,
					"scopes":      oauth.SplitScopes(negotiatedScope),
				})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Redirecting to Laevitas (%s) to sign in...\n", canonical)
			return nil
		}

		if !loginDevice {
			if err := cmdutil.RequireTTY("laevitas login", "Run `laevitas login --device` for headless, SSH, or non-interactive environments."); err != nil {
				return err
			}
		}

		cfg, err := cmdutil.LoadConfig()
		if err != nil {
			return err
		}

		printer := cmdutil.MustPrinter()
		jsonOut := printer.Format == output.FormatJSON

		loginCtx, stopSignals := loginSignalContext(cmd.Context())
		defer stopSignals()

		var tok *oauth.Token
		if loginDevice {
			tok, err = oauth.LoginDevice(loginCtx, oauth.DeviceLoginOptions{
				Origin: cfg.BaseURL,
				OnPrompt: func(prompt oauth.DeviceCodePrompt) {
					writeDevicePrompt(os.Stderr, prompt, jsonOut)
				},
			})
		} else {
			tok, err = oauth.LoginBrowser(loginCtx, oauth.BrowserLoginOptions{
				Origin:    cfg.BaseURL,
				NoBrowser: loginNoBrowser,
				OnAuthorizeURL: func(authURL string) {
					if jsonOut {
						_ = json.NewEncoder(os.Stderr).Encode(map[string]any{
							"event":         "browser_authorization",
							"authorize_url": authURL,
						})
						return
					}
					fmt.Fprintln(os.Stderr)
					if loginNoBrowser {
						fmt.Fprintf(os.Stderr, "  Open this URL in your browser to sign in:\n  %s\n", authURL)
					} else {
						fmt.Fprintf(os.Stderr, "  Opening your browser to sign in...\n  If it does not open automatically, visit:\n  %s\n", authURL)
					}
					fmt.Fprintln(os.Stderr, "  Waiting for callback on 127.0.0.1...")
				},
			})
		}
		if err != nil {
			return oauthToCLIError(err)
		}

		// Reset REPL shared client so subsequent commands pick up the new OAuth session.
		cmdutil.SharedClient = nil

		res := loginResult{
			Authenticated: true,
			AuthMethod:    "oauth",
			Origin:        tok.Origin,
			Email:         tok.Email,
			UserID:        tok.UserID,
			Plan:          tok.Plan,
			Scopes:        oauth.SplitScopes(tok.Scope),
		}
		if !tok.ExpiresAt.IsZero() {
			res.ExpiresAt = tok.ExpiresAt.UTC().Format(time.RFC3339)
		}

		if jsonOut {
			return writeAuthJSON(cmd.OutOrStdout(), "laevitas login", res)
		}

		out := cmd.OutOrStdout()
		fmt.Fprintln(out)
		output.Successf("Signed in to Laevitas")
		if res.Email != "" {
			fmt.Fprintf(out, "  Account:  %s\n", res.Email)
		} else if res.UserID != "" {
			fmt.Fprintf(out, "  User ID:  %s\n", res.UserID)
		}
		if res.Plan != "" {
			fmt.Fprintf(out, "  Plan:     %s\n", res.Plan)
		}
		if len(res.Scopes) > 0 {
			fmt.Fprintf(out, "  Scopes:   %s\n", strings.Join(res.Scopes, ", "))
		}
		fmt.Fprintf(out, "  Origin:   %s\n", res.Origin)
		if res.ExpiresAt != "" {
			fmt.Fprintf(out, "  Expires:  %s\n", res.ExpiresAt)
		}
		return nil
	},
}

func init() {
	loginCmd.Flags().BoolVar(&loginDevice, "device", false, "Use headless device-code flow (recommended for SSH, CI, and non-TTY environments)")
	loginCmd.Flags().BoolVar(&loginNoBrowser, "no-browser", false, "Print the authorization URL instead of launching a browser")
}

func writeDevicePrompt(w io.Writer, prompt oauth.DeviceCodePrompt, jsonOut bool) {
	if jsonOut {
		payload := map[string]any{
			"event":            "device_authorization",
			"verification_uri": prompt.VerificationURI,
			"user_code":        prompt.UserCode,
			"expires_in":       prompt.ExpiresIn,
			"interval":         prompt.Interval,
		}
		if fallback := prompt.APIKeyFallbackURI(); fallback != "" && !strings.EqualFold(prompt.VerificationURI, fallback) {
			payload["api_key_verification_uri"] = fallback
		}
		_ = json.NewEncoder(w).Encode(payload)
		return
	}
	fmt.Fprint(w, prompt.FormatInstructions(output.Bold, output.Reset))
}

func oauthToCLIError(err error) error {
	if err == nil {
		return nil
	}
	var authErr *oauth.AuthError
	if errors.As(err, &authErr) {
		return &cmdutil.CLIError{
			CodeStr:    authErr.Code(),
			StatusCode: authErr.StatusCode,
			Message:    authErr.Message,
			Suggestion: authErr.Suggestion,
		}
	}
	return err
}

func writeAuthJSON(w io.Writer, command string, payload any) error {
	dataBytes, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	metaBytes, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		return err
	}
	var raw bytes.Buffer
	raw.WriteString(`{"success":true,"data":`)
	raw.Write(dataBytes)
	raw.WriteString(`,"meta":`)
	raw.Write(metaBytes)
	raw.WriteByte('}')

	var indented bytes.Buffer
	if err := json.Indent(&indented, raw.Bytes(), "", "  "); err != nil {
		indented.Reset()
		indented.Write(raw.Bytes())
	}
	indented.WriteByte('\n')
	_, err = w.Write(indented.Bytes())
	return err
}
