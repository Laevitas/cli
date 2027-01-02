package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/laevitas/cli/internal/agentclient"
	"github.com/laevitas/cli/internal/api"
	"github.com/laevitas/cli/internal/browser"
	"github.com/laevitas/cli/internal/cmdutil"
	"github.com/laevitas/cli/internal/config"
	"github.com/laevitas/cli/internal/oauth"
	"github.com/laevitas/cli/internal/output"
	"github.com/laevitas/cli/internal/termtext"
)

const creditsPage = appOrigin + "/profile/subscription/credits"

// accountCredits has the names the website's backend and the API both use.
type accountCredits struct {
	Enabled         *bool `json:"enabled,omitempty"`
	MonthlyIncluded *struct {
		Remaining int64     `json:"remaining"`
		RenewsAt  time.Time `json:"renews_at"`
	} `json:"monthly_included"`
	FreeStarterBalance int64 `json:"free_starter_balance"`
	BoughtBalance      int64 `json:"bought_balance"`
	APICreditsEnabled  *bool `json:"api_credits_enabled,omitempty"` // nil: not offered yet
}

// lines are the same sentences as on the website and in the API's documentation.
func (c accountCredits) lines() []string {
	if c.Enabled != nil && !*c.Enabled {
		return []string{"Credits are not in use on this account yet."}
	}
	var lines []string
	if c.MonthlyIncluded != nil {
		lines = append(lines, fmt.Sprintf("Monthly credits: %s (assistant only, until %s)",
			thousands(c.MonthlyIncluded.Remaining), c.MonthlyIncluded.RenewsAt.UTC().Format("2 January")))
	}
	if c.FreeStarterBalance > 0 {
		lines = append(lines, fmt.Sprintf("Free starter credits: %s (assistant only)", thousands(c.FreeStarterBalance)))
	}
	lines = append(lines, fmt.Sprintf("Bought credits: %s (assistant and API)", thousands(c.BoughtBalance)))
	if c.APICreditsEnabled != nil {
		if *c.APICreditsEnabled {
			lines = append(lines, "API requests use bought credits: on")
		} else {
			lines = append(lines, "API requests use bought credits: off", "Turn it on at "+creditsPage)
		}
	}
	return lines
}

func thousands(n int64) string {
	digits := strconv.FormatInt(n, 10)
	for i := len(digits) - 3; i > 0 && digits[i-1] != '-'; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits
}

type walletCredits struct {
	CreditsRemaining string `json:"credits_remaining"`
}

type creditsReport struct {
	AccountOf string          `json:"account_of,omitempty"` // whose credits Account shows
	Account   *accountCredits `json:"account,omitempty"`
	Wallet    *walletCredits  `json:"wallet,omitempty"`
	Note      string          `json:"note,omitempty"` // why Account is missing beside a wallet
}

var creditsFlags struct{ BackendURL string }

// CreditsCmd is `laevitas credits`: one place for the credits of an account and of a wallet.
var CreditsCmd = &cobra.Command{
	Use:   "credits",
	Short: "Show your credits and what they pay for",
	Long: `Show the credits of the account you are signed in to, or of your API key, and
those of your wallet if you use one. It costs nothing.

Monthly and free starter credits pay for the assistant only. Bought credits pay
for the assistant and for API requests.`,
	Example: "  laevitas credits\n  laevitas credits -o json",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		report, err := loadCredits(cmd.Context(), Options{BackendURL: creditsFlags.BackendURL})
		if err != nil {
			return err
		}
		if cmdutil.MustPrinter().Format == output.FormatJSON {
			return writeJSON(cmd.OutOrStdout(), "laevitas credits", report)
		}
		report.print(cmd.OutOrStdout())
		return nil
	},
}

func init() {
	CreditsCmd.Flags().StringVar(&creditsFlags.BackendURL, "backend-url", "", "Override backend URL (default https://be.laevitas.ch or LAEVITAS_BACKEND_URL)")
}

func (r *creditsReport) print(out io.Writer) {
	if r.Account != nil {
		fmt.Fprintf(out, "%s\n  %s\n", r.AccountOf, strings.Join(r.Account.lines(), "\n  "))
	}
	if r.Wallet != nil {
		fmt.Fprintf(out, "Your wallet\n  Credits: %s\n", r.Wallet.CreditsRemaining)
	}
	if r.Note != "" {
		fmt.Fprintln(out, r.Note)
	}
}

