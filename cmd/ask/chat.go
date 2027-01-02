//go:build !js

package ask

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/chzyer/readline"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/laevitas/cli/internal/cmdutil"
	"github.com/laevitas/cli/internal/output"
)

const (
	chatsShown    = 20
	messagesShown = 6 // when an earlier chat is opened
)

const chatHelp = `Inside the chat:
  /agent     list your agents; /agent 2 starts a new chat with the second one
  /new       start a new chat
  /chats     list your latest chats; /open 3 goes on with the third one
  /approvals answer what your agents ask permission for
  /credits   show your credits
  /help      show this list
  /quit      leave`

var chatFlags struct {
	AgentID    string
	SessionID  string
	BackendURL string
	Limit      int
}

// ChatCmd is `laevitas chat`: the conversation of `laevitas ask`, kept open.
var ChatCmd = &cobra.Command{
	Use:   "chat",
	Short: "Chat with your Laevitas agents",
	Long: `Open a conversation with one of your Laevitas agents. You see each step and the
time that has passed while the agent works, then the checked answer.

Ctrl+C stops the answer, also on the server. Ctrl+C at the prompt leaves.

` + chatHelp + `

The chats are those of the app: you can go on here with one you began there.
When an agent wants to create or change an alert or automation, you are asked
here. Nothing is done before you type yes.
A terminal cannot draw charts or Desks; you get a link that opens them.`,
	Example: `  laevitas chat
  laevitas chat --session <chat_id>
  laevitas chat agents
  laevitas chat list -o json
  laevitas chat approvals`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if err := cmdutil.RequireTTY("`laevitas chat`", `Ask one question instead: laevitas ask "What is BTC perp funding right now?" -o json`); err != nil {
			return err
		}
		return runChat(cmd.Context(), chatOptions(cmd))
	},
}

var chatAgentsCmd = &cobra.Command{
	Use:     "agents",
	Short:   "List your agents",
	Example: "  laevitas chat agents\n  laevitas chat agents -o json",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		client, err := connect(cmd.Context(), chatOptions(cmd))
		if err != nil {
			return err
		}
		agents, err := client.agents(cmd.Context())
		if err != nil {
			return err
		}
		if cmdutil.MustPrinter().Format == output.FormatJSON {
			return writeJSON(cmd.OutOrStdout(), "laevitas chat agents", map[string]any{"agents": agents})
		}
		rows := [][]string{{"Agent", "Role", "ID"}}
		for _, agent := range agents {
			name := agent.Name
			if agent.IsDefault {
				name += " (default)"
			}
			rows = append(rows, []string{name, agent.Role, agent.ID})
		}
		_, err = fmt.Fprint(cmd.OutOrStdout(), layTable(rows, tableWidth()))
		return err
	},
}

var chatListCmd = &cobra.Command{
	Use:     "list",
	Short:   "List your chats, the latest first",
	Example: "  laevitas chat list\n  laevitas chat list --agent <agent_id> --limit 50 -o json",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		client, err := connect(cmd.Context(), chatOptions(cmd))
		if err != nil {
			return err
		}
		chats, err := client.latestChats(cmd.Context(), chatFlags.AgentID, chatFlags.Limit)
		if err != nil {
			return err
		}
		if cmdutil.MustPrinter().Format == output.FormatJSON {
			return writeJSON(cmd.OutOrStdout(), "laevitas chat list", map[string]any{"chats": chats})
		}
		if len(chats) == 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "You have no chats yet. Start one with: laevitas chat")
			return nil
		}
		rows := [][]string{{"Last message", "Chat", "ID"}}
		for _, chat := range chats {
			rows = append(rows, []string{when(chat.LastActivityAt), clip(chat.Title, 30), chat.ID})
		}
		_, err = fmt.Fprint(cmd.OutOrStdout(), layTable(rows, tableWidth()))
		return err
	},
}

