package cmd

// `laevitas commands` — machine-readable inventory of every command,
// its arguments, flags, and execution constraints. Designed for agents
// doing first-run discovery: one JSON document beats crawling
// `--help` for 80+ commands.
//
// Output defaults to JSON regardless of TTY. The whole point of this
// command is machine-readability; humans wanting a browseable list
// can pass `-o table`. This is the only command that intentionally
// breaks the global "auto = table in TTY, JSON when piped" default.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/laevitas/cli/internal/api"
	"github.com/laevitas/cli/internal/cmdutil"
	"github.com/laevitas/cli/internal/output"
	"github.com/laevitas/cli/internal/version"
)

// commandManifest is the top-level shape returned by `commands`.
// Wrapped in the standard envelope by the printer; consumers read
// `.data.commands` for the array.
type commandManifest struct {
	Version     string             `json:"version"`
	GeneratedAt string             `json:"generated_at"`
	Commands    []commandManifestE `json:"commands"`
}

// commandManifestE is one row of the manifest. Field names are
// snake_case to match the rest of the agent-facing JSON envelope.
type commandManifestE struct {
	Path         string                `json:"path"`
	Short        string                `json:"short"`
	Summary      string                `json:"summary,omitempty"`
	Long         string                `json:"long,omitempty"`
	Args         []commandManifestArg  `json:"args"`
	Flags        []commandManifestFlag `json:"flags"`
	Examples     []string              `json:"examples,omitempty"`
	Aliases      []string              `json:"aliases,omitempty"`
	RequiresAuth bool                  `json:"requires_auth"`
	// RequiresWallet is true for commands that need a configured x402
	// wallet key, distinct from the API key. Most commands accept
	// either auth path; only wallet-management subcommands strictly
	// require the wallet.
	RequiresWallet bool     `json:"requires_wallet"`
	Streaming      bool     `json:"streaming"`
	ReadOnly       bool     `json:"read_only"`
	Intent         string   `json:"intent,omitempty"`
	Answers        []string `json:"answers,omitempty"`
	OutputModes    []string `json:"output_modes"`
	// EndpointHint is the REST URL the command typically hits.
	// Treated as metadata, not a stability contract — the URL may
	// change between server versions. Empty for streaming commands
	// (ws/dash) and local commands (config/wallet/version/update).
	EndpointHint string `json:"endpoint_hint,omitempty"`
}

type commandManifestArg struct {
	Name        string `json:"name"`
	Required    bool   `json:"required"`
	Description string `json:"description,omitempty"`
}

type commandManifestFlag struct {
	Name        string `json:"name"`
	Shorthand   string `json:"shorthand,omitempty"`
	Type        string `json:"type"`
	Default     string `json:"default,omitempty"`
	Required    bool   `json:"required"`
	Description string `json:"description"`
}

var (
	commandsFilter   string
	commandsReadOnly bool
)

var commandsCmd = &cobra.Command{
	Use:   "commands",
	Short: "Print a machine-readable inventory of every command, flag, and arg",
	Long: `Walks the entire CLI command tree and emits one JSON document
describing every command — path, short/long help, intent, trader questions
answered, args, flags, examples, aliases, and execution constraints
(read_only, requires_auth, requires_wallet, streaming, output_modes).
Designed for agents doing first-run discovery so they can ingest one
document instead of crawling --help for 80+ commands.

Output defaults to JSON regardless of TTY (the whole point is
machine-readability). Humans wanting a browseable list can pass
-o table.

Use --read-only to include only non-mutating, non-interactive commands
safe for autonomous agent execution. Use --filter to narrow by substring.`,
	Example: `  laevitas commands                 # full JSON manifest
  laevitas commands --read-only      # only safe read-only data commands
  laevitas commands -o table         # human-readable summary
  laevitas commands --filter gex     # only dealer GEX commands
  laevitas commands -o json | jq '.data.commands[] | select(.read_only)'`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		manifest := buildCommandManifestWithOptions(rootCmd, commandsFilter, commandsReadOnly)

		// Force JSON unless the user explicitly asked for a different
		// format. The default `auto` resolves to table in a TTY, but
		// this command's audience is agents — table view is opt-in.
		format := output.Resolve(cmdutil.EffectiveOutputFormat())
		if (cmdutil.OutputFormat == "auto" || cmdutil.OutputFormat == "") && !cmdutil.OutputExplicit {
			format = output.FormatJSON
		}

		switch format {
		case output.FormatTable:
			return printCommandsTable(manifest, os.Stdout)
		default:
			return printCommandsJSON(manifest, os.Stdout)
		}
	},
}

