package ask

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/laevitas/cli/internal/cmdutil"
	"github.com/laevitas/cli/internal/oauth"
)

func TestAskSSEStreamingSanitizationPanelLinksAndJSONEnvelope(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
	t.Setenv("LAEVITAS_ACCESS_TOKEN", "user-dashboard-jwt")
	t.Setenv("LAEVITAS_API_KEY", "must-not-be-used")
	t.Setenv("LAEVITAS_INTERNAL_TOKEN", "")

	sessionCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer user-dashboard-jwt" {
			t.Errorf("unexpected Authorization header: %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("apiKey") != "" || r.Header.Get("X-Internal-Service") != "" {
			t.Errorf("ask must never send apiKey or X-Internal-Service headers")
		}

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/assistant/agents":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"agents":[{"id":"agent-1","is_default":true}]}`))

		case r.Method == http.MethodPost && r.URL.Path == "/assistant/sessions":
			sessionCalls++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if sessionCalls == 1 && body["channel"] == "cli" {
				// Simulate older backend before channel field was added -> must retry without channel.
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"unknown field channel"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"sess-abc123","agent_id":"agent-1"}`))

		case r.Method == http.MethodPost && r.URL.Path == "/assistant/sessions/sess-abc123/messages":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			events := []string{
				": ping\n\n",
				"event: run.started\ndata: {\"run_id\":\"run-99\",\"agent_id\":\"agent-1\"}\n\n",
				"event: tool.started\ndata: {\"call_id\":\"c1\",\"name\":\"ontology_lookup\",\"label\":\"Reading metric:options.gex from ontology\",\"detail\":\"conflict:gex_v1\"}\n\n",
				"event: tool.finished\ndata: {\"call_id\":\"c1\",\"name\":\"ontology_lookup\",\"status\":\"completed\"}\n\n",
				"event: tool.started\ndata: {\"call_id\":\"c2\",\"name\":\"gex_tool\",\"label\":\"Fetching dealer GEX\",\"detail\":\"BTC · deribit\"}\n\n",
				"event: tool.finished\ndata: {\"call_id\":\"c2\",\"name\":\"gex_tool\",\"status\":\"completed\"}\n\n",
				"event: dashboard.ops\ndata: {\"dashboard_id\":\"dash-1\",\"ops\":[{\"op\":\"add\",\"panel_url\":\"https://app.laevitas.ch/workspace/dash-1?panel=p1\"}]}\n\n",
				"event: text.delta\ndata: {\"text\":\"BTC gamma flip is at $94,000 \"}\n\n",
				"event: text.delta\ndata: {\"text\":\"with net positive dealer GEX.\"}\n\n",
				"event: run.finished\ndata: {\"run_id\":\"run-99\",\"status\":\"done\"}\n\n",
			}
			for _, ev := range events {
				_, _ = fmt.Fprint(w, ev)
				if flusher != nil {
					flusher.Flush()
				}
			}

		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	var stdout, stderr bytes.Buffer
	res, err := Run(context.Background(), Options{
		Question:   "Where is BTC gamma flip?",
		BackendURL: server.URL,
		JSONOutput: true,
		Out:        &stdout,
		ErrOut:     &stderr,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if sessionCalls != 2 {
		t.Fatalf("expected 2 session creation attempts (400 fallback), got %d", sessionCalls)
	}
	if res.SessionID != "sess-abc123" || res.RunID != "run-99" || res.AgentID != "agent-1" || res.Status != "done" {
		t.Fatalf("unexpected AskResult metadata: %+v", res)
	}
	if !strings.Contains(res.Answer, "BTC gamma flip is at $94,000") {
		t.Fatalf("unexpected answer: %q", res.Answer)
	}
	if len(res.Steps) != 2 {
		t.Fatalf("expected 2 steps, got %+v", res.Steps)
	}
	if res.Steps[0].Label != "Checking definitions" || res.Steps[0].Detail != "" {
		t.Fatalf("ontology step not sanitized strictly to Checking definitions: %+v", res.Steps[0])
	}
	if res.Steps[1].Label != "Fetching dealer GEX" || res.Steps[1].Status != "completed" {
		t.Fatalf("unexpected second step: %+v", res.Steps[1])
	}
	if len(res.PanelLinks) != 1 || res.PanelLinks[0] != "https://app.laevitas.ch/workspace/dash-1?panel=p1" {
		t.Fatalf("unexpected panel links: %+v", res.PanelLinks)
	}

	var envBuf bytes.Buffer
	if err := writeAskJSON(&envBuf, res); err != nil {
		t.Fatalf("writeAskJSON failed: %v", err)
	}
	envStr := envBuf.String()
	for _, forbidden := range []string{"ontology", "metric:", "conflict:"} {
		if strings.Contains(strings.ToLower(envStr), forbidden) {
			t.Fatalf("JSON envelope leaked %q:\n%s", forbidden, envStr)
		}
	}

	var env struct {
		Success bool      `json:"success"`
		Data    AskResult `json:"data"`
		Meta    struct {
			Command string `json:"command"`
			Channel string `json:"channel"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(envBuf.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if !env.Success || env.Data.SessionID != "sess-abc123" || env.Meta.Channel != "cli" {
		t.Fatalf("unexpected JSON envelope: %+v", env)
	}
}

func TestAskFollowUpReusesSavedSession(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
	t.Setenv("LAEVITAS_ACCESS_TOKEN", "user-jwt")

	var hitPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitPath = r.URL.Path
		if r.Method == http.MethodPost && r.URL.Path == "/assistant/sessions/sess-prev/messages" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "event: run.started\ndata: {\"run_id\":\"run-2\"}\n\nevent: text.delta\ndata: {\"text\":\"Follow-up answer\"}\n\nevent: run.finished\ndata: {\"run_id\":\"run-2\",\"status\":\"done\"}\n\n")
			return
		}
		t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	saveAskState(askLocalState{
		LastSessionID: "sess-prev",
		AgentID:       "agent-1",
		BackendURL:    server.URL,
		UpdatedAt:     time.Now().UTC(),
	})

	var stdout, stderr bytes.Buffer
	res, err := Run(context.Background(), Options{
		Question:   "And for ETH?",
		FollowUp:   true,
		BackendURL: server.URL,
		JSONOutput: false,
		Out:        &stdout,
		ErrOut:     &stderr,
	})
	if err != nil {
		t.Fatalf("follow-up Run failed: %v", err)
	}
	if hitPath != "/assistant/sessions/sess-prev/messages" {
		t.Fatalf("hitPath = %q, want saved session", hitPath)
	}
	if res.Answer != "Follow-up answer" || !strings.Contains(stdout.String(), "Follow-up answer") {
		t.Fatalf("unexpected streamed answer: res=%q stdout=%q", res.Answer, stdout.String())
	}
}