func loadCredits(ctx context.Context, opts Options) (*creditsReport, error) {
	cfg, err := cmdutil.LoadConfig()
	if err != nil {
		return nil, err
	}
	report := &creditsReport{}
	accountErr := report.loadAccount(ctx, cfg, opts)

	_, walletInBrowser := browser.Current(cfg.BaseURL)
	if cfg.WalletKey == "" && !walletInBrowser {
		return report, accountErr
	}
	client, err := agentclient.New(cfg)
	if err != nil {
		return nil, err
	}
	balance, err := client.Balance(ctx)
	if err != nil {
		return nil, err
	}
	report.Wallet = &walletCredits{CreditsRemaining: termtext.Line(fmt.Sprint(balance["creditsRemaining"]))}
	// Somebody who uses only a wallet has no account to sign in to.
	var refused *cmdutil.CLIError
	if accountErr != nil && !(errors.As(accountErr, &refused) && refused.Code() == cmdutil.ErrCodeAskAuthRequired) {
		report.Note = "Your account: " + accountErr.Error()
	}
	return report, nil
}

// loadAccount asks the website's backend when signed in, and the API for an API key or
// a sign-in without the assistant.
func (r *creditsReport) loadAccount(ctx context.Context, cfg *config.Config, opts Options) error {
	client, err := connect(ctx, opts)
	if err == nil {
		if r.Account, err = client.credits(ctx); err == nil {
			r.AccountOf = "The account you are signed in to"
			if token, tokenErr := oauth.LoadToken(cfg.BaseURL); tokenErr == nil && client.auth.fromOAuth && token.Email != "" {
				r.AccountOf = "Your account " + termtext.Line(token.Email)
			}
			return nil
		}
	}
	if cfg.InternalToken != "" || (cfg.APIKey == "" && !oauth.HasToken(cfg.BaseURL)) {
		return err
	}
	withoutWallet := *cfg
	withoutWallet.WalletKey = "" // looking at credits must never pay for anything
	var account accountCredits
	if apiErr := api.NewClient(&withoutWallet).GetJSON("/api/v1/account/credits", nil, &account); apiErr != nil {
		var refused *api.APIError
		if errors.As(apiErr, &refused) && refused.StatusCode == http.StatusNotFound {
			return &cmdutil.CLIError{
				CodeStr:    api.ErrCodeNotFound,
				StatusCode: http.StatusNotFound,
				Message:    "Your credits cannot be shown here yet.",
				Suggestion: "See them at " + creditsPage,
			}
		}
		return apiErr
	}
	r.Account, r.AccountOf = &account, "The account you are signed in to"
	if cfg.APIKey != "" {
		r.AccountOf = "The account of your API key"
	}
	return nil
}

func (c *askClient) credits(ctx context.Context) (*accountCredits, error) {
	var account accountCredits
	if err := c.getJSON(ctx, "/assistant/credits", &account); err != nil {
		return nil, err
	}
	return &account, nil
}

// answerCost reads what an answer took from the credits, or nil when that is not known.
func (c *askClient) answerCost(ctx context.Context, runID string) *int64 {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for {
		var cost struct {
			Credits *int64 `json:"credits"`
			Settled bool   `json:"settled"`
		}
		if err := c.getJSON(ctx, "/assistant/runs/"+url.PathEscape(runID)+"/credits", &cost); err != nil || cost.Credits == nil {
			return nil
		}
		if cost.Settled {
			return cost.Credits
		}
		select { // the last charge is still being written
		case <-time.After(500 * time.Millisecond):
		case <-ctx.Done():
			return nil
		}
	}
}

func (c *askClient) getJSON(ctx context.Context, path string, target any) error {
	resp, err := c.doRequest(ctx, http.MethodGet, path, nil, jsonBody)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode == http.StatusNotFound {
		return askUnavailableError(http.StatusNotFound)
	}
	if resp.StatusCode >= 400 {
		return mapHTTPError(resp.StatusCode, body, resp.Header.Get("WWW-Authenticate"))
	}
	if err == nil {
		err = json.Unmarshal(body, target)
	}
	if err != nil {
		return &cmdutil.CLIError{CodeStr: cmdutil.ErrCodeAskStreamError, Message: "The assistant's server sent something that could not be read."}
	}
	return nil
}