var chatApprovalsCmd = &cobra.Command{
	Use:   "approvals",
	Short: "Answer what your agents ask permission for",
	Long: `Show the alerts and automations your agents want to create or change, and answer
yes or no to each. Without a terminal or with -o json they are only listed:
nothing is ever approved without a person.

Removing something, and any other request, is answered in the app.`,
	Example: "  laevitas chat approvals\n  laevitas chat approvals -o json",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		opts := chatOptions(cmd)
		client, err := connect(cmd.Context(), opts)
		if err != nil {
			return err
		}
		approvals, err := client.approvals(cmd.Context())
		if err != nil {
			return err
		}
		if cmdutil.MustPrinter().Format == output.FormatJSON {
			if approvals == nil {
				approvals = []Approval{}
			}
			return writeJSON(cmd.OutOrStdout(), "laevitas chat approvals", map[string]any{"approvals": approvals})
		}
		if len(approvals) == 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "Nothing waits for your answer.")
			return nil
		}
		opts.Width = output.TerminalWidth()
		if cmdutil.RequireTTY("approvals", "") == nil {
			opts.Confirm = keyboard(cmd.OutOrStdout())
		}
		client.askForEach(cmd.Context(), approvals, opts)
		return nil
	},
}

func init() {
	ChatCmd.AddCommand(chatAgentsCmd, chatListCmd, chatApprovalsCmd)
	ChatCmd.PersistentFlags().StringVar(&chatFlags.BackendURL, "backend-url", "", "Override backend URL (default https://be.laevitas.ch or LAEVITAS_BACKEND_URL)")
	ChatCmd.Flags().StringVar(&chatFlags.AgentID, "agent", "", "ID or name of the agent to chat with (defaults to your default agent)")
	ChatCmd.Flags().StringVar(&chatFlags.SessionID, "session", "", "ID of an earlier chat to go on with")
	chatListCmd.Flags().StringVar(&chatFlags.AgentID, "agent", "", "Only chats with this agent ID")
	chatListCmd.Flags().IntVar(&chatFlags.Limit, "limit", chatsShown, "How many chats to list, 1 to 100")
}

func chatOptions(cmd *cobra.Command) Options {
	return Options{
		AgentID:    strings.TrimSpace(chatFlags.AgentID),
		SessionID:  strings.TrimSpace(chatFlags.SessionID),
		BackendURL: chatFlags.BackendURL,
		Live:       term.IsTerminal(int(os.Stderr.Fd())),
		Out:        cmd.OutOrStdout(),
		ErrOut:     cmd.ErrOrStderr(),
	}
}

// tableWidth is the width for our own lists. Without a terminal each row stays one line.
func tableWidth() int {
	if width := output.TerminalWidth(); width > 0 {
		return width
	}
	return 1 << 20
}

func (c *askClient) latestChats(ctx context.Context, agentID string, limit int) ([]Chat, error) {
	query := url.Values{"limit": {strconv.Itoa(min(max(limit, 1), 100))}}
	if agentID != "" {
		query.Set("agent_id", agentID)
	}
	return c.chats(ctx, query)
}

// conversation is the state of an open `laevitas chat`.
type conversation struct {
	opts      Options
	agents    []Agent
	agent     Agent
	sessionID string // "" until the first message of a new chat
	listed    []Chat // what the numbers of /open mean
}

func runChat(ctx context.Context, opts Options) error {
	chat := &conversation{opts: opts}
	if err := chat.start(ctx); err != nil {
		return err
	}
	prompt, err := readline.NewEx(&readline.Config{
		Prompt:          "\033[1mYou\033[0m \033[2m›\033[0m ",
		InterruptPrompt: "^C",
		EOFPrompt:       "/quit",
		Stdin:           pastedText{readline.NewCancelableStdin(readline.Stdin)},
	})
	if err != nil {
		return fmt.Errorf("opening the chat prompt: %w", err)
	}
	defer prompt.Close()
	chat.opts.Confirm = func(question string) (string, error) {
		defer prompt.SetPrompt(prompt.Config.Prompt)
		prompt.SetPrompt(question)
		return prompt.Readline()
	}

	for {
		line, err := prompt.Readline()
		if errors.Is(err, readline.ErrInterrupt) && line != "" {
			continue // clears what was typed
		}
		if err != nil || !chat.handle(ctx, strings.TrimSpace(line)) {
			chat.print("Bye!")
			return nil
		}
	}
}

// pastedText turns the line breaks inside a pasted text into spaces. Otherwise every
// line of it would be sent, and paid for, as a question of its own.
type pastedText struct{ io.ReadCloser }

func (r pastedText) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	for i := 0; i < n-1; i++ {
		if p[i] == '\r' || p[i] == '\n' {
			p[i] = ' '
		}
	}
	return n, err
}

