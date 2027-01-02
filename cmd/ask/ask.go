package ask

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/laevitas/cli/internal/browser"
	"github.com/laevitas/cli/internal/cmdutil"
	"github.com/laevitas/cli/internal/config"
	"github.com/laevitas/cli/internal/oauth"
	"github.com/laevitas/cli/internal/output"
	"github.com/laevitas/cli/internal/termtext"
	"github.com/laevitas/cli/internal/version"
)

// DefaultBackendURL is the production Laevitas backend origin serving /assistant/*.
const DefaultBackendURL = "https://be.laevitas.ch"

const (
	sessionFileName  = "session.json"
	askStateFileName = "ask-session.json"
)

// AskStep records a single sanitized agent tool step observed during a run.
type AskStep struct {
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
	Status string `json:"status"`
}

// AskResult is the structured payload emitted in `-o json` mode for `laevitas ask`.
type AskResult struct {
	SessionID  string    `json:"session_id"`
	RunID      string    `json:"run_id"`
	AgentID    string    `json:"agent_id"`
	Answer     string    `json:"answer"`
	Steps      []AskStep `json:"steps"`
	PanelLinks []string  `json:"panel_links"`
	Status     string    `json:"status"`
	// Approvals wait for the user's yes or no. Nothing of them is done yet.
	Approvals []Approval `json:"approvals,omitempty"`
	// CreditsUsed is missing when the server does not tell.
	CreditsUsed *int64 `json:"credits_used,omitempty"`
}

// Options controls a single `laevitas ask` execution.
type Options struct {
	Question    string
	AgentID     string
	SessionID   string
	FollowUp    bool
	BackendURL  string
	OAuthOrigin string
	JSONOutput  bool
	Width       int             // of the terminal; 0 prints the answer's Markdown as it is
	Live        bool            // ErrOut is a terminal that can show the running time
	Stop        <-chan struct{} // closed when the user wants the answer stopped
	// Confirm asks the person at the keyboard. nil: nobody is there, so nothing is approved.
	Confirm    func(prompt string) (string, error)
	HTTPClient *http.Client
	Out        io.Writer
	ErrOut     io.Writer
}

type storedSession struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitempty"`
}

type askLocalState struct {
	LastSessionID string    `json:"last_session_id"`
	AgentID       string    `json:"agent_id,omitempty"`
	BackendURL    string    `json:"backend_url,omitempty"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`
}

var askFlags struct {
	AgentID    string
	SessionID  string
	FollowUp   bool
	BackendURL string
}

// Cmd is the top-level `laevitas ask` command.
var Cmd = &cobra.Command{
	Use:   `ask "<question>"`,
	Short: "Ask your Laevitas AI analyst a market question",
	Long: `Send a natural-language question to your Laevitas AI assistant via the
Laevitas backend. You see each step and the time that has passed while it works,
then the checked answer. Ctrl+C stops the answer, also on the server, so that it
uses no more credits.

Authentication uses your unified Laevitas OAuth login (` + "`laevitas login`" + ` or
` + "`laevitas login --device`" + `) with automatic token refresh, falling back to
LAEVITAS_ACCESS_TOKEN or legacy ~/.config/laevitas/session.json. API keys and
internal service tokens are never used by this command.

When the agent wants to create or change an alert or automation, it asks you first.
Without a terminal or with -o json nothing is approved: the request is returned
with how to answer it.

Use --follow-up to continue your most recent CLI conversation, or --session to
target a specific conversation ID. Pass -o json for a structured envelope.`,
	Example: `  laevitas ask "What is BTC 30d ATM IV vs realized vol on Deribit?"
  laevitas ask "Break down the largest ETH block trades this week" --follow-up
  laevitas ask "Where is BTC gamma flip right now?" -o json
  laevitas ask "Compare Deribit and Binance perp carry" --agent <agent_id>`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		question := strings.TrimSpace(strings.Join(args, " "))
		if question == "" {
			return &cmdutil.CLIError{
				CodeStr:    cmdutil.ErrCodeInvalidArgs,
				Message:    "question must not be empty",
				Suggestion: `laevitas ask "What is BTC perp funding right now?"`,
			}
		}

		backendURL := resolveBackendURL(askFlags.BackendURL)
		printer := cmdutil.MustPrinter()
		stop, release := StopOnInterrupt()
		release = sync.OnceFunc(release)
		defer release()
		var confirm func(string) (string, error)
		if printer.Format != output.FormatJSON && cmdutil.RequireTTY("approvals", "") == nil {
			typed := keyboard(cmd.OutOrStdout())
			confirm = func(prompt string) (string, error) {
				release() // here Ctrl+C leaves; the request goes on waiting
				return typed(prompt)
			}
		}

		res, err := Run(cmd.Context(), Options{
			Question:   question,
			AgentID:    askFlags.AgentID,
			SessionID:  askFlags.SessionID,
			FollowUp:   askFlags.FollowUp,
			BackendURL: backendURL,
			JSONOutput: printer.Format == output.FormatJSON,
			Width:      output.TerminalWidth(),
			Live:       printer.Format != output.FormatJSON && term.IsTerminal(int(os.Stderr.Fd())),
			Stop:       stop,
			Confirm:    confirm,
			Out:        cmd.OutOrStdout(),
			ErrOut:     cmd.ErrOrStderr(),
		})
		if err != nil {
			return err
		}

		if res.Status == statusStopped {
			return &cmdutil.CLIError{
				CodeStr:    cmdutil.ErrCodeAskStopped,
				Message:    "The answer was stopped.",
				Suggestion: "Ask again in the same chat with --follow-up.",
			}
		}
		if printer.Format == output.FormatJSON {
			return writeAskJSON(cmd.OutOrStdout(), res)
		}
		return nil
	},
}

func init() {
	Cmd.Flags().StringVar(&askFlags.AgentID, "agent", "", "Assistant agent ID to use (defaults to your default agent)")
	Cmd.Flags().StringVar(&askFlags.SessionID, "session", "", "Existing conversation session ID to continue")
	Cmd.Flags().BoolVar(&askFlags.FollowUp, "follow-up", false, "Continue the most recent CLI session")
	Cmd.Flags().StringVar(&askFlags.BackendURL, "backend-url", "", "Override backend URL (default https://be.laevitas.ch or LAEVITAS_BACKEND_URL)")
}

