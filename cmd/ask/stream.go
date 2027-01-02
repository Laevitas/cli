package ask

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/laevitas/cli/internal/cmdutil"
	"github.com/laevitas/cli/internal/termtext"
)

// statusStopped is how a run ends that the user stopped.
const statusStopped = "cancelled"

// The backend sends a sign of life every 15 seconds while an answer is on its way.
var silenceLimit = time.Minute

// How long to wait before each try to pick up a stream that broke off. The answer goes on meanwhile.
var resumeDelays = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second}

var eventIDPattern = regexp.MustCompile(`^[\w.:-]{1,64}$`)

// StopOnInterrupt turns the first Ctrl+C into a request to stop the answer. The second one leaves.
func StopOnInterrupt() (stop <-chan struct{}, release func()) {
	signals, asked, done := make(chan os.Signal, 2), make(chan struct{}), make(chan struct{})
	signal.Notify(signals, os.Interrupt)
	go func() {
		select {
		case <-signals:
			close(asked)
		case <-done:
			return
		}
		select {
		case <-signals:
			fmt.Fprintln(os.Stderr)
			os.Exit(130)
		case <-done:
		}
	}()
	return asked, func() {
		signal.Stop(signals)
		close(done)
	}
}

// turn is one message and the answer to it, read from the event stream.
type turn struct {
	client     *askClient
	res        *AskResult
	page       *page // nil with -o json
	progress   *progress
	stepByCall map[string]int

	lastEvent string // where to pick up a broken stream
	queued    string // the last sentence about waiting in line
	answer    strings.Builder
	finished  bool
	refused   error // the server's own "no": trying again would not help
	deskMade  bool
	deskURL   string
	requests  []map[string]any // what the agent wants to do once the user says yes

	mu      sync.Mutex // guards what the stopping goroutine shares
	runID   string     // the answer under way, "" before and after
	stopped bool
}

// stopWhenAsked stops the answer on the server. Leaving the stream alone would not:
// the assistant goes on, and uses credits, whether or not anyone listens.
func (t *turn) stopWhenAsked(ctx context.Context, asked <-chan struct{}, done <-chan struct{}, client askClient) {
	select {
	case <-done:
		return
	case <-asked:
	}
	t.mu.Lock()
	t.stopped = true
	runID := t.runID
	t.mu.Unlock()
	t.progress.line("Stopping the answer. Press Ctrl+C again to leave.")
	if runID != "" {
		client.stopRun(ctx, runID)
		return
	}
	// It may still wait in line. If it has just begun, begin() stops it.
	_ = client.post(ctx, "/assistant/sessions/"+url.PathEscape(t.res.SessionID)+"/stop")
}

// begin notes the run under way and stops it if the user asked before it had begun.
func (t *turn) begin(ctx context.Context, runID string) {
	t.mu.Lock()
	t.runID = runID
	stop := t.stopped && runID != ""
	t.mu.Unlock()
	if stop {
		t.client.stopRun(ctx, runID)
	}
}

func (c *askClient) stopRun(ctx context.Context, runID string) {
	_ = c.post(ctx, "/assistant/runs/"+url.PathEscape(runID)+"/cancel")
}

func (c *askClient) post(ctx context.Context, path string) error {
	resp, err := c.doRequest(ctx, http.MethodPost, path, map[string]any{}, jsonBody)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return mapHTTPError(resp.StatusCode, body, resp.Header.Get("WWW-Authenticate"))
	}
	return nil
}

// follow reads the answer to its end. A stream that breaks off is picked up where it stopped.
func (t *turn) follow(ctx context.Context, open func(context.Context) (*http.Response, error)) error {
	for try := 0; ; try++ {
		err := t.read(ctx, open)
		if t.refused != nil {
			return t.refused
		}
		if t.finished {
			return nil
		}
		// Before the first event there is nothing to pick up. Later only a lost sign-in or plan is final.
		var failed *cmdutil.CLIError
		if errors.As(err, &failed) && (try == 0 || failed.Code() != cmdutil.ErrCodeAskStreamError) {
			return failed
		}
		if ctx.Err() != nil || try == len(resumeDelays) {
			return &cmdutil.CLIError{
				CodeStr:    cmdutil.ErrCodeAskStreamError,
				Message:    "The connection to the assistant was lost before the answer was complete.",
				Suggestion: "The answer may still arrive in the chat: " + appLink(t.client.backendURL, "/chats/"+url.PathEscape(t.res.SessionID)),
			}
		}
		select {
		case <-time.After(resumeDelays[try]):
		case <-ctx.Done():
		}
		path := "/assistant/sessions/" + url.PathEscape(t.res.SessionID) + "/events"
		if t.lastEvent != "" {
			path += "?after=" + url.QueryEscape(t.lastEvent)
		}
		open = func(ctx context.Context) (*http.Response, error) {
			return t.client.doRequest(ctx, http.MethodGet, path, nil, eventStream)
		}
	}
}