// start finds the agent and, with --session, the earlier chat.
func (c *conversation) start(ctx context.Context) error {
	client, err := connect(ctx, c.opts)
	if err != nil {
		return err
	}
	if c.agents, err = client.agents(ctx); err != nil {
		return err
	}
	c.agent = defaultAgent(c.agents)
	if c.opts.AgentID != "" {
		agent, ok := c.findAgent(c.opts.AgentID)
		if !ok {
			return &cmdutil.CLIError{
				CodeStr:    cmdutil.ErrCodeInvalidArgs,
				Message:    "You have no agent with this ID or name.",
				Suggestion: "List your agents with: laevitas chat agents",
			}
		}
		c.agent = agent
	}
	if c.opts.SessionID != "" {
		if err := c.open(ctx, client, Chat{ID: c.opts.SessionID, AgentID: c.agent.ID}); err != nil {
			return err
		}
		c.print("You go on with this chat. /help shows what you can do, /quit leaves.")
		return nil
	}
	c.print("You are chatting with %s. /help shows what you can do, /quit leaves.", c.agent.Name)
	return nil
}

func (c *conversation) print(format string, args ...any) {
	fmt.Fprintf(c.opts.Out, format+"\n", args...)
}

// findAgent takes a number from the list, an ID or a name.
func (c *conversation) findAgent(choice string) (Agent, bool) {
	if n, err := strconv.Atoi(choice); err == nil && n >= 1 && n <= len(c.agents) {
		return c.agents[n-1], true
	}
	for _, agent := range c.agents {
		if agent.ID == choice || strings.EqualFold(agent.Name, choice) {
			return agent, true
		}
	}
	return Agent{}, false
}

// handle does what one typed line asks for. It returns false when the user leaves.
func (c *conversation) handle(ctx context.Context, line string) bool {
	command, rest, _ := strings.Cut(line, " ")
	rest = strings.TrimSpace(rest)
	var err error
	switch strings.ToLower(command) {
	case "":
	case "/quit", "/exit":
		return false
	case "/help", "/":
		c.print("%s", chatHelp)
	case "/new":
		c.begin(c.agent)
	case "/agent", "/agents":
		err = c.chooseAgent(ctx, rest)
	case "/chats":
		err = c.listChats(ctx)
	case "/approvals":
		err = c.answerApprovals(ctx)
	case "/credits":
		err = c.showCredits(ctx)
	case "/open":
		err = c.openListed(ctx, rest)
	default:
		switch {
		case strings.EqualFold(line, "quit"), strings.EqualFold(line, "exit"):
			return false
		case strings.HasPrefix(line, "/"):
			c.print("There is no command %s. /help shows the list.", command)
		default:
			err = c.say(ctx, line)
		}
	}
	if err != nil {
		c.showError(err)
	}
	return true
}

func (c *conversation) showError(err error) {
	fmt.Fprintln(c.opts.ErrOut, err)
	var explained *cmdutil.CLIError
	if errors.As(err, &explained) && explained.Suggestion != "" {
		fmt.Fprintln(c.opts.ErrOut, explained.Suggestion)
	}
}

func (c *conversation) begin(agent Agent) {
	c.agent, c.sessionID = agent, ""
	c.print("New chat with %s.", agent.Name)
}

func (c *conversation) chooseAgent(ctx context.Context, choice string) error {
	if choice != "" {
		if agent, ok := c.findAgent(choice); ok {
			c.begin(agent)
		} else {
			c.print("You have no such agent. /agent lists them.")
		}
		return nil
	}
	client, err := connect(ctx, c.opts)
	if err != nil {
		return err
	}
	agents, err := client.agents(ctx)
	if err != nil {
		return err
	}
	c.agents = agents
	for i, agent := range agents {
		line := fmt.Sprintf("%3d  %s", i+1, agent.Name)
		if agent.ID == c.agent.ID {
			line += " (this chat)"
		}
		if agent.Role != "" {
			line += ", " + agent.Role
		}
		c.print("%s", clip(line, 78))
	}
	c.print("Choose one with /agent and its number. That starts a new chat.")
	return nil
}