func resolveBackendURL(flagVal string) string {
	if v := strings.TrimSpace(flagVal); v != "" {
		return strings.TrimRight(v, "/")
	}
	if v := strings.TrimSpace(os.Getenv("LAEVITAS_BACKEND_URL")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return DefaultBackendURL
}

func validateBackendURL(raw string) (string, error) {
	cleaned := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(cleaned)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeInvalidArgs,
			Message:    fmt.Sprintf("invalid backend URL %q", raw),
			Suggestion: "Use an HTTPS backend URL such as https://be.laevitas.ch (or http://localhost for local development).",
		}
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	isLoopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopback) {
		return "", &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeInvalidArgs,
			Message:    fmt.Sprintf("refusing non-HTTPS backend URL %q (credentials require HTTPS except on localhost/127.0.0.1/::1)", raw),
			Suggestion: "Use an https:// URL for --backend-url / LAEVITAS_BACKEND_URL.",
		}
	}
	return cleaned, nil
}

// connect finds the backend and the sign-in to use with it.
func connect(ctx context.Context, opts Options) (*askClient, error) {
	backendURL, err := validateBackendURL(resolveBackendURL(opts.BackendURL))
	if err != nil {
		return nil, err
	}
	if browser.Enabled {
		if pinned := strings.TrimRight(strings.TrimSpace(os.Getenv("LAEVITAS_BACKEND_URL")), "/"); pinned != "" && !strings.EqualFold(backendURL, pinned) {
			return nil, &cmdutil.CLIError{
				CodeStr:    cmdutil.ErrCodeAskAuthRequired,
				StatusCode: http.StatusForbidden,
				Message:    fmt.Sprintf("Refused backend URL %s; this browser terminal is pinned to %s.", backendURL, pinned),
				Suggestion: "Omit --backend-url in the browser terminal.",
			}
		}
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{
			// No limit for the whole answer: turn.read ends a stream that falls silent,
			// and doRequest limits everything that is not a stream.
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		}
	}

	oauthOrigin := resolveOAuthOrigin(opts.OAuthOrigin, backendURL)
	auth, err := resolveAccessToken(ctx, httpClient, oauthOrigin, backendURL)
	if err != nil {
		return nil, err
	}

	return &askClient{
		backendURL: backendURL,
		httpClient: httpClient,
		auth:       auth,
	}, nil
}

// Run executes the `laevitas ask` workflow end-to-end.
func Run(ctx context.Context, opts Options) (*AskResult, error) {
	if strings.TrimSpace(opts.Question) == "" {
		return nil, &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeInvalidArgs,
			Message:    "question must not be empty",
			Suggestion: `laevitas ask "What is BTC perp funding right now?"`,
		}
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.ErrOut == nil {
		opts.ErrOut = os.Stderr
	}
	c, err := connect(ctx, opts)
	if err != nil {
		return nil, err
	}

	sessionID := strings.TrimSpace(opts.SessionID)
	agentID := strings.TrimSpace(opts.AgentID)

	// 1. Follow-up session resolution
	if sessionID == "" && opts.FollowUp {
		if st, ok := loadAskState(c.backendURL); ok && st.LastSessionID != "" {
			if agentID == "" || st.AgentID == "" || st.AgentID == agentID {
				sessionID = st.LastSessionID
				if agentID == "" {
					agentID = st.AgentID
				}
			}
		}
		if sessionID == "" {
			latestID, latestAgent, err := c.fetchLatestSession(ctx)
			if err != nil {
				var cliErr *cmdutil.CLIError
				if errors.As(err, &cliErr) && cliErr.Code() == cmdutil.ErrCodeAskUnavailable {
					return nil, cliErr
				}
			} else if latestID != "" {
				sessionID = latestID
				if agentID == "" {
					agentID = latestAgent
				}
			}
		}
	}

	// 2. Create a new session if none resolved
	if sessionID == "" {
		explicitAgent := agentID != ""
		if agentID == "" {
			resolvedAgent, err := c.resolveDefaultAgent(ctx)
			if err != nil {
				return nil, err
			}
			agentID = resolvedAgent
		}
		createdID, err := c.createSession(ctx, agentID, explicitAgent)
		if err != nil {
			return nil, err
		}
		sessionID = createdID
	}

	// 3. Send message and stream SSE events
	res, err := c.sendMessageAndStream(ctx, sessionID, agentID, opts)
	if err != nil {
		return nil, err
	}

	// Persist session state only after the message run succeeds so failed
	// auth/plan/network attempts never overwrite a working saved session.
	c.remember(res)
	return res, nil
}

// ─── Auth (user login only — never API key or internal token) ───────────────

type userAuth struct {
	accessToken  string
	refreshToken string
	fromEnv      bool
	fromOAuth    bool
	scope        string // what the sign-in may do, "" when not known
	oauthOrigin  string
	refreshed    bool
}

func isLoopbackHostname(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

func resolveOAuthOrigin(explicit, backendURL string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return strings.TrimRight(v, "/")
	}
	if v := strings.TrimSpace(cmdutil.BaseURL); v != "" {
		return strings.TrimRight(v, "/")
	}
	if v := strings.TrimSpace(os.Getenv("LAEVITAS_API_BASE_URL")); v != "" {
		return strings.TrimRight(v, "/")
	}
	if v := strings.TrimSpace(os.Getenv("LAEVITAS_BASE_URL")); v != "" {
		return strings.TrimRight(v, "/")
	}
	// When base URL was not explicitly overridden, derive the matching OAuth origin
	// from the target backend host so dev/prod environments never cross-pollinate.
	if bu, err := url.Parse(strings.TrimSpace(backendURL)); err == nil && bu.Host != "" {
		switch strings.ToLower(strings.TrimSuffix(bu.Hostname(), ".")) {
		case "be.devitas.ch":
			return "https://apiv2.devitas.ch"
		case "be.laevitas.ch":
			return "https://apiv2.laevitas.ch"
		}
	}
	if cfg, err := cmdutil.LoadConfig(); err == nil && cfg != nil && strings.TrimSpace(cfg.BaseURL) != "" {
		return strings.TrimRight(cfg.BaseURL, "/")
	}
	return config.DefaultBaseURL
}

