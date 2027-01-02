package ask

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func send(w http.ResponseWriter, events ...string) {
	for _, event := range events {
		_, _ = fmt.Fprint(w, event+"\n\n")
	}
	w.(http.Flusher).Flush()
}

// withoutCost is a backend that does not tell what an answer cost.
func withoutCost(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/credits") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		handler(w, r)
	}
}

// askAgainst runs one question against a backend that answers as handler does.
func askAgainst(t *testing.T, opts Options, handler http.HandlerFunc) (*AskResult, string, error) {
	t.Helper()
	t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
	t.Setenv("LAEVITAS_ACCESS_TOKEN", "user-jwt")
	server := httptest.NewServer(withoutCost(handler))
	defer server.Close()
	var out bytes.Buffer
	opts.Question, opts.SessionID, opts.BackendURL, opts.Out = "q", "s1", server.URL, &out
	if opts.ErrOut == nil {
		opts.ErrOut = io.Discard
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := Run(ctx, opts)
	return res, out.String(), err
}

func TestStopReachesTheServer(t *testing.T) {
	stream := "POST /assistant/sessions/s1/messages"
	cancelRun := "POST /assistant/runs/r1/cancel"
	stopWaiting := "POST /assistant/sessions/s1/stop"
	started := "event: run.started\ndata: {\"run_id\":\"r1\"}"
	stoppedRun := "event: run.finished\ndata: {\"run_id\":\"r1\",\"status\":\"cancelled\",\"text\":\"half an answer\"}"

	for name, c := range map[string]struct {
		before, after []string // events before and after the stop has arrived
		stopBy        string   // the call that stops it
		refuseWaiting bool
	}{
		"while it answers": {before: []string{started}, after: []string{stoppedRun}, stopBy: cancelRun},
		"while it waits in line": {
			before: []string{"event: run.queued\ndata: {\"place\":2,\"text\":\"2 questions are ahead of yours.\"}"},
			after:  []string{"event: error\ndata: {\"code\":\"withdrawn\",\"message\":\"Taken out of the line.\"}"},
			stopBy: stopWaiting,
		},
	} {
		t.Run(name, func(t *testing.T) {
			stop, arrived := make(chan struct{}), make(chan struct{})
			res, out, err := askAgainst(t, Options{Stop: stop}, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case stream:
					w.Header().Set("Content-Type", "text/event-stream")
					send(w, c.before...)
					time.Sleep(50 * time.Millisecond) // the tool has read them
					close(stop)
					<-arrived
					send(w, c.after...)
				case c.stopBy:
					close(arrived)
					_, _ = fmt.Fprint(w, `{}`)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != statusStopped || out != "" {
				t.Errorf("status %q, output %q", res.Status, out)
			}
		})
	}

	t.Run("before anything was sent", func(t *testing.T) {
		stop := make(chan struct{})
		close(stop)
		res, _, err := askAgainst(t, Options{Stop: stop}, func(_ http.ResponseWriter, r *http.Request) {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		})
		if err != nil || res.Status != statusStopped {
			t.Fatalf("res=%+v err=%v", res, err)
		}
	})

	t.Run("before the answer begins, when the waiting line cannot be left", func(t *testing.T) {
		stop, asked, arrived := make(chan struct{}), make(chan struct{}), make(chan struct{})
		res, _, err := askAgainst(t, Options{Stop: stop}, func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case stream:
				w.Header().Set("Content-Type", "text/event-stream")
				send(w, ": ping")
				close(stop)
				<-asked
				send(w, started)
				<-arrived
				send(w, stoppedRun)
			case stopWaiting:
				w.WriteHeader(http.StatusForbidden)
				_, _ = fmt.Fprint(w, `{"code":"insufficient_scope"}`)
				close(asked)
			case cancelRun:
				close(arrived)
			}
		})
		if err != nil || res.Status != statusStopped {
			t.Fatalf("res=%+v err=%v", res, err)
		}
	})
}