func TestAskErrorCodesAuthPlanAndCredits(t *testing.T) {
	t.Run("missing login returns ASK_AUTH_REQUIRED", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		t.Setenv("LAEVITAS_ACCESS_TOKEN", "")
		t.Setenv("LAEVITAS_API_KEY", "api-key-should-not-auth-ask")
		t.Setenv("LAEVITAS_INTERNAL_TOKEN", "internal-should-not-auth-ask")

		_, err := Run(context.Background(), Options{Question: "hello", BackendURL: "http://127.0.0.1:1"})
		var cliErr *cmdutil.CLIError
		if !errors.As(err, &cliErr) || cliErr.Code() != cmdutil.ErrCodeAskAuthRequired {
			t.Fatalf("expected ASK_AUTH_REQUIRED, got %v", err)
		}
	})

	t.Run("402 plan vs credits exhaustion", func(t *testing.T) {
		cases := []struct {
			name     string
			body     string
			wantCode string
		}{
			{"plan required", `{"code":"plan_required","message":"Upgrade to Premium"}`, cmdutil.ErrCodeAskPlanRequired},
			{"credits exhausted", `{"code":"credits_exhausted","message":"Insufficient AI credits"}`, cmdutil.ErrCodeAskCreditsExhausted},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
				t.Setenv("LAEVITAS_ACCESS_TOKEN", "user-jwt")

				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusPaymentRequired)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer server.Close()

				_, err := Run(context.Background(), Options{
					Question:   "hello",
					SessionID:  "sess-1",
					BackendURL: server.URL,
				})
				var cliErr *cmdutil.CLIError
				if !errors.As(err, &cliErr) || cliErr.Code() != tc.wantCode {
					t.Fatalf("got err=%v, want code %s", err, tc.wantCode)
				}
			})
		}
	})

	t.Run("expired session refreshes automatically via POST /auth/refresh", func(t *testing.T) {
		cfgDir := t.TempDir()
		t.Setenv("LAEVITAS_CONFIG_DIR", cfgDir)
		t.Setenv("LAEVITAS_ACCESS_TOKEN", "")

		expired, _ := json.Marshal(storedSession{
			AccessToken:  "old-access-token",
			RefreshToken: "valid-refresh-token",
			ExpiresAt:    time.Now().UTC().Add(-5 * time.Minute),
		})
		if err := os.WriteFile(filepath.Join(cfgDir, sessionFileName), expired, 0600); err != nil {
			t.Fatal(err)
		}

		refreshed := false
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/auth/refresh" {
				refreshed = true
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"fresh-access-token","refresh_token":"fresh-refresh","expires_in":3600}`))
				return
			}
			if r.Header.Get("Authorization") != "Bearer fresh-access-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "event: run.finished\ndata: {\"run_id\":\"r1\",\"status\":\"done\",\"text\":\"Refreshed OK\"}\n\n")
		}))
		defer server.Close()

		var out bytes.Buffer
		res, err := Run(context.Background(), Options{
			Question:   "ping",
			SessionID:  "sess-refresh",
			BackendURL: server.URL,
			JSONOutput: true,
			Out:        &out,
		})
		if err != nil {
			t.Fatalf("expected refresh + success, got %v", err)
		}
		if !refreshed || res.Answer != "Refreshed OK" {
			t.Fatalf("refreshed=%v answer=%q", refreshed, res.Answer)
		}
	})

	t.Run("EOF without run.finished fails cleanly without clobbering saved session", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		t.Setenv("LAEVITAS_ACCESS_TOKEN", "user-jwt")

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "event: run.started\ndata: {\"run_id\":\"r-partial\"}\n\nevent: text.delta\ndata: {\"text\":\"partial\"}\n\n")
		}))
		defer server.Close()

		saveAskState(askLocalState{
			LastSessionID: "sess-good",
			BackendURL:    server.URL,
		})

		_, err := Run(context.Background(), Options{
			Question:   "hello",
			SessionID:  "sess-broken",
			BackendURL: server.URL,
		})
		var cliErr *cmdutil.CLIError
		if !errors.As(err, &cliErr) || cliErr.Code() != cmdutil.ErrCodeAskStreamError {
			t.Fatalf("expected ASK_STREAM_ERROR on truncated stream, got %v", err)
		}
		if st, ok := loadAskState(server.URL); !ok || st.LastSessionID != "sess-good" {
			t.Fatalf("failed run overwrote saved session state: %+v (ok=%v)", st, ok)
		}
	})

	t.Run("HTTP 409 session_busy and non-HTTPS/redirect refusals", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		t.Setenv("LAEVITAS_ACCESS_TOKEN", "user-jwt")

		// Non-HTTPS non-loopback rejected before network call
		_, err := Run(context.Background(), Options{
			Question:   "hello",
			SessionID:  "sess-1",
			BackendURL: "http://evil.example",
		})
		var cliErr *cmdutil.CLIError
		if !errors.As(err, &cliErr) || cliErr.Code() != cmdutil.ErrCodeInvalidArgs {
			t.Fatalf("expected INVALID_ARGS for non-HTTPS backend URL, got %v", err)
		}

		// HTTP 409 conflict
		conflictSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":{"code":"session_busy","message":"Session has an active run"}}`))
		}))
		defer conflictSrv.Close()

		_, err = Run(context.Background(), Options{
			Question:   "hello",
			SessionID:  "sess-1",
			BackendURL: conflictSrv.URL,
		})
		if !errors.As(err, &cliErr) || cliErr.Code() != cmdutil.ErrCodeAskStreamError || cliErr.StatusCode != http.StatusConflict {
			t.Fatalf("expected 409 ASK_STREAM_ERROR, got %v", err)
		}

		// HTTP 307 redirect refused without following
		redirHits := 0
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			redirHits++
		}))
		defer target.Close()
		redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		}))
		defer redirSrv.Close()

		_, err = Run(context.Background(), Options{
			Question:   "hello",
			SessionID:  "sess-1",
			BackendURL: redirSrv.URL,
		})
		if err == nil || redirHits != 0 {
			t.Fatalf("expected redirect refusal (hits=%d), got err=%v", redirHits, err)
		}
	})

	t.Run("split private tokens across text.delta chunks are scrubbed in non-JSON mode", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		t.Setenv("LAEVITAS_ACCESS_TOKEN", "user-jwt")

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w,
				"event: text.delta\ndata: {\"text\":\"Check met\"}\n\n"+
					"event: text.delta\ndata: {\"text\":\"ric:secret.iv and iss\"}\n\n"+
					"event: text.delta\ndata: {\"text\":\"ue:42 ok\"}\n\n"+
					"event: run.finished\ndata: {\"run_id\":\"r-split\",\"status\":\"done\"}\n\n",
			)
		}))
		defer server.Close()

		var stdout, stderr bytes.Buffer
		res, err := Run(context.Background(), Options{
			Question:   "test",
			SessionID:  "sess-split",
			BackendURL: server.URL,
			JSONOutput: false,
			Out:        &stdout,
			ErrOut:     &stderr,
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		for _, forbidden := range []string{"metric:", "issue:"} {
			if strings.Contains(stdout.String(), forbidden) || strings.Contains(res.Answer, forbidden) {
				t.Fatalf("split private token %q leaked: stdout=%q answer=%q", forbidden, stdout.String(), res.Answer)
			}
		}
	})

	t.Run("unified OAuth token auto-refreshed via /oauth/token when LAEVITAS_ACCESS_TOKEN is unset", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		t.Setenv("LAEVITAS_ACCESS_TOKEN", "")
		t.Setenv("LAEVITAS_API_KEY", "must-not-be-sent")
		t.Setenv("LAEVITAS_INTERNAL_TOKEN", "")

		oauthRefreshCalls := 0
		oauthServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/oauth/token" {
				_ = r.ParseForm()
				if r.FormValue("grant_type") == "refresh_token" && r.FormValue("refresh_token") == "ask-oauth-refresh-1" {
					oauthRefreshCalls++
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"access_token":"ask-oauth-fresh-access","refresh_token":"ask-oauth-refresh-2","expires_in":3600}`))
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer oauthServer.Close()

		var seenAuth string
		backendServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seenAuth = r.Header.Get("Authorization")
			if r.Header.Get("apiKey") != "" || r.Header.Get("X-Internal-Service") != "" {
				t.Errorf("ask leaked apiKey or X-Internal-Service")
			}
			if seenAuth != "Bearer ask-oauth-fresh-access" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "event: run.finished\ndata: {\"run_id\":\"r-oauth\",\"status\":\"done\",\"text\":\"Unified OAuth OK\"}\n\n")
		}))
		defer backendServer.Close()

		if err := oauth.SaveToken(&oauth.Token{
			Origin:       oauthServer.URL,
			ClientID:     oauth.DefaultClientID,
			AccessToken:  "ask-oauth-expired-access",
			RefreshToken: "ask-oauth-refresh-1",
			Scope:        oauth.DefaultScope,
			ExpiresAt:    time.Now().UTC().Add(-2 * time.Minute),
		}); err != nil {
			t.Fatalf("SaveToken failed: %v", err)
		}

		var out bytes.Buffer
		res, err := Run(context.Background(), Options{
			Question:    "Check BTC funding",
			SessionID:   "sess-oauth",
			BackendURL:  backendServer.URL,
			OAuthOrigin: oauthServer.URL,
			JSONOutput:  true,
			Out:         &out,
		})
		if err != nil {
			t.Fatalf("Run with unified OAuth failed: %v", err)
		}
		if oauthRefreshCalls != 1 || seenAuth != "Bearer ask-oauth-fresh-access" || res.Answer != "Unified OAuth OK" {
			t.Fatalf("oauthRefreshCalls=%d seenAuth=%q answer=%q", oauthRefreshCalls, seenAuth, res.Answer)
		}
	})

	t.Run("explicit LAEVITAS_ACCESS_TOKEN takes precedence over disk OAuth token", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		t.Setenv("LAEVITAS_ACCESS_TOKEN", "explicit-env-token-wins")
		t.Setenv("LAEVITAS_INTERNAL_TOKEN", "")

		var seenAuth string
		backendServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seenAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "event: run.finished\ndata: {\"run_id\":\"r-env\",\"status\":\"done\",\"text\":\"Env token OK\"}\n\n")
		}))
		defer backendServer.Close()

		if err := oauth.SaveToken(&oauth.Token{
			Origin:      backendServer.URL,
			ClientID:    oauth.DefaultClientID,
			AccessToken: "disk-oauth-token-should-not-win",
			ExpiresAt:   time.Now().UTC().Add(1 * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}

		res, err := Run(context.Background(), Options{
			Question:    "ping",
			SessionID:   "sess-env",
			BackendURL:  backendServer.URL,
			OAuthOrigin: backendServer.URL,
			JSONOutput:  true,
			Out:         &bytes.Buffer{},
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if seenAuth != "Bearer explicit-env-token-wins" || res.Answer != "Env token OK" {
			t.Fatalf("seenAuth=%q answer=%q", seenAuth, res.Answer)
		}
	})

	t.Run("LAEVITAS_INTERNAL_TOKEN fails closed even when disk OAuth token exists", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		t.Setenv("LAEVITAS_INTERNAL_TOKEN", "harness-internal-secret")
		t.Setenv("LAEVITAS_ACCESS_TOKEN", "")

		hits := 0
		backendServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			w.WriteHeader(http.StatusOK)
		}))
		defer backendServer.Close()

		if err := oauth.SaveToken(&oauth.Token{
			Origin:      backendServer.URL,
			ClientID:    oauth.DefaultClientID,
			AccessToken: "local-user-oauth-must-not-be-used",
			ExpiresAt:   time.Now().UTC().Add(1 * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}

		_, err := Run(context.Background(), Options{
			Question:    "hello",
			SessionID:   "sess-1",
			BackendURL:  backendServer.URL,
			OAuthOrigin: backendServer.URL,
		})
		var cliErr *cmdutil.CLIError
		if !errors.As(err, &cliErr) || cliErr.Code() != cmdutil.ErrCodeAskAuthRequired || cliErr.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 ASK_AUTH_REQUIRED when LAEVITAS_INTERNAL_TOKEN is set, got %v", err)
		}
		if hits != 0 {
			t.Fatalf("backend should never be contacted in internal-token mode, got %d hits", hits)
		}
	})

	t.Run("follow-up queries channel=cli and falls back to limit=1 on 400", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		t.Setenv("LAEVITAS_ACCESS_TOKEN", "user-jwt")
		t.Setenv("LAEVITAS_INTERNAL_TOKEN", "")

		var queries []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/assistant/sessions" {
				queries = append(queries, r.URL.RawQuery)
				if r.URL.Query().Get("channel") == "cli" {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"unknown query param channel"}`))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"sessions":[{"id":"sess-cli-latest","agent_id":"agent-1"}]}`))
				return
			}
			if r.Method == http.MethodPost && r.URL.Path == "/assistant/sessions/sess-cli-latest/messages" {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, "event: run.finished\ndata: {\"run_id\":\"r-fu\",\"status\":\"done\",\"text\":\"Follow-up OK\"}\n\n")
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer server.Close()

		res, err := Run(context.Background(), Options{
			Question:   "continue",
			FollowUp:   true,
			BackendURL: server.URL,
			JSONOutput: true,
			Out:        &bytes.Buffer{},
		})
		if err != nil {
			t.Fatalf("follow-up Run failed: %v", err)
		}
		if res.SessionID != "sess-cli-latest" {
			t.Fatalf("SessionID = %q, want sess-cli-latest", res.SessionID)
		}
		if len(queries) != 2 || queries[0] != "channel=cli&limit=1" || queries[1] != "limit=1" {
			t.Fatalf("unexpected follow-up queries: %v", queries)
		}
	})

	t.Run("OAuth origin auto-derivation and cross-environment mismatch refusal", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		t.Setenv("LAEVITAS_BASE_URL", "")
		t.Setenv("LAEVITAS_API_BASE_URL", "")
		t.Setenv("LAEVITAS_ACCESS_TOKEN", "")
		t.Setenv("LAEVITAS_INTERNAL_TOKEN", "")

		if got := resolveOAuthOrigin("", "https://be.devitas.ch"); got != "https://apiv2.devitas.ch" {
			t.Fatalf("resolveOAuthOrigin(dev) = %q, want https://apiv2.devitas.ch", got)
		}
		if got := resolveOAuthOrigin("", "https://be.laevitas.ch"); got != "https://apiv2.laevitas.ch" {
			t.Fatalf("resolveOAuthOrigin(prod) = %q, want https://apiv2.laevitas.ch", got)
		}

		// Save prod & dev OAuth tokens, then verify gateway/cross-env/arbitrary hosts are refused fail-closed.
		for _, origin := range []string{"https://apiv2.laevitas.ch", "https://apiv2.devitas.ch"} {
			if err := oauth.SaveToken(&oauth.Token{
				Origin:      origin,
				ClientID:    oauth.DefaultClientID,
				AccessToken: "oauth-token-never-leak-" + origin,
				ExpiresAt:   time.Now().UTC().Add(1 * time.Hour),
			}); err != nil {
				t.Fatal(err)
			}
		}

		for _, badBackend := range []string{
			"https://api.laevitas.ch",
			"https://api.devitas.ch",
			"https://be.devitas.ch",
			"https://evil.example",
		} {
			_, err := Run(context.Background(), Options{
				Question:    "hello",
				SessionID:   "sess-1",
				BackendURL:  badBackend,
				OAuthOrigin: "https://apiv2.laevitas.ch",
			})
			var cliErr *cmdutil.CLIError
			if !errors.As(err, &cliErr) || cliErr.Code() != cmdutil.ErrCodeAskAuthRequired || cliErr.StatusCode != http.StatusForbidden {
				t.Fatalf("prod OAuth -> backend %q: expected 403 ASK_AUTH_REQUIRED refusal, got %v", badBackend, err)
			}
		}

		for _, badBackend := range []string{
			"https://api.devitas.ch",
			"https://api.laevitas.ch",
			"https://be.laevitas.ch",
		} {
			_, err := Run(context.Background(), Options{
				Question:    "hello",
				SessionID:   "sess-1",
				BackendURL:  badBackend,
				OAuthOrigin: "https://apiv2.devitas.ch",
			})
			var cliErr *cmdutil.CLIError
			if !errors.As(err, &cliErr) || cliErr.Code() != cmdutil.ErrCodeAskAuthRequired || cliErr.StatusCode != http.StatusForbidden {
				t.Fatalf("dev OAuth -> backend %q: expected 403 ASK_AUTH_REQUIRED refusal, got %v", badBackend, err)
			}
		}
	})

	t.Run("HTTP 403 impersonated maps to ASK_AUTH_REQUIRED with login suggestion", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		t.Setenv("LAEVITAS_ACCESS_TOKEN", "user-jwt")
		t.Setenv("LAEVITAS_INTERNAL_TOKEN", "")

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"impersonated","message":"Impersonated tokens are not allowed"}`))
		}))
		defer server.Close()

		_, err := Run(context.Background(), Options{
			Question:   "hello",
			SessionID:  "sess-403",
			BackendURL: server.URL,
		})
		var cliErr *cmdutil.CLIError
		if !errors.As(err, &cliErr) || cliErr.Code() != cmdutil.ErrCodeAskAuthRequired || cliErr.StatusCode != http.StatusForbidden {
			t.Fatalf("impersonated: expected 403 ASK_AUTH_REQUIRED, got %v", err)
		}
		if !strings.Contains(cliErr.Suggestion, "laevitas login") {
			t.Fatalf("impersonated: expected laevitas login suggestion, got %q", cliErr.Suggestion)
		}
	})

	t.Run("OAuth session without ask scope fails immediately without backend HTTP calls or login loop", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			scope string
		}{
			{"native CLI prod scope", "read offline_access"},
			{"browser terminal prod scope", "read"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
				t.Setenv("LAEVITAS_ACCESS_TOKEN", "")
				t.Setenv("LAEVITAS_INTERNAL_TOKEN", "")

				backendHits := 0
				backendServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/.well-known/oauth-authorization-server" {
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(`{"scopes_supported":["read","mcp:tools","offline_access"]}`))
						return
					}
					backendHits++
					w.WriteHeader(http.StatusOK)
				}))
				defer backendServer.Close()

				if err := oauth.SaveToken(&oauth.Token{
					Origin:       backendServer.URL,
					ClientID:     oauth.DefaultClientID,
					AccessToken:  "valid-prod-access-no-ask",
					RefreshToken: "valid-prod-refresh",
					Scope:        tc.scope,
					ExpiresAt:    time.Now().UTC().Add(1 * time.Hour),
				}); err != nil {
					t.Fatal(err)
				}

				_, err := Run(context.Background(), Options{
					Question:    "Where is BTC gamma flip?",
					BackendURL:  backendServer.URL,
					OAuthOrigin: backendServer.URL,
				})
				var cliErr *cmdutil.CLIError
				if !errors.As(err, &cliErr) || cliErr.Code() != cmdutil.ErrCodeAskUnavailable || cliErr.StatusCode != http.StatusForbidden {
					t.Fatalf("expected 403 ASK_UNAVAILABLE, got %v", err)
				}
				if cliErr.Message != "The assistant isn't available on this account yet." {
					t.Fatalf("unexpected message: %q", cliErr.Message)
				}
				combined := strings.ToLower(cliErr.Message + " " + cliErr.Suggestion)
				if strings.Contains(combined, "log in again") || strings.Contains(combined, "laevitas login") {
					t.Fatalf("missing ask scope error must not suggest logging in again: msg=%q suggestion=%q", cliErr.Message, cliErr.Suggestion)
				}
				if backendHits != 0 {
					t.Fatalf("expected 0 backend HTTP calls when stored OAuth token lacks ask scope, got %d", backendHits)
				}
				stored, loadErr := oauth.LoadToken(backendServer.URL)
				if loadErr != nil || stored.AccessToken != "valid-prod-access-no-ask" || stored.Scope != tc.scope {
					t.Fatalf("stored OAuth session must be preserved: err=%v stored=%+v", loadErr, stored)
				}
			})
		}
	})

	t.Run("OAuth session without ask scope suggests signing in again once the login server offers it", func(t *testing.T) {
		for _, tc := range []struct {
			name           string
			storedScope    string
			refreshedScope string
			wantBackend    int
		}{
			{"stored sign-in", "read offline_access", "", 0},
			{"sign-in renewed after the backend refused it", "read ask offline_access", "read offline_access", 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
				t.Setenv("LAEVITAS_ACCESS_TOKEN", "")
				t.Setenv("LAEVITAS_INTERNAL_TOKEN", "")

				backendHits := 0
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/.well-known/oauth-authorization-server":
						_, _ = w.Write([]byte(`{"scopes_supported":["read","mcp:tools","ask","offline_access"]}`))
					case "/oauth/token":
						_, _ = fmt.Fprintf(w, `{"access_token":"renewed","refresh_token":"renewed-refresh","token_type":"Bearer","expires_in":3600,"scope":%q}`, tc.refreshedScope)
					default:
						backendHits++
						w.WriteHeader(http.StatusUnauthorized)
					}
				}))
				defer server.Close()

				if err := oauth.SaveToken(&oauth.Token{
					Origin:       server.URL,
					ClientID:     oauth.DefaultClientID,
					AccessToken:  "older-sign-in",
					RefreshToken: "older-refresh",
					Scope:        tc.storedScope,
					ExpiresAt:    time.Now().UTC().Add(1 * time.Hour),
				}); err != nil {
					t.Fatal(err)
				}

				_, err := Run(context.Background(), Options{
					Question:    "hello",
					BackendURL:  server.URL,
					OAuthOrigin: server.URL,
				})
				var cliErr *cmdutil.CLIError
				if !errors.As(err, &cliErr) || cliErr.Code() != cmdutil.ErrCodeAskAuthRequired || cliErr.StatusCode != http.StatusForbidden {
					t.Fatalf("expected 403 ASK_AUTH_REQUIRED, got %v", err)
				}
				if !strings.Contains(cliErr.Suggestion, "Run `laevitas login` again") {
					t.Fatalf("expected a hint to sign in again, got %q", cliErr.Suggestion)
				}
				if backendHits != tc.wantBackend {
					t.Fatalf("expected %d backend calls, got %d", tc.wantBackend, backendHits)
				}
			})
		}
	})

	t.Run("HTTP 403 insufficient_scope returns unavailable message without login loop", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			body    string
			wwwAuth string
		}{
			{"json insufficient_scope", `{"code":"insufficient_scope","message":"Missing ask scope"}`, ""},
			{"WWW-Authenticate insufficient_scope", `{"error":"forbidden"}`, `Bearer error="insufficient_scope", scope="ask"`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
				t.Setenv("LAEVITAS_ACCESS_TOKEN", "user-jwt")
				t.Setenv("LAEVITAS_INTERNAL_TOKEN", "")

				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if tc.wwwAuth != "" {
						w.Header().Set("WWW-Authenticate", tc.wwwAuth)
					}
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer server.Close()

				_, err := Run(context.Background(), Options{
					Question:   "hello",
					SessionID:  "sess-403",
					BackendURL: server.URL,
				})
				var cliErr *cmdutil.CLIError
				if !errors.As(err, &cliErr) || cliErr.Code() != cmdutil.ErrCodeAskUnavailable || cliErr.StatusCode != http.StatusForbidden {
					t.Fatalf("%s: expected 403 ASK_UNAVAILABLE, got %v", tc.name, err)
				}
				if cliErr.Message != "The assistant isn't available on this account yet." {
					t.Fatalf("%s: unexpected message %q", tc.name, cliErr.Message)
				}
				combined := strings.ToLower(cliErr.Message + " " + cliErr.Suggestion)
				if strings.Contains(combined, "log in again") || strings.Contains(combined, "laevitas login") {
					t.Fatalf("%s: error must not suggest logging in again: msg=%q suggestion=%q", tc.name, cliErr.Message, cliErr.Suggestion)
				}
			})
		}
	})

	t.Run("HTTP 404 on unmounted /assistant/agents returns unavailable without masking explicit --session 404", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		t.Setenv("LAEVITAS_ACCESS_TOKEN", "user-jwt")
		t.Setenv("LAEVITAS_INTERNAL_TOKEN", "")

		unmountedServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"statusCode":404,"message":"Cannot GET /assistant/agents","error":"Not Found"}`))
		}))
		defer unmountedServer.Close()

		_, err := Run(context.Background(), Options{
			Question:   "hello",
			BackendURL: unmountedServer.URL,
		})
		var cliErr *cmdutil.CLIError
		if !errors.As(err, &cliErr) || cliErr.Code() != cmdutil.ErrCodeAskUnavailable || cliErr.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404 ASK_UNAVAILABLE on unmounted /assistant/agents, got %v", err)
		}
		if cliErr.Message != "The assistant isn't available on this account yet." {
			t.Fatalf("unexpected message: %q", cliErr.Message)
		}

		badSessionServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"session not found"}`))
		}))
		defer badSessionServer.Close()

		_, err = Run(context.Background(), Options{
			Question:   "hello",
			SessionID:  "nonexistent-session",
			BackendURL: badSessionServer.URL,
		})
		if !errors.As(err, &cliErr) || cliErr.Code() != cmdutil.ErrCodeAskStreamError || cliErr.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404 ASK_STREAM_ERROR for explicit --session 404, got %v", err)
		}
		if !strings.Contains(strings.ToLower(cliErr.Message), "session not found") {
			t.Fatalf("explicit --session 404 was masked: %q", cliErr.Message)
		}
	})

	t.Run("ASK_AUTH_REQUIRED suggestion points to laevitas login and --device", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		t.Setenv("LAEVITAS_ACCESS_TOKEN", "")
		t.Setenv("LAEVITAS_INTERNAL_TOKEN", "")

		_, err := Run(context.Background(), Options{
			Question:    "hello",
			BackendURL:  "http://127.0.0.1:1",
			OAuthOrigin: "http://127.0.0.1:2",
		})
		var cliErr *cmdutil.CLIError
		if !errors.As(err, &cliErr) || cliErr.Code() != cmdutil.ErrCodeAskAuthRequired {
			t.Fatalf("expected ASK_AUTH_REQUIRED, got %v", err)
		}
		if !strings.Contains(cliErr.Suggestion, "laevitas login") || !strings.Contains(cliErr.Suggestion, "--device") {
			t.Fatalf("expected laevitas login (--device) suggestion, got %q", cliErr.Suggestion)
		}
	})

	t.Run("path-escapes --session values containing slashes or traversal", func(t *testing.T) {
		t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
		t.Setenv("LAEVITAS_ACCESS_TOKEN", "user-jwt")
		t.Setenv("LAEVITAS_INTERNAL_TOKEN", "")

		var gotEscapedPath string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotEscapedPath = r.URL.EscapedPath()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "event: run.finished\ndata: {\"run_id\":\"r-esc\",\"status\":\"done\",\"text\":\"Escaped OK\"}\n\n")
		}))
		defer server.Close()

		_, err := Run(context.Background(), Options{
			Question:   "ping",
			SessionID:  "../other",
			BackendURL: server.URL,
			JSONOutput: true,
			Out:        &bytes.Buffer{},
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		want := "/assistant/sessions/..%2Fother/messages"
		if gotEscapedPath != want {
			t.Fatalf("EscapedPath = %q, want %q (must percent-escape --session)", gotEscapedPath, want)
		}
	})
}

