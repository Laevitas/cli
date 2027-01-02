package ask

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/laevitas/cli/internal/cmdutil"
	"github.com/laevitas/cli/internal/oauth"
	"github.com/laevitas/cli/internal/termtext"
)

// Approval is a change an agent asks for. Nothing is done before a person says yes.
type Approval struct {
	ID          string   `json:"id"`
	SessionID   string   `json:"session_id"`
	Summary     string   `json:"summary"`
	Warnings    []string `json:"warnings,omitempty"`
	HowToAnswer string   `json:"how_to_answer"`

	answerable bool // with this sign-in, in a terminal
}

// approvalPrompt has no default: an empty answer leaves the request as it is.
const approvalPrompt = "Type yes to allow it, no to refuse it, or press Enter to decide later: "

// waiting turns what the server tells about requests into what the user is asked.
func (c *askClient) waiting(ctx context.Context, sessionID string, requests []map[string]any) []Approval {
	var approvals []Approval
	signInAgain := ""
	permitted := !c.auth.fromOAuth || c.auth.scope == "" || oauth.HasScope(c.auth.scope, "approve")
	if !permitted && len(requests) > 0 && offersScope(ctx, c.auth.oauthOrigin, c.httpClient, "approve") {
		signInAgain = " To answer here, sign in again with `laevitas login`."
	}
	seen := map[string]bool{}
	for _, request := range requests {
		id := lineField(request, "id")
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		a := Approval{
			ID:        id,
			SessionID: firstNonEmpty(lineField(request, "session_id"), sessionID),
			Summary:   firstNonEmpty(SanitizeAnswerText(strField(request, "summary")), "Your agent wants to make a change."),
		}
		details, _ := request["details"].(map[string]any)
		delays, _ := details["publication_delay_warnings"].([]any)
		for _, delay := range delays {
			if text, _ := delay.(string); text != "" && !strings.Contains(strField(request, "summary"), text) {
				a.Warnings = append(a.Warnings, SanitizeAnswerText(text))
			}
		}
		// The server has the last word. Removing something and everything else is answered in the app.
		args, _ := request["args"].(map[string]any)
		forHere := strField(request, "tool") == "schedules" && firstNonEmpty(strField(args, "action"), strField(details, "action")) != "cancel"
		a.answerable = forHere && permitted
		inApp := "nswer it in the app: " + appLink(c.backendURL, "/chats/"+url.PathEscape(a.SessionID))
		switch {
		case a.answerable:
			a.HowToAnswer = "Run `laevitas chat approvals` in a terminal, or a" + inApp
		case forHere:
			a.HowToAnswer = "A" + inApp + signInAgain
		default:
			a.HowToAnswer = "A" + inApp
		}
		approvals = append(approvals, a)
	}
	return approvals
}

func (c *askClient) approvals(ctx context.Context) ([]Approval, error) {
	var requests []map[string]any
	if err := c.getList(ctx, "/assistant/approvals", "approvals", &requests); err != nil {
		return nil, err
	}
	return c.waiting(ctx, "", requests), nil
}

// askForEach shows each request and, where a person can answer, asks for a yes or no.
func (c *askClient) askForEach(ctx context.Context, approvals []Approval, opts Options) {
	for _, a := range approvals {
		fmt.Fprintln(opts.Out, "\nYour agent asks for your permission:")
		for _, line := range append(strings.Split(a.Summary, "\n"), a.Warnings...) {
			fmt.Fprintln(opts.Out, wrap("  "+line, opts.Width, "  "))
		}
		if !a.answerable || opts.Confirm == nil {
			fmt.Fprintln(opts.Out, a.HowToAnswer)
			continue
		}
		reply, err := opts.Confirm(approvalPrompt)
		if err != nil {
			reply = ""
		}
		switch strings.ToLower(strings.TrimSpace(reply)) {
		case "yes":
			fmt.Fprintln(opts.Out, c.decide(ctx, a, true))
		case "no":
			fmt.Fprintln(opts.Out, c.decide(ctx, a, false))
		default:
			fmt.Fprintln(opts.Out, "Nothing was done. "+a.HowToAnswer)
		}
	}
}

// keyboard asks a question and reads the typed line.
func keyboard(out io.Writer) func(string) (string, error) {
	typed := bufio.NewReader(os.Stdin)
	return func(prompt string) (string, error) {
		fmt.Fprint(out, prompt)
		return typed.ReadString('\n')
	}
}

// decide sends the answer and says what came of it.
func (c *askClient) decide(ctx context.Context, a Approval, approve bool) string {
	chat := appLink(c.backendURL, "/chats/"+url.PathEscape(a.SessionID))
	unknown := "It is not certain that this was done. Look in the app: " + chat
	resp, err := c.doRequest(ctx, http.MethodPost, "/assistant/approvals/"+url.PathEscape(a.ID), map[string]any{"approve": approve}, jsonBody)
	if err != nil {
		var refused *cmdutil.CLIError
		if errors.As(err, &refused) && refused.Code() == cmdutil.ErrCodeAskAuthRequired {
			return refused.Message + " " + refused.Suggestion
		}
		return unknown
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode == http.StatusForbidden:
		return "Nothing was done. Please answer this in the app: " + chat
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusConflict:
		return "This request is no longer waiting for an answer."
	case resp.StatusCode >= 500:
		return unknown
	case resp.StatusCode >= 400:
		return "Nothing was done. " + mapHTTPError(resp.StatusCode, body, "").Message
	}
	var decided struct{ Status, Result string }
	if json.Unmarshal(body, &decided) != nil {
		return unknown
	}
	switch decided.Status {
	case "approved":
		return "Done."
	case "declined":
		return "Refused. Nothing was changed."
	case "expired":
		return "This request was too old. Nothing was changed."
	case "failed":
		return "It did not work. " + termtext.Line(SanitizeAnswerText(decided.Result))
	}
	return unknown
}
