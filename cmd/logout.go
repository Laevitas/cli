package cmd

import (
	"net/http"

	"github.com/spf13/cobra"

	"github.com/laevitas/cli/internal/browser"
	"github.com/laevitas/cli/internal/cmdutil"
	"github.com/laevitas/cli/internal/oauth"
	"github.com/laevitas/cli/internal/output"
)

type logoutResult struct {
	LoggedOut     bool   `json:"logged_out"`
	Origin        string `json:"origin"`
	RemoteRevoked bool   `json:"remote_revoked"`
	Warning       string `json:"warning,omitempty"`
}

var logoutCmd = &cobra.Command{
	Use:   "logout",
	Short: "Revoke your OAuth session and remove stored local tokens",
	Long: `Revoke the stored OAuth access and refresh tokens for the active API
origin via POST /oauth/revoke and remove the local 0600 OAuth token file from
~/.config/laevitas/. If remote revocation fails, the local file is still deleted
and a warning is reported.`,
	Example: `  laevitas logout
  laevitas logout -o json`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if browser.Enabled {
			return &cmdutil.CLIError{
				CodeStr:    cmdutil.ErrCodeInvalidArgs,
				StatusCode: http.StatusNotImplemented,
				Message:    "OAuth logout is unavailable in the browser runtime.",
				Suggestion: "Use `laevitas agent logout` in the browser terminal.",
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

		revRes, err := oauth.RevokeAndClear(cmd.Context(), canonical, nil)
		if err != nil {
			return oauthToCLIError(err)
		}

		cmdutil.SharedClient = nil

		res := logoutResult{
			LoggedOut:     true,
			Origin:        canonical,
			RemoteRevoked: revRes == nil || revRes.RemoteRevoked,
		}
		if revRes != nil {
			res.Warning = revRes.Warning
		}

		printer := cmdutil.MustPrinter()
		if printer.Format == output.FormatJSON {
			return writeAuthJSON(cmd.OutOrStdout(), "laevitas logout", res)
		}

		output.Successf("Signed out and cleared local OAuth session for %s", canonical)
		if !res.RemoteRevoked && res.Warning != "" {
			output.Warnf("%s", res.Warning)
		}
		return nil
	},
}