// validateAskOAuthTarget refuses sending an OAuth token issued by oauthOrigin
// to an incompatible or unallowlisted backendURL (preventing cross-environment
// or arbitrary-host token leakage).
func validateAskOAuthTarget(oauthOrigin, backendURL string) error {
	canonicalOAuth, err := oauth.CanonicalOrigin(oauthOrigin)
	if err != nil {
		return &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeAskAuthRequired,
			StatusCode: http.StatusForbidden,
			Message:    fmt.Sprintf("Invalid OAuth origin %q for laevitas ask.", oauthOrigin),
			Suggestion: "Verify --base-url / LAEVITAS_API_BASE_URL.",
		}
	}
	ou, err := url.Parse(canonicalOAuth)
	if err != nil {
		return err
	}
	bu, err := url.Parse(strings.TrimSpace(backendURL))
	if err != nil || bu.Host == "" {
		return &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeInvalidArgs,
			Message:    fmt.Sprintf("invalid backend URL %q", backendURL),
			Suggestion: "Use an HTTPS backend URL such as https://be.laevitas.ch.",
		}
	}
	oauthHost := strings.ToLower(strings.TrimSuffix(ou.Hostname(), "."))
	backendHost := strings.ToLower(strings.TrimSuffix(bu.Hostname(), "."))

	allowed := false
	switch {
	case oauthHost == "apiv2.laevitas.ch":
		allowed = backendHost == "be.laevitas.ch"
	case oauthHost == "apiv2.devitas.ch":
		allowed = backendHost == "be.devitas.ch"
	case isLoopbackHostname(oauthHost):
		allowed = isLoopbackHostname(backendHost)
	default:
		allowed = backendHost == oauthHost
	}

	if !allowed {
		return &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeAskAuthRequired,
			StatusCode: http.StatusForbidden,
			Message:    fmt.Sprintf("Refused to send OAuth token for %s to incompatible backend %s (environment mismatch).", canonicalOAuth, backendURL),
			Suggestion: "Match --base-url and --backend-url to the same environment (e.g. apiv2.laevitas.ch with be.laevitas.ch, or apiv2.devitas.ch with be.devitas.ch), or pass LAEVITAS_ACCESS_TOKEN explicitly.",
		}
	}
	return nil
}

func resolveAccessToken(ctx context.Context, httpClient *http.Client, oauthOrigin, backendURL string) (*userAuth, error) {
	// 0. Fail closed when LAEVITAS_INTERNAL_TOKEN is set: internal service tokens
	// can never invoke `laevitas ask` or piggyback on a local user's OAuth file.
	if !browser.Enabled && strings.TrimSpace(os.Getenv("LAEVITAS_INTERNAL_TOKEN")) != "" {
		return nil, &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeAskAuthRequired,
			StatusCode: http.StatusForbidden,
			Message:    "`laevitas ask` cannot run with LAEVITAS_INTERNAL_TOKEN; internal service tokens cannot access personal assistant sessions or local OAuth credentials.",
			Suggestion: "Unset LAEVITAS_INTERNAL_TOKEN and sign in with `laevitas login` (or `laevitas login --device`).",
		}
	}

	// 1. Explicit LAEVITAS_ACCESS_TOKEN environment override always takes precedence.
	if tok := strings.TrimSpace(os.Getenv("LAEVITAS_ACCESS_TOKEN")); tok != "" {
		return &userAuth{accessToken: tok, fromEnv: true}, nil
	}

	// 2. Unified OAuth session (matching the active API v2 origin, auto-refreshed via /oauth/token).
	var oauthErr error
	if strings.TrimSpace(oauthOrigin) != "" && oauth.HasToken(oauthOrigin) {
		if targetErr := validateAskOAuthTarget(oauthOrigin, backendURL); targetErr != nil {
			return nil, targetErr
		}
		tok, err := oauth.RefreshAccessToken(ctx, oauthOrigin, httpClient, false)
		if err == nil && tok != nil && strings.TrimSpace(tok.AccessToken) != "" {
			if strings.TrimSpace(tok.Scope) != "" && !oauth.HasScope(tok.Scope, "ask") {
				return nil, missingAskScopeError(ctx, oauthOrigin, httpClient)
			}
			return &userAuth{
				accessToken:  tok.AccessToken,
				refreshToken: tok.RefreshToken,
				fromOAuth:    true,
				scope:        tok.Scope,
				oauthOrigin:  tok.Origin,
			}, nil
		}
		oauthErr = err
	}

	if browser.Enabled {
		if oauthErr != nil {
			return nil, askAuthRequiredError(fmt.Sprintf("OAuth session expired or invalid: %s", oauthErr))
		}
		return nil, askAuthRequiredError("No Laevitas account login found. Run `laevitas login` to sign in.")
	}

	// 3. Legacy ~/.config/laevitas/session.json fallback.
	sess, err := readStoredSession()
	if err != nil {
		if oauthErr != nil {
			return nil, askAuthRequiredError(fmt.Sprintf("OAuth session expired or invalid: %s", oauthErr))
		}
		return nil, askAuthRequiredError("No Laevitas account login found.")
	}

	needsRefresh := sess.AccessToken == "" || (!sess.ExpiresAt.IsZero() && time.Until(sess.ExpiresAt) <= 30*time.Second)
	if needsRefresh {
		if sess.RefreshToken == "" {
			return nil, askAuthRequiredError("Stored Laevitas session expired and has no refresh token.")
		}
		updated, err := refreshSession(ctx, httpClient, backendURL, sess.RefreshToken)
		if err != nil {
			return nil, askAuthRequiredError(fmt.Sprintf("Failed to refresh Laevitas session: %s", err))
		}
		return &userAuth{
			accessToken:  updated.AccessToken,
			refreshToken: updated.RefreshToken,
			refreshed:    true,
		}, nil
	}

	return &userAuth{
		accessToken:  sess.AccessToken,
		refreshToken: sess.RefreshToken,
	}, nil
}