func TestBrokenOrSilentStreamIsPickedUp(t *testing.T) {
	delays, limit := resumeDelays, silenceLimit
	resumeDelays, silenceLimit = []time.Duration{0, 0}, 200*time.Millisecond
	defer func() { resumeDelays, silenceLimit = delays, limit }()

	var resumedAfter []string
	res, out, err := askAgainst(t, Options{}, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			resumedAfter = append(resumedAfter, r.URL.Query().Get("after"))
		}
		switch len(resumedAfter) {
		case 0: // longer than the limit, but never silent for that long; then cut off
			w.Header().Set("Content-Type", "text/event-stream")
			send(w, "id: 1.0\nevent: run.started\ndata: {\"run_id\":\"r1\"}")
			for range 4 {
				time.Sleep(100 * time.Millisecond)
				send(w, ": ping")
			}
			send(w, "id: 1.1\nevent: text.delta\ndata: {\"text\":\"First line.\\nSecond \"}")
		case 1: // the server restarts
			w.WriteHeader(http.StatusBadGateway)
		case 2: // silence
			w.Header().Set("Content-Type", "text/event-stream")
			send(w, "id: 1.2\nevent: text.delta\ndata: {\"text\":\"line.\"}", "id: 1.3\nevent: run.finished\ndata: {\"run_id\":\"r1\",\"status\":\"done\"}")
			<-r.Context().Done()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := "First line.\nSecond line.\n"; out != want || res.Answer != strings.TrimSpace(want) {
		t.Errorf("output %q, answer %q", out, res.Answer)
	}
	if got := strings.Join(resumedAfter, ","); got != "1.1,1.1" {
		t.Errorf("picked up after %q", got)
	}
}

func TestLostStreamSaysWhereTheAnswerWillBe(t *testing.T) {
	delays := resumeDelays
	resumeDelays = []time.Duration{0}
	defer func() { resumeDelays = delays }()
	_, _, err := askAgainst(t, Options{}, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		send(w, "event: run.started\ndata: {\"run_id\":\"r1\"}")
	})
	if err == nil || !strings.Contains(err.Error(), "lost before the answer was complete") {
		t.Fatalf("err = %v", err)
	}
}

func TestUnsavedDeskIsNotCalledSaved(t *testing.T) {
	res, out, err := askAgainst(t, Options{}, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		send(w,
			"event: dashboard.ops\ndata: {\"ops\":[{\"op\":\"add\"}]}",
			"event: text.delta\ndata: {\"text\":\"Your Desk is ready.\"}",
			"event: run.finished\ndata: {\"status\":\"done\",\"text\":\"Your CLI changes were not saved.\",\"desk_save_failed\":true}")
	})
	if err != nil {
		t.Fatal(err)
	}
	if out != "Your Desk is ready.\nYour CLI changes were not saved.\n" || res.Answer != "Your CLI changes were not saved." {
		t.Errorf("output %q, answer %q", out, res.Answer)
	}
}

func TestPageFitsTheTerminal(t *testing.T) {
	render := func(width int, pieces ...string) string {
		var out bytes.Buffer
		p := &page{out: &out, width: width, backendURL: "https://be.devitas.ch"}
		for _, piece := range pieces {
			p.write(piece)
		}
		p.end()
		return out.String()
	}
	for name, c := range map[string]struct {
		width  int
		pieces []string
		want   string
	}{
		"text, lists and links": {40,
			[]string{"## Funding\nThe **highest** rate is on `bybit`, see [Perps](/crypto/perpetuals) and [this](https://evil.example).\n- one two three four five six seven eight nine"},
			"Funding\nThe highest rate is on bybit, see Perps\n(https://app.devitas.ch/crypto/perpetuals)\nand this.\n- one two three four five six seven\n  eight nine\n"},
		"table in pieces": {40,
			[]string{"| Venue | Fund", "ing |\n|---|---:|\n| Binance | 0.01 % |\n| OKX | -", " |\nDone."},
			"Venue    Funding\n----------------\nBinance  0.01 %\nOKX      -\nDone.\n"},
		"table too wide": {24,
			[]string{"| Venue | Funding now | A year |\n|---|---|---|\n| Binance | 0.01 % | 10.95 % |\n| OKX | 0.02 % | 21.90 % |\n"},
			"Binance\n  Funding now: 0.01 %\n  A year: 10.95 %\n\nOKX\n  Funding now: 0.02 %\n  A year: 21.90 %\n"},
		"code": {20, []string{"```python\nprint('a | b')  # a long line stays whole\n```"}, "  print('a | b')  # a long line stays whole\n"},
		"pipe": {0, []string{"| a | b |\n|---|---|\n**x**"}, "| a | b |\n|---|---|\n**x**\n"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := render(c.width, c.pieces...); got != c.want {
				t.Errorf("got\n%s\nwant\n%s", got, c.want)
			}
		})
	}
}

func TestRunningTimeStandsBelowTheStepsAndLeavesWithTheAnswer(t *testing.T) {
	var out bytes.Buffer
	p := &progress{out: &out, live: true, started: time.Now().Add(-75 * time.Second)}
	p.line("· Reading funding...")
	p.line("· Comparing exchanges...")
	p.pause()
	p.draw() // a late tick
	time := "\r\x1b[K  Working, 1 min 15 s\r\x1b[K"
	if want := "· Reading funding...\n" + time + "· Comparing exchanges...\n" + time; out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}
