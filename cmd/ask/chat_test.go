//go:build !js

package ask

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// assistant is a small stand-in for the backend with two agents and one earlier chat.
type assistant struct {
	*httptest.Server
	requests []string
}

func newAssistant(t *testing.T) *assistant {
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
	t.Setenv("LAEVITAS_ACCESS_TOKEN", "user-jwt")
	a := &assistant{}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var sent struct {
			AgentID string `json:"agent_id"`
			Text    string `json:"text"`
		}
		_ = json.Unmarshal(body, &sent)
		request := strings.TrimSpace(r.Method + " " + r.URL.RequestURI() + " " + sent.AgentID + sent.Text)
		a.requests = append(a.requests, request)
		switch request {
		case "GET /assistant/agents":
			_, _ = fmt.Fprint(w, `{"agents":[{"id":"a1","name":"Analyst","role":"All markets","is_default":true},{"id":"a2","name":"Vol\u001b]0;x\u0007 desk","role":"","is_default":false}]}`)
		case "GET /assistant/sessions?limit=20":
			_, _ = fmt.Fprint(w, `{"sessions":[{"id":"s-old","agent_id":"a1","kind":"chat","channel":null,"title":"BTC\nfunding\u009b2J","last_activity_at":"2027-01-01T08:00:00.123456+00:00","status":"idle"}]}`)
		case "GET /assistant/sessions/s-old/messages":
			_, _ = fmt.Fprint(w, `{"messages":[{"role":"user","text":"Is funding high?"},{"role":"agent","text":"**No**, it is 0.01 %."}]}`)
		case "GET /assistant/credits":
			_, _ = fmt.Fprint(w, `{"enabled":true,"monthly_included":null,"free_starter_balance":100,"bought_balance":5000}`)
		case "GET /assistant/runs/r1/credits":
			_, _ = fmt.Fprint(w, `{"enabled":true,"run_id":"r1","credits":12,"settled":true}`)
		case "POST /assistant/sessions a2":
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprint(w, `{"id":"s-new"}`)
		case "POST /assistant/sessions/s-new/messages hello", "POST /assistant/sessions/s-old/messages and now?":
			w.Header().Set("Content-Type", "text/event-stream")
			send(w, `data: {"type":"run.started","run_id":"r1"}`, `data: {"type":"text.delta","text":"Answer to `+sent.Text+`"}`, `data: {"type":"run.finished","run_id":"r1","status":"done"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(a.Close)
	return a
}

func TestChat(t *testing.T) {
	server := newAssistant(t)
	var out, errOut bytes.Buffer
	chat := &conversation{opts: Options{BackendURL: server.URL, Out: &out, ErrOut: &errOut}}
	ctx := context.Background()
	if err := chat.start(ctx); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ line, shows, request string }{
		{"/agent", "  1  Analyst (this chat), All markets\n  2  Vol desk\n", "GET /assistant/agents"},
		{"/agent 7", "You have no such agent.", ""},
		{"/agent 2", "New chat with Vol desk.\n", ""},
		{"hello", "Answer to hello\n", "POST /assistant/sessions/s-new/messages hello"},
		{"/credits", "Free starter credits: 100 (assistant only)\nBought credits: 5,000 (assistant and API)\n", "GET /assistant/credits"},
		{"/open 1", "/chats lists them", ""},
		{"/chats", "  BTC funding\n", "GET /assistant/sessions?limit=20"},
		{"/open 1", "You › Is funding high?\n**No**, it is 0.01 %.\n", "GET /assistant/sessions/s-old/messages"},
		{"and now?", "Answer to and now?\n", "POST /assistant/sessions/s-old/messages and now?"},
		{"/delete", "There is no command /delete.", ""},
		{"", "", ""},
	} {
		out.Reset()
		server.requests = nil
		if !chat.handle(ctx, step.line) {
			t.Fatalf("%q left the chat", step.line)
		}
		if !strings.Contains(out.String(), step.shows) {
			t.Errorf("%q shows %q, want %q", step.line, out.String(), step.shows)
		}
		last := ""
		for _, request := range server.requests {
			if request != "GET /assistant/runs/r1/credits" {
				last = request
			}
		}
		if last != step.request {
			t.Errorf("%q asks for %q, want %q", step.line, last, step.request)
		}
	}
	if cost := "\nThis answer cost 12 credits.\n"; errOut.String() != cost+cost {
		t.Errorf("beside the answers: %q", errOut.String())
	}
	for _, line := range []string{"/quit", "exit", "QUIT"} {
		if chat.handle(ctx, line) {
			t.Errorf("%q must leave the chat", line)
		}
	}
}

func TestChatStaysOpenAfterAnError(t *testing.T) {
	server := newAssistant(t)
	var errOut bytes.Buffer
	chat := &conversation{opts: Options{BackendURL: server.URL, Out: io.Discard, ErrOut: &errOut}, sessionID: "s-gone"}
	if !chat.handle(context.Background(), "hello") || errOut.Len() == 0 {
		t.Fatalf("the chat must go on and say what failed, got %q", errOut.String())
	}
}

func TestChatNeedsATerminalAndListsDoNot(t *testing.T) {
	server := newAssistant(t)
	t.Setenv("LAEVITAS_AGENT", "1")
	if err := ChatCmd.RunE(ChatCmd, nil); err == nil || len(server.requests) > 0 {
		t.Fatalf("err = %v, requests = %v", err, server.requests)
	}
	client, err := connect(context.Background(), Options{BackendURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	chats, err := client.latestChats(context.Background(), "", chatsShown)
	if err != nil || len(chats) != 1 || chats[0].Title != "BTC funding" || !slices.Contains(server.requests, "GET /assistant/sessions?limit=20") {
		t.Fatalf("chats = %+v, err = %v", chats, err)
	}
}

func TestPastedTextIsOneMessage(t *testing.T) {
	typed := pastedText{io.NopCloser(strings.NewReader("first\r\nsecond\nthird\r"))}
	got, err := io.ReadAll(typed)
	if err != nil || string(got) != "first  second third\r" {
		t.Fatalf("got %q, err %v", got, err)
	}
}