const askUnavailableMessage = "The assistant isn't available on this account yet."

func askUnavailableError(status int) *cmdutil.CLIError {
	if status <= 0 {
		status = http.StatusForbidden
	}
	return &cmdutil.CLIError{
		CodeStr:    cmdutil.ErrCodeAskUnavailable,
		StatusCode: status,
		Message:    askUnavailableMessage,
	}
}

// missingAskScopeError explains a sign-in without the assistant: either the login
// server does not offer it yet, or the sign-in is older than the offer.
func missingAskScopeError(ctx context.Context, oauthOrigin string, httpClient *http.Client) *cmdutil.CLIError {
	err := askUnavailableError(http.StatusForbidden)
	err.Message = "The assistant is not available in the command line tool yet."
	err.Suggestion = "Use it in the app: " + appOrigin
	if offersScope(ctx, oauthOrigin, httpClient, "ask") {
		err.Message = "Your sign-in does not include the assistant yet."
		err.Suggestion = "Sign in again with `laevitas login`."
	}
	return err
}

func offersScope(ctx context.Context, oauthOrigin string, httpClient *http.Client, scope string) bool {
	meta, _ := oauth.Discover(ctx, oauthOrigin, httpClient)
	return meta != nil && slices.Contains(meta.ScopesSupported, scope)
}

func askAuthRequiredError(msg string) *cmdutil.CLIError {
	return &cmdutil.CLIError{
		CodeStr:    cmdutil.ErrCodeAskAuthRequired,
		StatusCode: http.StatusUnauthorized,
		Message:    msg,
		Suggestion: "Run `laevitas login` (or `laevitas login --device` for headless machines) to sign in with your Laevitas account.",
	}
}

func readStoredSession() (*storedSession, error) {
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, sessionFileName))
	if err != nil {
		return nil, err
	}
	var flexible struct {
		AccessToken       string `json:"access_token"`
		AccessTokenCamel  string `json:"accessToken"`
		RefreshToken      string `json:"refresh_token"`
		RefreshTokenCamel string `json:"refreshToken"`
		ExpiresAt         string `json:"expires_at"`
		ExpiresAtCamel    string `json:"expiresAt"`
	}
	if err := json.Unmarshal(raw, &flexible); err != nil {
		return nil, err
	}
	s := &storedSession{
		AccessToken:  firstNonEmpty(flexible.AccessToken, flexible.AccessTokenCamel),
		RefreshToken: firstNonEmpty(flexible.RefreshToken, flexible.RefreshTokenCamel),
	}
	if expStr := firstNonEmpty(flexible.ExpiresAt, flexible.ExpiresAtCamel); expStr != "" {
		if t, parseErr := time.Parse(time.RFC3339Nano, expStr); parseErr == nil {
			s.ExpiresAt = t
		} else if t, parseErr := time.Parse(time.RFC3339, expStr); parseErr == nil {
			s.ExpiresAt = t
		}
	}
	if s.AccessToken == "" && s.RefreshToken == "" {
		return nil, fmt.Errorf("empty session")
	}
	return s, nil
}

func writeStoredSession(s *storedSession) error {
	if browser.Enabled || s == nil {
		return nil
	}
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return config.WritePrivateFile(filepath.Join(dir, sessionFileName), data)
}

func refreshSession(ctx context.Context, httpClient *http.Client, backendURL, refreshToken string) (*storedSession, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	payload, _ := json.Marshal(map[string]string{"refresh_token": refreshToken})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, backendURL+"/auth/refresh", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("laevitas-cli/%s (+https://github.com/laevitas/cli)", version.Version))

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		AccessToken       string `json:"access_token"`
		AccessTokenCamel  string `json:"accessToken"`
		RefreshToken      string `json:"refresh_token"`
		RefreshTokenCamel string `json:"refreshToken"`
		ExpiresAt         string `json:"expires_at"`
		ExpiresAtCamel    string `json:"expiresAt"`
		ExpiresIn         int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	tok := firstNonEmpty(parsed.AccessToken, parsed.AccessTokenCamel)
	if tok == "" {
		return nil, fmt.Errorf("missing access_token in refresh response")
	}
	newRefresh := firstNonEmpty(parsed.RefreshToken, parsed.RefreshTokenCamel, refreshToken)
	updated := &storedSession{
		AccessToken:  tok,
		RefreshToken: newRefresh,
	}
	if expStr := firstNonEmpty(parsed.ExpiresAt, parsed.ExpiresAtCamel); expStr != "" {
		if t, parseErr := time.Parse(time.RFC3339Nano, expStr); parseErr == nil {
			updated.ExpiresAt = t
		} else if t, parseErr := time.Parse(time.RFC3339, expStr); parseErr == nil {
			updated.ExpiresAt = t
		}
	} else if parsed.ExpiresIn > 0 {
		updated.ExpiresAt = time.Now().UTC().Add(time.Duration(parsed.ExpiresIn) * time.Second)
	}
	_ = writeStoredSession(updated)
	return updated, nil
}

func loadAskState(backendURL string) (askLocalState, bool) {
	if browser.Enabled {
		return askLocalState{}, false
	}
	dir, err := config.Dir()
	if err != nil {
		return askLocalState{}, false
	}
	raw, err := os.ReadFile(filepath.Join(dir, askStateFileName))
	if err != nil {
		return askLocalState{}, false
	}
	var st askLocalState
	if err := json.Unmarshal(raw, &st); err != nil || st.LastSessionID == "" {
		return askLocalState{}, false
	}
	if st.BackendURL != "" && !strings.EqualFold(strings.TrimRight(st.BackendURL, "/"), strings.TrimRight(backendURL, "/")) {
		return askLocalState{}, false
	}
	return st, true
}

// remember makes the chat of res the one that --follow-up continues.
func (c *askClient) remember(res *AskResult) {
	saveAskState(askLocalState{
		LastSessionID: res.SessionID,
		AgentID:       res.AgentID,
		BackendURL:    c.backendURL,
		UpdatedAt:     time.Now().UTC(),
	})
}