func init() {
	commandsCmd.Flags().StringVar(&commandsFilter, "filter", "",
		"Only include commands whose path contains this substring (case-insensitive).")
	commandsCmd.Flags().BoolVar(&commandsReadOnly, "read-only", false,
		"Only include read-only commands safe for autonomous agent execution.")
	rootCmd.AddCommand(commandsCmd)
}

// buildCommandManifest walks the cobra tree from root and produces
// one entry per leaf-or-group command. Excludes the implicit `help`
// subcommand cobra adds to every parent.
func buildCommandManifest(root *cobra.Command, filter string) commandManifest {
	return buildCommandManifestWithOptions(root, filter, false)
}

func buildCommandManifestWithOptions(root *cobra.Command, filter string, readOnlyOnly bool) commandManifest {
	endpoints := api.CommandEndpoints()
	var entries []commandManifestE

	var walk func(c *cobra.Command, prefix []string)
	walk = func(c *cobra.Command, prefix []string) {
		// Skip cobra's auto-generated help command and hidden
		// internal/deprecated commands. Hidden commands are not
		// user-facing and should not leak into the agent manifest.
		if c.Name() == "help" || c.Hidden {
			return
		}
		path := append(append([]string(nil), prefix...), c.Name())
		// Skip the root command itself; we want only its children.
		if len(path) > 1 {
			entries = append(entries, buildEntry(c, path, endpoints))
		}
		for _, sub := range c.Commands() {
			walk(sub, path)
		}
	}
	walk(root, nil)

	if readOnlyOnly {
		// Identify non-leaf parent group commands (any path that is a strict
		// token prefix of another command) so --read-only surfaces only
		// executable leaf commands.
		parents := make(map[string]bool)
		for _, e := range entries {
			parts := strings.Fields(e.Path)
			for i := 1; i < len(parts); i++ {
				parents[strings.Join(parts[:i], " ")] = true
			}
		}
		filtered := make([]commandManifestE, 0, len(entries))
		for _, e := range entries {
			if e.ReadOnly && !parents[e.Path] {
				filtered = append(filtered, e)
			}
		}
		entries = filtered
	}

	// Apply --filter (case-insensitive substring match on path).
	if filter != "" {
		needle := strings.ToLower(filter)
		filtered := make([]commandManifestE, 0, len(entries))
		for _, e := range entries {
			if strings.Contains(strings.ToLower(e.Path), needle) {
				filtered = append(filtered, e)
			}
		}
		entries = filtered
	}

	// Stable order: alphabetical by path. Predictable diffs across
	// runs and easy for agents to bisect.
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Path < entries[j].Path
	})

	return commandManifest{
		Version:     version.Version,
		GeneratedAt: nowISO(),
		Commands:    entries,
	}
}

func buildEntry(c *cobra.Command, path []string, endpoints map[string]string) commandManifestE {
	pathStr := strings.Join(path[1:], " ") // drop the "laevitas" root
	meta := commandIntents[pathStr]
	summary := meta.Intent
	if summary == "" {
		summary = c.Short
	}
	return commandManifestE{
		Path:           pathStr,
		Short:          c.Short,
		Summary:        summary,
		Long:           strings.TrimSpace(c.Long),
		Args:           parseArgsFromUse(c.Use),
		Flags:          collectFlags(c),
		Examples:       parseExamples(c.Example),
		Aliases:        c.Aliases,
		RequiresAuth:   commandRequiresAuth(pathStr),
		RequiresWallet: commandRequiresWallet(pathStr),
		Streaming:      commandIsStreaming(pathStr),
		ReadOnly:       commandIsReadOnly(pathStr),
		Intent:         meta.Intent,
		Answers:        meta.Answers,
		OutputModes:    commandOutputModes(pathStr),
		EndpointHint:   endpoints[pathStr],
	}
}