func TestAskCleansServerTextAndLinks(t *testing.T) {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
	t.Setenv("LAEVITAS_ACCESS_TOKEN", "user-jwt")

	const osc, csi, format = `\u001b]0;x\u0007`, `\u009b2K\r`, `\u202e`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "refused") {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = fmt.Fprint(w, "down\x1b]0;title\x07")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{
			`{"type":"run.started","run_id":"run-1` + csi + `"}`,
			`{"type":"tool.started","call_id":"c1","label":"Reading\nLinks:` + csi + `","detail":"BTC` + osc + `"}`,
			`{"type":"dashboard.ops","ops":[{"url":"https://other.example/"},{"url":"https://app.laevitas.ch.other.example/"},{"url":"https://app.laevitas.ch@other.example/"},{"url":"//other.example"},{"url":"mailto:a@other.example"},{"url":"/desks/d1?panel=p1"}]}`,
			// One sequence split over two pieces.
			`{"type":"text.delta","text":"Funding is 0.01 %\u001b]8;;https://other"}`,
			`{"type":"text.delta","text":".example\u001b\\ here` + osc + format + ` from met\u200bric:perp.funding."}`,
			`{"type":"run.finished","run_id":"run-1","status":"done` + csi + `"}`,
		} {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
		}
	}))
	defer server.Close()

	var stdout, stderr bytes.Buffer
	res, err := Run(context.Background(), Options{Question: "q", SessionID: "s1", BackendURL: server.URL, Out: &stdout, ErrOut: &stderr})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := stderr.String(), "· Reading Links: (BTC)...\n"; got != want {
		t.Errorf("steps = %q, want %q", got, want)
	}
	want := "Funding is 0.01 % here from .\n\nLinks:\n  - https://app.laevitas.ch/desks/d1?panel=p1\n"
	if got := stdout.String(); got != want {
		t.Errorf("answer = %q, want %q", got, want)
	}
	if res.RunID != "run-1" || res.Status != "done" {
		t.Errorf("ids were not cleaned: %+v", res)
	}

	_, err = Run(context.Background(), Options{Question: "q", SessionID: "refused", BackendURL: server.URL, Out: &stdout, ErrOut: &stderr})
	if err == nil || err.Error() != "down" {
		t.Errorf("error message = %q", err)
	}
}