func saveAskState(st askLocalState) {
	if browser.Enabled || st.LastSessionID == "" {
		return
	}
	dir, err := config.Dir()
	if err != nil {
		return
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	_ = config.WritePrivateFile(filepath.Join(dir, askStateFileName), data)
}

// ─── Backend client ─────────────────────────────────────────────────────────

// What a request accepts.
const (
	jsonBody    = "application/json"
	eventStream = "text/event-stream, application/json"
)

const requestTimeout = time.Minute

// limitedBody ends the time limit of its request once it has been read.
type limitedBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b limitedBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}

type askClient struct {
	backendURL string
	httpClient *http.Client
	auth       *userAuth
}

func (c *askClient) doRequest(ctx context.Context, method, path string, body any, accept string) (*http.Response, error) {
	if accept != jsonBody {
		return c.send(ctx, method, path, body, accept)
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	resp, err := c.send(ctx, method, path, body, accept)
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = limitedBody{resp.Body, cancel}
	return resp, nil
}

func (c *askClient) send(ctx context.Context, method, path string, body any, accept string) (*http.Response, error) {
	var encoded []byte
	if body != nil {
		var err error
		encoded, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}

	makeReq := func(token string) (*http.Request, error) {
		var reader io.Reader
		if encoded != nil {
			reader = bytes.NewReader(encoded)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.backendURL+path, reader)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", accept)
		if encoded != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("User-Agent", fmt.Sprintf("laevitas-cli/%s (+https://github.com/laevitas/cli)", version.Version))
		return req, nil
	}

	req, err := makeReq(c.auth.accessToken)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeAskStreamError,
			Message:    fmt.Sprintf("Cannot reach Laevitas assistant backend at %s: %s", c.backendURL, err),
			Suggestion: "Check network connectivity or override --backend-url / LAEVITAS_BACKEND_URL.",
		}
	}

	if resp.StatusCode == http.StatusUnauthorized && c.auth.fromOAuth && !c.auth.refreshed {
		resp.Body.Close()
		updated, refErr := oauth.RefreshAccessToken(ctx, c.auth.oauthOrigin, c.httpClient, true)
		if refErr != nil {
			return nil, askAuthRequiredError("OAuth session expired and automatic refresh failed.")
		}
		if strings.TrimSpace(updated.Scope) != "" && !oauth.HasScope(updated.Scope, "ask") {
			return nil, askUnavailableError(http.StatusForbidden)
		}
		c.auth.accessToken = updated.AccessToken
		c.auth.refreshToken = updated.RefreshToken
		c.auth.refreshed = true

		retryReq, err := makeReq(c.auth.accessToken)
		if err != nil {
			return nil, err
		}
		resp, err = c.httpClient.Do(retryReq)
		if err != nil {
			return nil, &cmdutil.CLIError{
				CodeStr:    cmdutil.ErrCodeAskStreamError,
				Message:    fmt.Sprintf("Retry request to %s failed: %s", c.backendURL, err),
				Suggestion: "Check network connectivity and retry.",
			}
		}
	} else if resp.StatusCode == http.StatusUnauthorized && !c.auth.fromEnv && !c.auth.fromOAuth && !c.auth.refreshed && c.auth.refreshToken != "" {
		resp.Body.Close()
		updated, refErr := refreshSession(ctx, c.httpClient, c.backendURL, c.auth.refreshToken)
		if refErr != nil {
			return nil, askAuthRequiredError("Session expired and automatic refresh failed.")
		}
		c.auth.accessToken = updated.AccessToken
		c.auth.refreshToken = updated.RefreshToken
		c.auth.refreshed = true

		retryReq, err := makeReq(c.auth.accessToken)
		if err != nil {
			return nil, err
		}
		resp, err = c.httpClient.Do(retryReq)
		if err != nil {
			return nil, &cmdutil.CLIError{
				CodeStr:    cmdutil.ErrCodeAskStreamError,
				Message:    fmt.Sprintf("Retry request to %s failed: %s", c.backendURL, err),
				Suggestion: "Check network connectivity and retry.",
			}
		}
	}

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		resp.Body.Close()
		return nil, &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeAskStreamError,
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("Assistant backend returned unexpected redirect (HTTP %d); redirects are refused to protect credentials.", resp.StatusCode),
			Suggestion: "Verify --backend-url / LAEVITAS_BACKEND_URL points directly to the API origin.",
		}
	}

	return resp, nil
}

// Agent is one of the user's assistants.
type Agent struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Role      string `json:"role,omitempty"`
	IsDefault bool   `json:"is_default"`
}

// Chat is one conversation in the list of chats.
type Chat struct {
	ID             string    `json:"id"`
	AgentID        string    `json:"agent_id"`
	Title          string    `json:"title"`
	Channel        string    `json:"channel,omitempty"`
	Status         string    `json:"status,omitempty"`
	LastActivityAt time.Time `json:"last_activity_at"`
}

// oneLine is SanitizeAnswerText for a name or a title.
func oneLine(s string) string {
	return strings.Join(strings.Fields(SanitizeAnswerText(s)), " ")
}

// getList reads {key: [...]}, {"data": [...]} or a bare list into items.
func (c *askClient) getList(ctx context.Context, path, key string, items any) error {
	var body json.RawMessage
	if err := c.getJSON(ctx, path, &body); err != nil {
		return err
	}
	var wrapped map[string]json.RawMessage
	if json.Unmarshal(body, &wrapped) == nil {
		body = wrapped[key]
		if body == nil {
			body = wrapped["data"]
		}
		if body == nil {
			return nil
		}
	}
	if err := json.Unmarshal(body, items); err != nil {
		return &cmdutil.CLIError{CodeStr: cmdutil.ErrCodeAskStreamError, Message: "The assistant sent a list that could not be read."}
	}
	return nil
}

