package ask

import (
	"bufio"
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
	"strings"
	"time"

	"github.com/spf13/cobra"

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
	HTTPClient  *http.Client
	Out         io.Writer
	ErrOut      io.Writer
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
Laevitas backend and stream the verified response in your terminal.

Authentication uses your unified Laevitas OAuth login (` + "`laevitas login`" + ` or
` + "`laevitas login --device`" + `) with automatic token refresh, falling back to
LAEVITAS_ACCESS_TOKEN or legacy ~/.config/laevitas/session.json. API keys and
internal service tokens are never used by this command.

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

		res, err := Run(cmd.Context(), Options{
			Question:   question,
			AgentID:    askFlags.AgentID,
			SessionID:  askFlags.SessionID,
			FollowUp:   askFlags.FollowUp,
			BackendURL: backendURL,
			JSONOutput: printer.Format == output.FormatJSON,
			Out:        cmd.OutOrStdout(),
			ErrOut:     cmd.ErrOrStderr(),
		})
		if err != nil {
			return err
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
			// Long timeout to accommodate streaming assistant responses.
			Timeout:       5 * time.Minute,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		}
	}

	oauthOrigin := resolveOAuthOrigin(opts.OAuthOrigin, backendURL)
	auth, err := resolveAccessToken(ctx, httpClient, oauthOrigin, backendURL)
	if err != nil {
		return nil, err
	}

	c := &askClient{
		backendURL: backendURL,
		httpClient: httpClient,
		auth:       auth,
	}

	sessionID := strings.TrimSpace(opts.SessionID)
	agentID := strings.TrimSpace(opts.AgentID)

	// 1. Follow-up session resolution
	if sessionID == "" && opts.FollowUp {
		if st, ok := loadAskState(backendURL); ok && st.LastSessionID != "" {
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
	res, err := c.sendMessageAndStream(ctx, sessionID, agentID, opts.Question, opts.JSONOutput, opts.Out, opts.ErrOut)
	if err != nil {
		return nil, err
	}

	// Persist session state only after the message run succeeds so failed
	// auth/plan/network attempts never overwrite a working saved session.
	saveAskState(askLocalState{
		LastSessionID: res.SessionID,
		AgentID:       res.AgentID,
		BackendURL:    backendURL,
		UpdatedAt:     time.Now().UTC(),
	})

	return res, nil
}

// ─── Auth (user login only — never API key or internal token) ───────────────

type userAuth struct {
	accessToken  string
	refreshToken string
	fromEnv      bool
	fromOAuth    bool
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
				return nil, missingAskScopeError(ctx, oauthOrigin)
			}
			return &userAuth{
				accessToken:  tok.AccessToken,
				refreshToken: tok.RefreshToken,
				fromOAuth:    true,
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

// missingAskScopeError explains a stored sign-in without the assistant permission.
// A new sign-in helps only when the login server offers that permission; otherwise
// the assistant itself is not available and the message must not send people in a loop.
func missingAskScopeError(ctx context.Context, oauthOrigin string) *cmdutil.CLIError {
	meta, err := oauth.Discover(ctx, oauthOrigin, nil)
	if err != nil || !oauth.HasScope(strings.Join(meta.ScopesSupported, " "), "ask") {
		return askUnavailableError(http.StatusForbidden)
	}
	return &cmdutil.CLIError{
		CodeStr:    cmdutil.ErrCodeAskAuthRequired,
		StatusCode: http.StatusForbidden,
		Message:    "Your current sign-in does not include the assistant.",
		Suggestion: "Run `laevitas login` again and choose \"Sign in with Laevitas\" (an API key does not include the assistant).",
	}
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

type askClient struct {
	backendURL string
	httpClient *http.Client
	auth       *userAuth
}

func (c *askClient) doRequest(ctx context.Context, method, path string, body any, accept string) (*http.Response, error) {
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
			return nil, missingAskScopeError(ctx, c.auth.oauthOrigin)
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

func (c *askClient) fetchLatestSession(ctx context.Context) (string, string, error) {
	resp, err := c.doRequest(ctx, http.MethodGet, "/assistant/sessions?channel=cli&limit=1", nil, "application/json")
	if err != nil {
		return "", "", err
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()

	// Fallback for older backends that do not yet accept `channel` as a query filter.
	if resp.StatusCode == http.StatusBadRequest {
		resp, err = c.doRequest(ctx, http.MethodGet, "/assistant/sessions?limit=1", nil, "application/json")
		if err != nil {
			return "", "", err
		}
		body, _ = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
	}

	if resp.StatusCode == http.StatusNotFound {
		return "", "", askUnavailableError(http.StatusNotFound)
	}
	if resp.StatusCode >= 400 {
		return "", "", mapHTTPError(resp.StatusCode, body, resp.Header.Get("WWW-Authenticate"))
	}
	type sessItem struct {
		ID      string `json:"id"`
		AgentID string `json:"agent_id"`
	}
	var direct []sessItem
	if json.Unmarshal(body, &direct) == nil && len(direct) > 0 {
		return direct[0].ID, direct[0].AgentID, nil
	}
	var wrapped struct {
		Sessions []sessItem `json:"sessions"`
		Data     []sessItem `json:"data"`
	}
	if json.Unmarshal(body, &wrapped) == nil {
		if len(wrapped.Sessions) > 0 {
			return wrapped.Sessions[0].ID, wrapped.Sessions[0].AgentID, nil
		}
		if len(wrapped.Data) > 0 {
			return wrapped.Data[0].ID, wrapped.Data[0].AgentID, nil
		}
	}
	return "", "", nil
}

func (c *askClient) resolveDefaultAgent(ctx context.Context) (string, error) {
	resp, err := c.doRequest(ctx, http.MethodGet, "/assistant/agents", nil, "application/json")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusNotFound {
		return "", askUnavailableError(http.StatusNotFound)
	}
	if resp.StatusCode >= 400 {
		return "", mapHTTPError(resp.StatusCode, body, resp.Header.Get("WWW-Authenticate"))
	}

	type agentItem struct {
		ID        string `json:"id"`
		IsDefault bool   `json:"is_default"`
		Default   bool   `json:"default"`
	}
	var list []agentItem
	if json.Unmarshal(body, &list) != nil {
		var wrapped struct {
			Agents []agentItem `json:"agents"`
			Data   []agentItem `json:"data"`
		}
		if json.Unmarshal(body, &wrapped) == nil {
			if len(wrapped.Agents) > 0 {
				list = wrapped.Agents
			} else {
				list = wrapped.Data
			}
		}
	}
	if len(list) == 0 {
		return "", &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeAskStreamError,
			Message:    "No assistant agents found for your account.",
			Suggestion: "Create or initialize an assistant agent in https://app.laevitas.ch/workspace or pass --agent <id>.",
		}
	}
	for _, a := range list {
		if (a.IsDefault || a.Default) && a.ID != "" {
			return a.ID, nil
		}
	}
	return list[0].ID, nil
}

func (c *askClient) createSession(ctx context.Context, agentID string, explicitAgent bool) (string, error) {
	payload := map[string]any{"agent_id": agentID, "channel": "cli"}
	resp, err := c.doRequest(ctx, http.MethodPost, "/assistant/sessions", payload, "application/json")
	if err != nil {
		return "", err
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()

	// Fallback for backends that have not yet upgraded to accept `channel` on session creation.
	if resp.StatusCode == http.StatusBadRequest {
		resp, err = c.doRequest(ctx, http.MethodPost, "/assistant/sessions", map[string]any{"agent_id": agentID}, "application/json")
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
	return termtext.Line(id), nil
}

func (c *askClient) sendMessageAndStream(
	ctx context.Context,
	sessionID, agentID, question string,
	jsonOutput bool,
	out, errOut io.Writer,
) (*AskResult, error) {
	idempotencyKey, err := newUUIDv4()
	if err != nil {
		return nil, &cmdutil.CLIError{
			CodeStr: cmdutil.ErrCodeAskStreamError,
			Message: fmt.Sprintf("Failed to generate request ID: %s", err),
		}
	}
	payload := map[string]any{
		"text":            question,
		"idempotency_key": idempotencyKey,
		"context": map[string]any{
			"channel": "cli",
		},
	}

	resp, err := c.doRequest(ctx, http.MethodPost, "/assistant/sessions/"+url.PathEscape(sessionID)+"/messages", payload, "text/event-stream, application/json")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, mapHTTPError(resp.StatusCode, body, resp.Header.Get("WWW-Authenticate"))
	}

	res := &AskResult{
		SessionID:  sessionID,
		AgentID:    agentID,
		Steps:      []AskStep{},
		PanelLinks: []string{},
	}

	// Handle direct JSON response gracefully if backend responded non-streaming.
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(contentType, "application/json") && !strings.Contains(contentType, "text/event-stream") {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if readErr != nil {
			return nil, &cmdutil.CLIError{CodeStr: cmdutil.ErrCodeAskStreamError, Message: fmt.Sprintf("Reading response: %s", readErr)}
		}
		var direct struct {
			RunID      string   `json:"run_id"`
			Answer     string   `json:"answer"`
			Text       string   `json:"text"`
			Status     string   `json:"status"`
			PanelLinks []string `json:"panel_links"`
		}
		if err := json.Unmarshal(body, &direct); err != nil {
			return nil, &cmdutil.CLIError{CodeStr: cmdutil.ErrCodeAskStreamError, Message: "Invalid JSON response from assistant."}
		}
		res.RunID = termtext.Line(direct.RunID)
		res.Answer = SanitizeAnswerText(firstNonEmpty(direct.Answer, direct.Text))
		if direct.Status != "" {
			res.Status = termtext.Line(direct.Status)
		} else {
			res.Status = "done"
		}
		for _, link := range direct.PanelLinks {
			res.PanelLinks = appendUnique(res.PanelLinks, appLink(c.backendURL, link))
		}
		if !jsonOutput && res.Answer != "" {
			fmt.Fprintln(out, res.Answer)
		}
		return res, nil
	}

	// Parse SSE stream
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	var (
		eventName      string
		dataLines      []string
		answerBuf      strings.Builder
		stepByCall     = map[string]int{}
		sawRunFinished bool
	)

	dispatch := func() error {
		if len(dataLines) == 0 && eventName == "" {
			return nil
		}
		rawData := strings.Join(dataLines, "\n")
		ev := strings.TrimSpace(eventName)
		eventName = ""
		dataLines = nil

		if strings.TrimSpace(rawData) == "" || strings.TrimSpace(rawData) == "[DONE]" {
			return nil
		}

		var obj map[string]any
		if err := json.Unmarshal([]byte(rawData), &obj); err != nil {
			return nil
		}
		if ev == "" {
			ev = firstNonEmpty(strField(obj, "event"), strField(obj, "type"))
		}

		switch ev {
		case "run.started":
			if v := firstNonEmpty(lineField(obj, "run_id"), lineField(obj, "id")); v != "" {
				res.RunID = v
			}
			if v := lineField(obj, "agent_id"); v != "" {
				res.AgentID = v
			}
			if v := lineField(obj, "session_id"); v != "" {
				res.SessionID = v
			}

		case "tool.started":
			callID := strField(obj, "call_id")
			rawName := strField(obj, "name")
			rawLabel := strField(obj, "label")
			rawDetail := strField(obj, "detail")
			label, detail := SanitizeStep(rawName, rawLabel, rawDetail)
			step := AskStep{
				Label:  label,
				Detail: detail,
				Status: "running",
			}
			idx := len(res.Steps)
			res.Steps = append(res.Steps, step)
			if callID != "" {
				stepByCall[callID] = idx
			}
			if !jsonOutput {
				if detail != "" {
					fmt.Fprintf(errOut, "· %s (%s)...\n", label, detail)
				} else {
					fmt.Fprintf(errOut, "· %s...\n", label)
				}
			}

		case "tool.finished":
			callID := strField(obj, "call_id")
			status := firstNonEmpty(lineField(obj, "status"), "completed")
			if idx, ok := stepByCall[callID]; ok && callID != "" && idx < len(res.Steps) {
				res.Steps[idx].Status = status
			} else {
				rawName := strField(obj, "name")
				rawLabel := strField(obj, "label")
				label, _ := SanitizeStep(rawName, rawLabel, "")
				res.Steps = append(res.Steps, AskStep{Label: label, Status: status})
			}

		case "dashboard.ops":
			for _, link := range extractPanelLinks(c.backendURL, obj) {
				res.PanelLinks = appendUnique(res.PanelLinks, link)
			}

		case "text.delta":
			// Buffer deltas and sanitize the reassembled answer before printing on
			// run.finished so private tokens split across chunk boundaries can never leak.
			chunk := firstNonEmpty(strField(obj, "text"), strField(obj, "delta"), strField(obj, "content"))
			if chunk != "" {
				answerBuf.WriteString(chunk)
			}

		case "run.finished":
			sawRunFinished = true
			if v := lineField(obj, "run_id"); v != "" {
				res.RunID = v
			}
			if v := lineField(obj, "status"); v != "" {
				res.Status = v
			} else if res.Status == "" {
				res.Status = "done"
			}
			for _, link := range extractPanelLinks(c.backendURL, obj) {
				res.PanelLinks = appendUnique(res.PanelLinks, link)
			}
			if answerBuf.Len() == 0 {
				if finalTxt := firstNonEmpty(strField(obj, "text"), strField(obj, "answer")); finalTxt != "" {
					answerBuf.WriteString(finalTxt)
				}
			}

		case "error":
			code := strField(obj, "code")
			msg := firstNonEmpty(strField(obj, "message"), strField(obj, "error"), "Assistant stream returned an error.")
			return mapStreamError(code, msg)
		}
		return nil
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if err := dispatch(); err != nil {
				return nil, err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			// SSE heartbeat comment (e.g. ": ping")
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if strings.HasPrefix(line, "data:") {
			// Per the SSE spec, remove only a single optional leading space after "data:".
			dataLines = append(dataLines, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			continue
		}
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, io.EOF) {
		return nil, &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeAskStreamError,
			Message:    fmt.Sprintf("Assistant stream interrupted: %s", err),
			Suggestion: "Retry with --session " + sessionID + " or --follow-up.",
		}
	}
	if err := dispatch(); err != nil {
		return nil, err
	}

	if !sawRunFinished {
		return nil, &cmdutil.CLIError{
			CodeStr:    cmdutil.ErrCodeAskStreamError,
			Message:    "Assistant stream ended before completion",
			Suggestion: "Retry with --session " + sessionID + " or --follow-up.",
		}
	}

	res.Answer = SanitizeAnswerText(answerBuf.String())

	if !jsonOutput {
		if res.Answer != "" {
			fmt.Fprint(out, res.Answer)
			if !strings.HasSuffix(res.Answer, "\n") {
				fmt.Fprintln(out)
			}
		}
		if len(res.PanelLinks) > 0 {
			fmt.Fprintln(out)
			fmt.Fprintln(out, "Links:")
			for _, link := range res.PanelLinks {
				fmt.Fprintf(out, "  - %s\n", link)
			}
		}
	}

	return res, nil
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
	dataBytes, err := json.Marshal(res)
	if err != nil {
		return err
	}
	var raw bytes.Buffer
	raw.WriteString(`{"success":true,"data":`)
	raw.Write(dataBytes)
	raw.WriteString(`,"meta":{"command":"laevitas ask","channel":"cli"}}`)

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

// appLink returns link as an address of the Laevitas app, or "" when it leads anywhere else.
// A path of the app gets the origin that belongs to the backend.
func appLink(backendURL, link string) string {
	u, err := url.Parse(termtext.Line(link))
	if err != nil || u.User != nil || u.Opaque != "" {
		return ""
	}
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