// read handles one stream until it ends, is refused or falls silent.
func (t *turn) read(ctx context.Context, open func(context.Context) (*http.Response, error)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	silence := time.AfterFunc(silenceLimit, cancel)
	defer silence.Stop()

	resp, err := open(ctx)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return mapHTTPError(resp.StatusCode, body, resp.Header.Get("WWW-Authenticate"))
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") {
		return t.readJSON(resp.Body)
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var name, id string
	var data []string
	for scanner.Scan() {
		silence.Reset(silenceLimit)
		line := scanner.Text()
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch {
		case line == "":
			if err := t.handle(ctx, name, strings.Join(data, "\n")); err != nil {
				return err
			}
			if eventIDPattern.MatchString(id) {
				t.lastEvent = id
			}
			name, id, data = "", "", nil
		case field == "event":
			name = strings.TrimSpace(value)
		case field == "id":
			id = value
		case field == "data":
			data = append(data, value)
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return t.handle(ctx, name, strings.Join(data, "\n"))
}

// readJSON takes an answer that came whole instead of as a stream.
func (t *turn) readJSON(body io.Reader) error {
	var obj map[string]any
	if err := json.NewDecoder(io.LimitReader(body, 4<<20)).Decode(&obj); err != nil {
		return &cmdutil.CLIError{CodeStr: cmdutil.ErrCodeAskStreamError, Message: "Invalid JSON response from assistant."}
	}
	t.finish(obj)
	return nil
}

func (t *turn) handle(ctx context.Context, name, data string) error {
	var obj map[string]any
	if json.Unmarshal([]byte(data), &obj) != nil {
		return nil
	}
	switch firstNonEmpty(name, strField(obj, "event"), strField(obj, "type")) {
	case "run.queued":
		if text := termtext.Line(SanitizeAnswerText(strField(obj, "text"))); text != t.queued {
			t.queued = text
			t.note("· " + text)
		}
	case "run.started":
		t.finished = false
		t.answer.Reset()
		t.res.RunID = firstNonEmpty(lineField(obj, "run_id"), lineField(obj, "id"), t.res.RunID)
		t.res.AgentID = firstNonEmpty(lineField(obj, "agent_id"), t.res.AgentID)
		t.begin(ctx, t.res.RunID)
	case "tool.started":
		label, detail := SanitizeStep(strField(obj, "name"), strField(obj, "label"), strField(obj, "detail"))
		t.stepByCall[strField(obj, "call_id")] = len(t.res.Steps)
		t.res.Steps = append(t.res.Steps, AskStep{Label: label, Detail: detail, Status: "running"})
		if detail != "" {
			label += " (" + detail + ")"
		}
		t.note("· " + label + "...")
	case "tool.finished":
		status := firstNonEmpty(lineField(obj, "status"), "completed")
		if step, ok := t.stepByCall[strField(obj, "call_id")]; ok {
			t.res.Steps[step].Status = status
		} else {
			label, _ := SanitizeStep(strField(obj, "name"), strField(obj, "label"), "")
			t.res.Steps = append(t.res.Steps, AskStep{Label: label, Status: status})
		}
	case "approval.required":
		t.requests = append(t.requests, obj)
	case "dashboard.ops":
		t.deskMade = true
		t.addLinks(obj)
	case "text.delta":
		// It may be only a space or a line break.
		piece := cmp.Or(strField(obj, "text"), strField(obj, "delta"), strField(obj, "content"))
		t.answer.WriteString(piece)
		if t.page != nil {
			t.progress.pause()
			t.page.write(piece)
		}
	case "run.finished":
		t.finish(obj)
	case "error":
		code := strField(obj, "code")
		if code == "withdrawn" { // stopped while it waited in line
			t.res.Status, t.finished = statusStopped, true
			return nil
		}
		t.refused = mapStreamError(code, firstNonEmpty(strField(obj, "message"), strField(obj, "error"), "Assistant stream returned an error."))
		return t.refused
	}
	return nil
}

func (t *turn) finish(obj map[string]any) {
	t.finished = true
	t.mu.Lock()
	t.runID = ""
	t.mu.Unlock()
	t.res.RunID = firstNonEmpty(lineField(obj, "run_id"), t.res.RunID)
	t.res.Status = firstNonEmpty(lineField(obj, "status"), "done")
	t.addLinks(obj)
	t.deskURL = firstNonEmpty(appLink(t.client.backendURL, strField(obj, "desk_url")), t.deskURL)

	text := firstNonEmpty(strField(obj, "text"), strField(obj, "answer"), t.answer.String())
	t.res.Answer = SanitizeAnswerText(text)
	unsaved, _ := obj["desk_save_failed"].(bool)
	t.deskMade = t.deskMade && !unsaved
	if t.page == nil || t.res.Status == statusStopped {
		return
	}
	t.progress.pause()
	t.page.end()
	if t.answer.Len() == 0 || unsaved { // otherwise it was shown piece by piece
		t.page.write(text)
		t.page.end()
	}
}

func (t *turn) addLinks(obj map[string]any) {
	for _, link := range extractPanelLinks(t.client.backendURL, obj) {
		t.res.PanelLinks = appendUnique(t.res.PanelLinks, link)
	}
}

// showLinks says where to see what a terminal cannot draw.
func (t *turn) showLinks() {
	if t.page == nil || t.res.Status == statusStopped {
		return
	}
	links := t.res.PanelLinks
	switch {
	case t.deskURL != "":
		links = []string{t.deskURL} // it holds every panel
	case len(links) == 0 && t.deskMade:
		links = []string{appLink(t.client.backendURL, "/chats/"+url.PathEscape(t.res.SessionID))}
	case len(links) == 0:
		return
	}
	t.page.raw("\nA terminal cannot draw charts. Open them here:\n")
	for _, link := range links {
		t.page.raw("  " + link + "\n")
	}
}

// note prints a line about the work, apart from the answer itself.
func (t *turn) note(line string) {
	if t.page != nil {
		t.progress.line(line)
	}
}