// parseArgsFromUse extracts positional args from cobra's Use field.
// Convention: "<arg>" is required, "[arg]" is optional. The first
// space-separated token is the command name itself and is dropped.
//
// Cobra doesn't expose a structured arg list; the Use field is the
// only signal. Most commands follow this convention; ones that don't
// just produce an empty args list, which is acceptable graceful
// degradation.
func parseArgsFromUse(use string) []commandManifestArg {
	tokens := strings.Fields(use)
	if len(tokens) <= 1 {
		return nil
	}
	var args []commandManifestArg
	for _, t := range tokens[1:] {
		if strings.HasPrefix(t, "<") && strings.HasSuffix(t, ">") {
			args = append(args, commandManifestArg{
				Name:     strings.Trim(t, "<>"),
				Required: true,
			})
		} else if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			args = append(args, commandManifestArg{
				Name:     strings.Trim(t, "[]"),
				Required: false,
			})
		}
	}
	return args
}

// collectFlags enumerates the command's own flags PLUS any inherited
// flags that aren't on the root persistent flag set. Persistent flags
// from rootCmd (--exchange, -o, --verbose, etc.) are excluded — those
// are documented once at the manifest level rather than repeating on
// every entry.
func collectFlags(c *cobra.Command) []commandManifestFlag {
	rootPersistent := map[string]struct{}{}
	rootCmd.PersistentFlags().VisitAll(func(f *pflag.Flag) {
		rootPersistent[f.Name] = struct{}{}
	})

	var flags []commandManifestFlag
	c.Flags().VisitAll(func(f *pflag.Flag) {
		if _, isRoot := rootPersistent[f.Name]; isRoot {
			return
		}
		// Skip cobra's auto-generated --help; agents already know it exists.
		if f.Name == "help" {
			return
		}
		// Skip flags marked hidden — those are intentionally invisible
		// to users (typically deprecated aliases kept for compat).
		if f.Hidden {
			return
		}
		_, required := requiredFlagSet(c)[f.Name]
		flags = append(flags, commandManifestFlag{
			Name:        f.Name,
			Shorthand:   f.Shorthand,
			Type:        f.Value.Type(),
			Default:     f.DefValue,
			Required:    required,
			Description: f.Usage,
		})
	})
	sort.Slice(flags, func(i, j int) bool {
		return flags[i].Name < flags[j].Name
	})
	return flags
}

// requiredFlagSet returns the set of flag names cobra has been told
// are required. Cobra stores this as an annotation on the flag itself
// rather than a queryable list, so we walk the same VisitAll loop and
// inspect annotations.
func requiredFlagSet(c *cobra.Command) map[string]struct{} {
	required := map[string]struct{}{}
	c.Flags().VisitAll(func(f *pflag.Flag) {
		if f.Annotations == nil {
			return
		}
		if _, ok := f.Annotations[cobra.BashCompOneRequiredFlag]; ok {
			required[f.Name] = struct{}{}
		}
	})
	return required
}

