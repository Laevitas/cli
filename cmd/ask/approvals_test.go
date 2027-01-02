package ask

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/laevitas/cli/internal/oauth"
)

const (
	alertRequest  = `{"id":"ap1","tool":"schedules","summary":"Create the alert \"BTC high\":\n\u001b[2JBTC above 120,000 USD","details":{"action":"create","publication_delay_warnings":["This figure comes once a day."]}}`
	removeRequest = `{"id":"ap2","tool":"schedules","summary":"Cancel the automation","details":{"action":"cancel"}}`
	deskRequest   = `{"id":"ap3","tool":"desks","summary":"Change your Desk"}`
)

func TestApprovalNeedsAClearYes(t *testing.T) {
	for name, c := range map[string]struct {
		request string
		typed   string // "-" when nobody is at the keyboard, "!" when reading fails
		reply   string // of the server, after its status
		status  int
		sends   string
		shows   string
	}{
		"yes":                       {alertRequest, "yes\n", `{"status":"approved"}`, 200, `{"approve":true}`, "Done."},
		"no":                        {alertRequest, "no\n", `{"status":"declined"}`, 200, `{"approve":false}`, "Refused. Nothing was changed."},
		"Enter":                     {alertRequest, "\n", "", 0, "", "Nothing was done. Run `laevitas chat approvals`"},
		"y is not enough":           {alertRequest, "y\n", "", 0, "", "Nothing was done."},
		"the keyboard is gone":      {alertRequest, "!", "", 0, "", "Nothing was done."},
		"nobody there":              {alertRequest, "-", "", 0, "", "Run `laevitas chat approvals` in a terminal, or answer it in the app: "},
		"removing is for the app":   {removeRequest, "yes\n", "", 0, "", "Answer it in the app: "},
		"a Desk is for the app":     {deskRequest, "yes\n", "", 0, "", "Answer it in the app: "},
		"the server wants the app":  {alertRequest, "yes\n", `{"code":"answer_in_app"}`, 403, `{"approve":true}`, "Nothing was done. Please answer this in the app: "},
		"answered elsewhere":        {alertRequest, "yes\n", `{}`, 404, `{"approve":true}`, "no longer waiting"},
		"it did not work":           {alertRequest, "yes\n", `{"status":"failed","result":"The limit\u001b[2J is reached."}`, 200, `{"approve":true}`, "It did not work. The limit is reached."},
		"the server broke down":     {alertRequest, "yes\n", ``, 502, `{"approve":true}`, "not certain"},
		"an answer that is unclear": {alertRequest, "yes\n", `{}`, 200, `{"approve":true}`, "not certain"},
	} {
		t.Run(name, func(t *testing.T) {
			opts := Options{Width: 80}
			if c.typed != "-" {
				opts.Confirm = func(string) (string, error) {
					if c.typed == "!" {
						return "yes", errors.New("closed")
					}
					return c.typed, nil
				}
			}
			sent := ""
			_, out, err := askAgainst(t, opts, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/assistant/approvals/") {
					body, _ := io.ReadAll(r.Body)
					sent = strings.TrimSpace(string(body))
					w.WriteHeader(c.status)
					_, _ = fmt.Fprint(w, c.reply)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				asked := "event: approval.required\ndata: " + c.request
				send(w, `event: run.started`+"\n"+`data: {"run_id":"r1"}`, asked, asked, `event: run.finished`+"\n"+`data: {"run_id":"r1","status":"done","text":"Shall I?"}`)
			})
			if err != nil || sent != c.sends || !strings.Contains(out, c.shows) || strings.Contains(out, "\x1b") {
				t.Errorf("sent %q, want %q; shows %q, want %q; err %v", sent, c.sends, out, c.shows, err)
			}
			if n := strings.Count(out, "Your agent asks for your permission:"); n != 1 {
				t.Errorf("the request is shown %d times", n)
			}
			if c.request == alertRequest && !strings.Contains(out, "  BTC above 120,000 USD\n  This figure comes once a day.\n") {
				t.Errorf("the whole request must be shown, got %q", out)
			}
		})
	}
}

func TestApprovalsInJSONAreOnlyReturned(t *testing.T) {
	opts := Options{JSONOutput: true, Confirm: func(string) (string, error) {
		t.Error("nobody may be asked")
		return "yes", nil
	}}
	res, out, err := askAgainst(t, opts, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/assistant/sessions/s1/messages" {
			t.Errorf("unexpected call to %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send(w, "event: approval.required\ndata: "+alertRequest, `event: run.finished`+"\n"+`data: {"run_id":"r1","status":"done","text":"Shall I?"}`)
	})
	if err != nil || out != "" || len(res.Approvals) != 1 {
		t.Fatalf("out = %q, res = %+v, err = %v", out, res, err)
	}
	var written bytes.Buffer
	if err := writeAskJSON(&written, res); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Data struct{ Approvals []Approval }
	}
	if err := json.Unmarshal(written.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if a := got.Data.Approvals[0]; a.ID != "ap1" || a.SessionID != "s1" || !strings.Contains(a.HowToAnswer, "laevitas chat approvals") {
		t.Errorf("approval = %+v", a)
	}
}

// A sign-in from before the permission existed must not be asked and then refused.
func TestApprovalsWithoutThePermission(t *testing.T) {
	for offered, want := range map[string]string{
		`"read","ask","approve"`: "sign in again with `laevitas login`",
		`"read","ask"`:           "",
	} {
		t.Setenv("LAEVITAS_CONFIG_DIR", filepath.Join(t.TempDir(), "config"))
		t.Setenv("LAEVITAS_ACCESS_TOKEN", "")
		var server *httptest.Server
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/.well-known/oauth-authorization-server":
				_, _ = fmt.Fprintf(w, `{"issuer":%q,"authorization_endpoint":%q,"token_endpoint":%q,"scopes_supported":[%s]}`, server.URL, server.URL+"/oauth/authorize", server.URL+"/oauth/token", offered)
			case "/assistant/approvals":
				_, _ = fmt.Fprint(w, `{"approvals":[{"id":"ap1","session_id":"s9","tool":"schedules","args":{"action":"create"},"summary":"Create it"}]}`)
			default:
				t.Errorf("unexpected call to %s", r.URL.Path)
			}
		}))
		defer server.Close()
		if err := oauth.SaveToken(&oauth.Token{Origin: server.URL, AccessToken: "user-jwt", Scope: "read ask offline_access", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		opts := Options{BackendURL: server.URL, OAuthOrigin: server.URL}
		client, err := connect(t.Context(), opts)
		if err != nil {
			t.Fatal(err)
		}
		approvals, err := client.approvals(t.Context())
		if err != nil || len(approvals) != 1 || approvals[0].answerable {
			t.Fatalf("approvals = %+v, err = %v", approvals, err)
		}
		how := approvals[0].HowToAnswer
		if !strings.Contains(how, "/chats/s9") || !strings.Contains(how, want) || (want == "" && strings.Contains(how, "sign in")) {
			t.Errorf("offered %s: %q", offered, how)
		}
	}
}