func (c *conversation) listChats(ctx context.Context) error {
	client, err := connect(ctx, c.opts)
	if err != nil {
		return err
	}
	chats, err := client.latestChats(ctx, "", chatsShown)
	if err != nil {
		return err
	}
	c.listed = chats
	if len(chats) == 0 {
		c.print("You have no earlier chats.")
		return nil
	}
	for i, chat := range chats {
		c.print("%3d  %s  %s", i+1, when(chat.LastActivityAt), clip(chat.Title, 55))
	}
	c.print("Go on with one: /open and its number.")
	return nil
}

func (c *conversation) showCredits(ctx context.Context) error {
	client, err := connect(ctx, c.opts)
	if err != nil {
		return err
	}
	credits, err := client.credits(ctx)
	if err != nil {
		return err
	}
	c.print("%s", strings.Join(credits.lines(), "\n"))
	return nil
}

func (c *conversation) answerApprovals(ctx context.Context) error {
	client, err := connect(ctx, c.opts)
	if err != nil {
		return err
	}
	approvals, err := client.approvals(ctx)
	if err != nil {
		return err
	}
	if len(approvals) == 0 {
		c.print("Nothing waits for your answer.")
		return nil
	}
	opts := c.opts
	opts.Width = output.TerminalWidth()
	client.askForEach(ctx, approvals, opts)
	return nil
}

func (c *conversation) openListed(ctx context.Context, choice string) error {
	n, err := strconv.Atoi(choice)
	if err != nil || n < 1 || n > len(c.listed) {
		c.print("Say which one: /chats lists them, then /open 1 opens the first.")
		return nil
	}
	client, err := connect(ctx, c.opts)
	if err != nil {
		return err
	}
	return c.open(ctx, client, c.listed[n-1])
}

// open goes on with an earlier chat and shows how it ended.
func (c *conversation) open(ctx context.Context, client *askClient, chat Chat) error {
	var messages []struct {
		Role string `json:"role"`
		Text string `json:"text"`
	}
	if err := client.getList(ctx, "/assistant/sessions/"+url.PathEscape(chat.ID)+"/messages", "messages", &messages); err != nil {
		var refused *cmdutil.CLIError
		if errors.As(err, &refused) && refused.Code() == cmdutil.ErrCodeAskUnavailable {
			return &cmdutil.CLIError{
				CodeStr:    cmdutil.ErrCodeInvalidArgs,
				Message:    "This chat was not found.",
				Suggestion: "List your chats with: laevitas chat list",
			}
		}
		return err
	}
	c.sessionID = chat.ID
	if agent, ok := c.findAgent(chat.AgentID); ok {
		c.agent = agent
	}
	if hidden := len(messages) - messagesShown; hidden > 0 {
		c.print("(%d earlier messages are not shown.)", hidden)
		messages = messages[hidden:]
	}
	answer := page{out: c.opts.Out, width: output.TerminalWidth(), backendURL: client.backendURL}
	for _, message := range messages {
		if message.Role != "agent" {
			c.print("You › %s", oneLine(message.Text))
			continue
		}
		answer.write(message.Text)
		answer.end()
		c.print("")
	}
	return nil
}

// say sends a message and prints the answer.
func (c *conversation) say(ctx context.Context, text string) error {
	stop, release := StopOnInterrupt()
	release = sync.OnceFunc(release)
	defer release()
	// A fresh client for each message: a chat may stay open longer than a sign-in lasts.
	client, err := connect(ctx, c.opts)
	if err != nil {
		return err
	}
	if c.sessionID == "" {
		if c.sessionID, err = client.createSession(ctx, c.agent.ID, true); err != nil {
			return err
		}
	}
	opts := c.opts
	opts.Question, opts.Stop, opts.Width = text, stop, output.TerminalWidth()
	if confirm := opts.Confirm; confirm != nil {
		opts.Confirm = func(question string) (string, error) {
			release()
			return confirm(question)
		}
	}
	res, err := client.sendMessageAndStream(ctx, c.sessionID, c.agent.ID, opts)
	if err != nil {
		return err
	}
	client.remember(res)
	if res.Status == statusStopped {
		c.print("Stopped.")
	}
	c.print("")
	return nil
}

func when(at time.Time) string {
	if at.IsZero() {
		return strings.Repeat(" ", 12)
	}
	return at.Local().Format("02 Jan 15:04")
}

func clip(text string, width int) string { return ansi.Truncate(text, width, "…") }