// parseExamples splits cobra's Example field (a multi-line string)
// into one entry per non-empty line. Leading whitespace is preserved
// inside each example so multi-line shell pipelines stay readable.
func parseExamples(example string) []string {
	var out []string
	for _, line := range strings.Split(example, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// commandRequiresAuth reports whether the command needs an API key
// or wallet to function. Defined as an explicit deny-list rather than
// a positive list — the vast majority of commands hit the API and
// adding new auth-free commands is rare. The deny-list lives here
// rather than spread across each command file.
func commandRequiresAuth(path string) bool {
	authFree := map[string]bool{
		"agent catalog":         true,
		"agent sample":          true,
		"agent partner inspect": true,
		"agent partner ask":     true,
		"version":               true,
		"commands":              true,
		"doctor":                true,
		"login":                 true,
		"logout":                true,
		"whoami":                true,
		"update":                true,
		"config init":           true,
		"config show":           true,
		"config set":            true,
		"config unset":          true,
		"config path":           true,
		"wallet show":           true,
		"wallet init":           true,
		"wallet set-key":        true,
		"wallet unset":          true,
		"wallet address":        true,
		// `wallet credits` reads the authenticated live balance.
	}
	return !authFree[path]
}

// commandRequiresWallet reports whether the command strictly needs a
// configured x402 wallet key (vs. just any auth path). Distinct from
// requires_auth because most commands accept either an API key or
// the x402 wallet — only the wallet-management subcommands force
// the wallet path.
func commandRequiresWallet(path string) bool {
	if strings.HasPrefix(path, "agent ") && path != "agent catalog" && path != "agent sample" && path != "agent mcp" && !strings.HasPrefix(path, "agent partner ") {
		return true
	}
	walletOnly := map[string]bool{
		"wallet init":    true,
		"wallet set-key": true,
		"wallet unset":   true,
	}
	return walletOnly[path]
}

// commandIsStreaming reports whether the command opens a long-lived
// connection (WebSocket subscribe or live TUI dashboard) instead of
// returning a single REST response. Streaming commands emit NDJSON
// rather than the canonical envelope; agents that try to parse
// streaming output as one JSON document will hang.
func commandIsStreaming(path string) bool {
	return path == "agent mcp" || strings.HasPrefix(path, "ws") || strings.HasPrefix(path, "dash")
}

// commandIsReadOnly reports whether a command is safe for autonomous read-only
// agent invocation (no wallet/payment/key/config/account mutations, no
// streaming/TUI hangs, no local-environment probing, and no recursive assistant
// invocations).
func commandIsReadOnly(path string) bool {
	switch {
	case path == "wallet" || strings.HasPrefix(path, "wallet "):
		return false
	case path == "config" || strings.HasPrefix(path, "config "):
		return false
	case (path == "agent" || strings.HasPrefix(path, "agent ")) &&
		path != "agent catalog" && path != "agent sample":
		return false
	case path == "doctor":
		return false
	case path == "completion" || strings.HasPrefix(path, "completion "):
		return false
	case path == "ws" || strings.HasPrefix(path, "ws "):
		return false
	case path == "dash" || strings.HasPrefix(path, "dash "):
		return false
	case path == "watch":
		return false
	case path == "update":
		return false
	case path == "login" || path == "logout" || path == "whoami" || path == "credits":
		return false
	case path == "ask" || strings.HasPrefix(path, "ask "):
		return false
	case path == "chat" || strings.HasPrefix(path, "chat "):
		return false
	default:
		return true
	}
}

type commandIntentMeta struct {
	Intent  string
	Answers []string
}

var commandIntents = map[string]commandIntentMeta{
	"options trades": {
		Intent: "Fetch individual options prints, block legs, and large trades up to 30 days back",
		Answers: []string{
			"What were the largest BTC or ETH options block trades over the last 7d or 30d?",
			"Show all legs of a specific block trade by --block-trade-id",
			"What recent call or put trades printed above a premium or notional threshold?",
		},
	},
	"options trades-summary": {
		Intent: "Aggregate options trade volume, notional, and premium grouped by strike, maturity, strategy, or block_trade_id",
		Answers: []string{
			"What were the top multi-day block trades ranked by notional or premium_usd?",
			"Which strikes or maturities saw the most options volume over a multi-day window?",
			"Break down options flow by call/put, direction, or strategy",
		},
	},
	"options snapshot": {
		Intent: "Point-in-time options chain or single-instrument live mark price, IV, Greeks, and open interest",
		Answers: []string{
			"What is the current mark price, implied volatility, delta, gamma, vega, and OI for a specific option (--instrument)?",
			"Show the full options chain snapshot for BTC or ETH across all strikes and maturities",
		},
	},
	"options flow": {
		Intent: "Aggregated options flow summary with premium-weighted volume, Greeks exposure, and notable trades",
		Answers: []string{
			"Summarize recent BTC or ETH options flow and notable large trades",
			"Which strikes are most active in options flow right now?",
		},
	},
	"options gex strikes": {
		Intent: "Dealer gamma exposure (GEX) broken down by strike to locate call walls, put walls, and pin levels",
		Answers: []string{
			"Where are the biggest dealer gamma walls and pin strikes for BTC or ETH?",
			"Show dealer GEX per strike for an expiry or strike range",
		},
	},
	"options gex profile": {
		Intent: "Dealer gamma exposure profile across spot price levels and gamma flip curve",
		Answers: []string{
			"How does dealer GEX change across spot prices and where is the gamma flip level?",
			"Show the zero-gamma / gamma flip profile for BTC or ETH",
		},
	},
	"options gex latest": {
		Intent: "Latest aggregate dealer GEX, net gamma regime, and gamma flip summary",
		Answers: []string{
			"Are dealers net long or short gamma right now and what is the gamma flip price?",
			"What is the latest aggregate BTC or ETH dealer GEX?",
		},
	},
	"options gex history": {
		Intent: "Historical time-series of aggregate dealer GEX and gamma flip levels",
		Answers: []string{
			"How has BTC or ETH dealer gamma exposure evolved over the past week or month?",
		},
	},
	"options gex term-structure": {
		Intent: "Dealer gamma exposure grouped by expiry across the options term structure",
		Answers: []string{
			"Which expiries hold the largest share of dealer gamma exposure?",
		},
	},
	"options gex catalog": {
		Intent: "List currencies and exchanges with dealer GEX coverage",
		Answers: []string{
			"Which assets and venues have dealer GEX data available?",
		},
	},
	"options vol-surface snapshot": {
		Intent: "Point-in-time volatility surface across maturities (ATM IV, 25d skew, butterfly)",
		Answers: []string{
			"What are current ATM IV and 25-delta skew across expiries for BTC or ETH?",
		},
	},
	"options vol-surface term-structure": {
		Intent: "Constant-maturity interpolated implied volatility term structure (1d to 365d)",
		Answers: []string{
			"Is the BTC or ETH IV term structure in contango or backwardation?",
		},
	},
	"futures snapshot": {
		Intent: "Point-in-time dated futures term structure or single-contract mark, basis, carry, and OI",
		Answers: []string{
			"What is the current mark price, basis, annualized carry, and OI for dated futures or a specific contract (--instrument)?",
			"Which dated future has the highest annualized cash-and-carry yield?",
		},
	},
	"futures carry": {
		Intent: "Historical basis and annualized carry time-series for a dated futures contract",
		Answers: []string{
			"How has basis and annualized carry changed over time for a dated future?",
		},
	},
	"perps snapshot": {
		Intent: "Point-in-time perpetual swap snapshot across a currency or for a single contract",
		Answers: []string{
			"What is the current mark price, funding rate, basis, and open interest for perpetuals or a specific perp (--instrument)?",
		},
	},
	"perps carry": {
		Intent: "Historical funding rate, basis, and annualized carry time-series for a perpetual swap",
		Answers: []string{
			"What is the current and historical funding rate or carry for BTC-PERPETUAL or BTCUSDT?",
		},
	},
	"spot snapshot": {
		Intent: "Point-in-time spot market prices and volume across a venue/currency or a single pair",
		Answers: []string{
			"What is the live spot price and 24h volume for a spot pair (--instrument) or currency?",
		},
	},
	"analytics realized-volatility": {
		Intent: "Annualized realized volatility (close-to-close, Parkinson, Garman-Klass) snapshot or history",
		Answers: []string{
			"What is 7d, 30d, or 90d realized volatility for BTC or ETH and how does it compare to implied vol?",
		},
	},
	"instruments list": {
		Intent: "Cross-venue instrument discovery across spot, perpetuals, futures, options, and predictions",
		Answers: []string{
			"Find exact canonical instrument names across exchanges before running time-series queries",
		},
	},
	"chat": {
		Intent: "Open a conversation with a Laevitas agent in a terminal; needs a person at the keyboard, scripts use laevitas ask",
		Answers: []string{
			"Chat with my Laevitas agents and go on with a chat begun in the app",
		},
	},
	"chat agents": {
		Intent: "List the agents of the signed-in Laevitas account with their IDs",
		Answers: []string{
			"Which agent ID do I pass to laevitas ask --agent?",
		},
	},
	"chat approvals": {
		Intent: "Show the alerts and automations that Laevitas agents ask permission for; only a person at a terminal can answer",
		Answers: []string{
			"Does one of my agents wait for my yes or no?",
		},
	},
	"chat list": {
		Intent: "List the chats of the signed-in Laevitas account, the latest first",
		Answers: []string{
			"Which chat ID do I pass to laevitas ask --session?",
		},
	},
	"credits": {
		Intent: "Show the credits of the signed-in account, the API key or the wallet, and what each kind pays for",
		Answers: []string{
			"How many credits do I have left, and can they pay for API requests?",
		},
	},
	"login": {
		Intent: "Sign in to your Laevitas account via OAuth (browser PKCE or headless --device code flow) for REST data and laevitas ask",
		Answers: []string{
			"Authenticate the CLI interactively in a browser or headlessly over SSH/CI with --device",
		},
	},
	"logout": {
		Intent: "Revoke stored OAuth tokens for the active API origin and delete the local credential file",
		Answers: []string{
			"Sign out of the active Laevitas OAuth session on this machine",
		},
	},
	"whoami": {
		Intent: "Inspect active CLI authentication method, account email, plan, scopes, history limit, and token expiry",
		Answers: []string{
			"Which Laevitas account, plan, scopes, and auth method is the CLI currently using?",
		},
	},
}

func commandOutputModes(path string) []string {
	if path == "chat" {
		return []string{}
	}
	if path == "ask" || path == "credits" || strings.HasPrefix(path, "chat ") || path == "login" || path == "logout" || path == "whoami" {
		return []string{"auto", "json"}
	}
	if strings.HasPrefix(path, "agent ") {
		return []string{"json"}
	}
	if strings.HasPrefix(path, "dash") {
		return []string{}
	}
	if strings.HasPrefix(path, "ws") {
		return []string{"auto", "json"}
	}
	if path == "watch" {
		return []string{"table"}
	}
	return []string{"auto", "json", "table", "csv"}
}

// printCommandsJSON wraps the manifest in the standard success
// envelope and writes it to w. Marshals the envelope as raw bytes so
// key order stays canonical (success, data, meta) — the same trick
// wrapSuccessEnvelope uses in cmdutil.
func printCommandsJSON(m commandManifest, w io.Writer) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	var raw bytes.Buffer
	raw.WriteString(`{"success":true,"data":`)
	raw.Write(data)
	fmt.Fprintf(&raw, `,"meta":{"count":%d}}`, len(m.Commands))

	var indented bytes.Buffer
	if err := json.Indent(&indented, raw.Bytes(), "", "  "); err != nil {
		// Fallback: emit unindented bytes so caller still gets valid JSON.
		indented.Reset()
		indented.Write(raw.Bytes())
	}
	indented.WriteByte('\n')
	_, err = w.Write(indented.Bytes())
	return err
}

// printCommandsTable renders the manifest as a compact human-readable
// summary: one line per command with path, streaming/auth flags, and
// short description. Designed for `laevitas commands -o table | less`
// — agents should use the JSON form.
func printCommandsTable(m commandManifest, w io.Writer) error {
	fmt.Fprintf(w, "%d commands (%s, generated %s)\n\n", len(m.Commands), m.Version, m.GeneratedAt)
	fmt.Fprintf(w, "%-40s  %-7s  %-5s  %s\n", "PATH", "STREAM", "AUTH", "DESCRIPTION")
	fmt.Fprintf(w, "%s\n", strings.Repeat("─", 100))
	for _, e := range m.Commands {
		stream := ""
		if e.Streaming {
			stream = "yes"
		}
		auth := ""
		if e.RequiresAuth {
			auth = "yes"
		}
		fmt.Fprintf(w, "%-40s  %-7s  %-5s  %s\n", e.Path, stream, auth, e.Short)
	}
	return nil
}

// nowISO returns the current UTC time formatted as RFC3339 with a
// trailing Z. Matches the format the API uses for `meta.date` and
// the format we suggest for --start/--end flags.
func nowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05Z")
}