func (c *askClient) chats(ctx context.Context, query url.Values) ([]Chat, error) {
	chats := []Chat{}
	if err := c.getList(ctx, "/assistant/sessions?"+query.Encode(), "sessions", &chats); err != nil {
		return nil, err
	}
	for i := range chats {
		chat := &chats[i]
		chat.ID, chat.AgentID = termtext.Line(chat.ID), termtext.Line(chat.AgentID)
		chat.Channel, chat.Status = termtext.Line(chat.Channel), termtext.Line(chat.Status)
		chat.Title = oneLine(chat.Title)
	}
	return chats, nil
}

func (c *askClient) agents(ctx context.Context) ([]Agent, error) {
	var agents []Agent
	if err := c.getList(ctx, "/assistant/agents", "agents", &agents); err != nil {
		return nil, err
	}
	if len(agents) == 0 {
		return nil, &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeAskStreamError,
			Message:    "No assistant agents found for your account.",
			Suggestion: "Create or initialize an assistant agent in https://app.laevitas.ch/workspace or pass --agent <id>.",
		}
	}
	for i := range agents {
		agent := &agents[i]
		agent.ID, agent.Name, agent.Role = termtext.Line(agent.ID), oneLine(agent.Name), oneLine(agent.Role)
	}
	return agents, nil
}

func defaultAgent(agents []Agent) Agent {
	for _, agent := range agents {
		if agent.IsDefault {
			return agent
		}
	}
	return agents[0]
}

func (c *askClient) fetchLatestSession(ctx context.Context) (string, string, error) {
	latest := url.Values{"channel": {"cli"}, "limit": {"1"}}
	chats, err := c.chats(ctx, latest)
	// Fallback for older backends that do not yet accept `channel` as a query filter.
	var refused *cmdutil.CLIError
	if errors.As(err, &refused) && refused.StatusCode == http.StatusBadRequest {
		latest.Del("channel")
		chats, err = c.chats(ctx, latest)
	}
	if err != nil || len(chats) == 0 {
		return "", "", err
	}
	return chats[0].ID, chats[0].AgentID, nil
}

func (c *askClient) resolveDefaultAgent(ctx context.Context) (string, error) {
	agents, err := c.agents(ctx)
	if err != nil {
		return "", err
	}
	return defaultAgent(agents).ID, nil
}

func (c *askClient) createSession(ctx context.Context, agentID string, explicitAgent bool) (string, error) {
	payload := map[string]any{"agent_id": agentID, "channel": "cli"}
	resp, err := c.doRequest(ctx, http.MethodPost, "/assistant/sessions", payload, jsonBody)
	if err != nil {
		return "", err
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()

	// Fallback for backends that have not yet upgraded to accept `channel` on session creation.
	if resp.StatusCode == http.StatusBadRequest {
		resp, err = c.doRequest(ctx, http.MethodPost, "/assistant/sessions", map[string]any{"agent_id": agentID}, jsonBody)
		if err != nil {
			return "", err
		}
		body, _ = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
	}

	if resp.StatusCode == http.StatusNotFound {
		if !explicitAgent || !strings.Contains(strings.ToLower(string(body)), "agent") {
			return "", askUnavailableError(http.StatusNotFound)
		}
	}
	if resp.StatusCode >= 400 {
		return "", mapHTTPError(resp.StatusCode, body, resp.Header.Get("WWW-Authenticate"))
	}

	var parsed struct {
		ID        string `json:"id"`
		SessionID string `json:"session_id"`
		Data      *struct {
			ID        string `json:"id"`
			SessionID string `json:"session_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", &cmdutil.CLIError{
			CodeStr: cmdutil.ErrCodeAskStreamError,
			Message: "Invalid response when creating assistant session.",
		}
	}
	id := firstNonEmpty(parsed.ID, parsed.SessionID)
	if id == "" && parsed.Data != nil {
		id = firstNonEmpty(parsed.Data.ID, parsed.Data.SessionID)
	}
	if id == "" {
		return "", &cmdutil.CLIError{
			CodeStr: cmdutil.ErrCodeAskStreamError,
			Message: "Assistant session creation returned no session ID.",
		}
	}
	return id, nil
}

// sendMessageAndStream prints the answer to a message and, where the server tells it, its cost.
func (c *askClient) sendMessageAndStream(ctx context.Context, sessionID, agentID string, opts Options) (*AskResult, error) {
	res, err := c.answer(ctx, sessionID, agentID, opts)
	if err != nil {
		return nil, err
	}
	if !opts.JSONOutput {
		defer func() { c.askForEach(ctx, res.Approvals, opts) }()
	}
	if res.RunID == "" {
		return res, nil
	}
	res.CreditsUsed = c.answerCost(ctx, res.RunID)
	if res.CreditsUsed != nil && !opts.JSONOutput {
		unit := "credits"
		if *res.CreditsUsed == 1 {
			unit = "credit"
		}
		fmt.Fprintf(opts.ErrOut, "\nThis answer cost %s %s.\n", thousands(*res.CreditsUsed), unit)
	}
	return res, nil
}

func (c *askClient) answer(ctx context.Context, sessionID, agentID string, opts Options) (*AskResult, error) {
	// Ids come from flags, a file or the server, and are printed again.
	sessionID, agentID = termtext.Line(sessionID), termtext.Line(agentID)
	idempotencyKey, err := newUUIDv4()
	if err != nil {
		return nil, &cmdutil.CLIError{
			CodeStr: cmdutil.ErrCodeAskStreamError,
			Message: fmt.Sprintf("Failed to generate request ID: %s", err),
		}
	}
	payload := map[string]any{
		"text":            opts.Question,
		"idempotency_key": idempotencyKey,
		"context": map[string]any{
			"channel": "cli",
		},
	}

	t := &turn{
		client:     c,
		res:        &AskResult{SessionID: sessionID, AgentID: agentID, Steps: []AskStep{}, PanelLinks: []string{}},
		progress:   &progress{out: opts.ErrOut, live: opts.Live},
		stepByCall: map[string]int{},
	}
	if !opts.JSONOutput {
		t.page = &page{out: opts.Out, width: opts.Width, backendURL: c.backendURL}
	}
	select {
	case <-opts.Stop: // before anything was sent
		t.res.Status = statusStopped
		return t.res, nil
	default:
	}
	if opts.Stop != nil {
		done := make(chan struct{})
		defer close(done)
		auth := *c.auth
		go t.stopWhenAsked(ctx, opts.Stop, done, askClient{backendURL: c.backendURL, httpClient: c.httpClient, auth: &auth})
	}
	endProgress := t.progress.run()
	err = t.follow(ctx, func(ctx context.Context) (*http.Response, error) {
		return c.doRequest(ctx, http.MethodPost, "/assistant/sessions/"+url.PathEscape(sessionID)+"/messages", payload, eventStream)
	})
	endProgress()
	if err != nil {
		return nil, err
	}
	t.showLinks()
	t.res.Approvals = c.waiting(ctx, sessionID, t.requests)
	return t.res, nil
}

// ─── Sanitization (never leak private definition/ontology tool names or IDs) ─

var privateIDPattern = regexp.MustCompile(`(?i)\b(?:metric|conflict|issue):[A-Za-z0-9_.:/-]+\b`)
var ontologyWordPattern = regexp.MustCompile(`(?i)\bontolog(?:y|ies|ical)\b`)

// SanitizeStep maps any internal definition/schema lookup tool strictly to
// "Checking definitions" with no detail, and ensures raw tool names or private
// identifiers never leak into CLI output.
func SanitizeStep(rawName, rawLabel, rawDetail string) (string, string) {
	rawName, rawLabel, rawDetail = termtext.Line(rawName), termtext.Line(rawLabel), termtext.Line(rawDetail)
	if isDefinitionStep(rawName, rawLabel, rawDetail) {
		return "Checking definitions", ""
	}
	label := rawLabel
	if label == "" {
		// Never expose raw tool names when a friendly label is missing.
		label = "Working"
	}
	label = sanitizeText(label)
	detail := sanitizeText(rawDetail)
	return label, detail
}

// SanitizeAnswerText leaves readable text only, without internal metric/conflict IDs.
func SanitizeAnswerText(s string) string {
	return sanitizeText(s)
}

func sanitizeText(s string) string {
	// First: the patterns below expect clean text.
	s = termtext.Clean(s)
	s = privateIDPattern.ReplaceAllString(s, "")
	s = ontologyWordPattern.ReplaceAllString(s, "definitions")
	return s
}

func isDefinitionStep(parts ...string) bool {
	for _, p := range parts {
		low := strings.ToLower(strings.TrimSpace(p))
		if low == "" {
			continue
		}
		if strings.Contains(low, "ontology") ||
			strings.Contains(low, "metric:") ||
			strings.Contains(low, "conflict:") ||
			strings.Contains(low, "issue:") ||
			low == "definitions" ||
			low == "definition" ||
			strings.Contains(low, "definition") ||
			strings.Contains(low, "lookup_metric") ||
			strings.Contains(low, "resolve_metric") ||
			strings.Contains(low, "describe_metric") ||
			strings.Contains(low, "search_metric") ||
			strings.Contains(low, "metric_schema") {
			return true
		}
	}
	return false
}

// ─── Error mapping & JSON output ────────────────────────────────────────────

func mapHTTPError(status int, body []byte, wwwAuth string) *cmdutil.CLIError {
	var parsed struct {
		Code    string `json:"code"`
		Error   any    `json:"error"`
		Message string `json:"message"`
		Reason  string `json:"reason"`
	}
	_ = json.Unmarshal(body, &parsed)

	code := parsed.Code
	msg := parsed.Message
	if errMap, ok := parsed.Error.(map[string]any); ok {
		if c := strField(errMap, "code"); c != "" {
			code = c
		}
		if m := strField(errMap, "message"); m != "" {
			msg = m
		}
	} else if errStr, ok := parsed.Error.(string); ok && msg == "" {
		msg = errStr
	}
	if msg == "" {
		msg = string(body)
	}
	msg = strings.TrimSpace(SanitizeAnswerText(msg))
	if len(msg) > 400 {
		msg = msg[:400]
	}

	switch status {
	case http.StatusUnauthorized:
		if msg == "" {
			msg = "Authentication required for `laevitas ask`."
		}
		return askAuthRequiredError(msg)

	case http.StatusForbidden:
		combined := strings.ToLower(code + " " + parsed.Reason + " " + msg + " " + wwwAuth)
		suggestion := "Run `laevitas login` (or `laevitas login --device` for headless machines) to re-authenticate with the required permissions."
		switch {
		case strings.Contains(combined, "insufficient_scope") || strings.Contains(combined, "scope"):
			return askUnavailableError(http.StatusForbidden)
		case strings.Contains(combined, "impersonat"):
			if msg == "" {
				msg = "Impersonated sessions cannot use `laevitas ask`."
			}
			suggestion = "Run `laevitas login` with your own Laevitas account."
		default:
			if msg == "" {
				msg = "Access forbidden for `laevitas ask` (HTTP 403)."
			}
		}
		return &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeAskAuthRequired,
			StatusCode: http.StatusForbidden,
			Message:    msg,
			Suggestion: suggestion,
		}

	case http.StatusPaymentRequired:
		combined := strings.ToLower(code + " " + parsed.Reason + " " + msg)
		if strings.Contains(combined, "credit") || strings.Contains(combined, "quota") || strings.Contains(combined, "exhaust") || strings.Contains(combined, "balance") {
			if msg == "" {
				msg = "AI assistant credits exhausted."
			}
			return &cmdutil.CLIError{
				CodeStr:    cmdutil.ErrCodeAskCreditsExhausted,
				StatusCode: status,
				Message:    msg,
				Suggestion: "Top up your AI credits in your Laevitas billing settings at https://app.laevitas.ch/billing.",
			}
		}
		if msg == "" {
			msg = "A paid Laevitas plan is required to use `laevitas ask`."
		}
		return &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeAskPlanRequired,
			StatusCode: status,
			Message:    msg,
			Suggestion: "Upgrade your Laevitas subscription at https://app.laevitas.ch/billing to enable the AI assistant.",
		}

	case http.StatusConflict:
		combined := strings.ToLower(code + " " + msg)
		if strings.Contains(combined, "session_busy") || strings.Contains(combined, "busy") {
			if msg == "" {
				msg = "Another assistant run is already active in this session."
			}
			return &cmdutil.CLIError{
				CodeStr:    cmdutil.ErrCodeAskStreamError,
				StatusCode: status,
				Message:    msg,
				Suggestion: "Wait for the active run to finish or start a fresh session without --follow-up.",
			}
		}
		if strings.Contains(combined, "model_not_priced") || strings.Contains(combined, "model") {
			if msg == "" {
				msg = "The selected assistant model is unavailable for billing."
			}
			return &cmdutil.CLIError{
				CodeStr:    cmdutil.ErrCodeAskStreamError,
				StatusCode: status,
				Message:    msg,
				Suggestion: "Select a different agent with --agent <id> or update the agent model in https://app.laevitas.ch/workspace.",
			}
		}
		if msg == "" {
			msg = "Assistant request conflict (HTTP 409)."
		}
		return &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeAskStreamError,
			StatusCode: status,
			Message:    msg,
			Suggestion: "Wait briefly and retry, or omit --follow-up to start a new session.",
		}

	default:
		if msg == "" {
			msg = fmt.Sprintf("Assistant backend returned HTTP %d.", status)
		}
		return &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeAskStreamError,
			StatusCode: status,
			Message:    msg,
			Suggestion: "Retry shortly or run `laevitas doctor` to check connectivity.",
		}
	}
}

func mapStreamError(code, msg string) *cmdutil.CLIError {
	msg = SanitizeAnswerText(msg)
	combined := strings.ToLower(code + " " + msg)
	switch {
	case strings.Contains(combined, "unauth") || strings.Contains(combined, "token"):
		return askAuthRequiredError(msg)
	case strings.Contains(combined, "credit") || strings.Contains(combined, "quota") || strings.Contains(combined, "exhaust"):
		return &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeAskCreditsExhausted,
			StatusCode: http.StatusPaymentRequired,
			Message:    msg,
			Suggestion: "Top up your AI credits at https://app.laevitas.ch/billing.",
		}
	case strings.Contains(combined, "plan") || strings.Contains(combined, "subscription"):
		return &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeAskPlanRequired,
			StatusCode: http.StatusPaymentRequired,
			Message:    msg,
			Suggestion: "Upgrade your Laevitas plan at https://app.laevitas.ch/billing.",
		}
	default:
		return &cmdutil.CLIError{
			CodeStr: cmdutil.ErrCodeAskStreamError,
			Message: msg,
		}
	}
}

func writeAskJSON(w io.Writer, res *AskResult) error {
	if res.Steps == nil {
		res.Steps = []AskStep{}
	}
	if res.PanelLinks == nil {
		res.PanelLinks = []string{}
	}
	return writeJSON(w, "laevitas ask", res)
}

func writeJSON(w io.Writer, command string, data any) error {
	dataBytes, err := json.Marshal(data)
	if err != nil {
		return err
	}
	var raw bytes.Buffer
	raw.WriteString(`{"success":true,"data":`)
	raw.Write(dataBytes)
	raw.WriteString(`,"meta":{"command":"` + command + `","channel":"cli"}}`)

	var indented bytes.Buffer
	if err := json.Indent(&indented, raw.Bytes(), "", "  "); err != nil {
		indented.Reset()
		indented.Write(raw.Bytes())
	}
	indented.WriteByte('\n')
	_, err = w.Write(indented.Bytes())
	return err
}

// ─── Small helpers ──────────────────────────────────────────────────────────

const appOrigin, devAppOrigin = "https://app.laevitas.ch", "https://app.devitas.ch"

var notPrintableASCII = regexp.MustCompile(`[^!-~]+`)

// appLink returns link as an address of the Laevitas app, or "" when it leads anywhere else.
// A path of the app gets the origin that belongs to the backend.
func appLink(backendURL, link string) string {
	u, err := url.Parse(termtext.Line(link))
	if err != nil || u.User != nil || u.Opaque != "" {
		return ""
	}
	// Left as it is, a space in the query would end the address there.
	u.RawQuery = notPrintableASCII.ReplaceAllStringFunc(u.RawQuery, url.PathEscape)
	if u.Scheme == "" && u.Host == "" && strings.HasPrefix(u.Path, "/") && !strings.HasPrefix(u.Path, "//") {
		origin := appOrigin
		if b, err := url.Parse(backendURL); err == nil && strings.EqualFold(b.Hostname(), "be.devitas.ch") {
			origin = devAppOrigin
		}
		return origin + u.String()
	}
	if origin := u.Scheme + "://" + strings.ToLower(u.Host); origin != appOrigin && origin != devAppOrigin {
		return ""
	}
	return u.String()
}

func extractPanelLinks(backendURL string, obj map[string]any) []string {
	var links []string
	addStr := func(v any) {
		if s, ok := v.(string); ok {
			links = appendUnique(links, appLink(backendURL, s))
		}
	}
	for _, key := range []string{"url", "panel_url", "desk_url", "link", "href"} {
		addStr(obj[key])
	}
	for _, listKey := range []string{"panel_links", "links"} {
		if arr, ok := obj[listKey].([]any); ok {
			for _, item := range arr {
				addStr(item)
				if m, ok := item.(map[string]any); ok {
					addStr(m["url"])
					addStr(m["href"])
					addStr(m["link"])
				}
			}
		}
	}
	if ops, ok := obj["ops"].([]any); ok {
		for _, item := range ops {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			for _, key := range []string{"url", "panel_url", "desk_url", "link", "href"} {
				addStr(m[key])
			}
			if panel, ok := m["panel"].(map[string]any); ok {
				for _, key := range []string{"url", "panel_url", "link", "href"} {
					addStr(panel[key])
				}
			}
		}
	}
	return links
}

func appendUnique(slice []string, item string) []string {
	if item == "" {
		return slice
	}
	for _, existing := range slice {
		if existing == item {
			return slice
		}
	}
	return append(slice, item)
}

func strField(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return s
}

// lineField is strField for what is printed or kept as one line.
func lineField(m map[string]any, key string) string {
	return termtext.Line(strField(m, key))
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func newUUIDv4() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}
