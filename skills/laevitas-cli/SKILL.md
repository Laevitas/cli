---
name: laevitas-cli
description: Fetch cryptocurrency market data through the laevitas CLI — futures, perpetuals, options, spot, prediction markets, volatility surfaces, cross-product instruments, analytics, and live WebSocket streams. Use when the user wants crypto derivatives or spot data, funding/carry/basis, open interest, options flow or implied-vol surfaces, order books, realized volatility, Polymarket odds, or live trade/liquidation/book streams — and the laevitas binary is on PATH. Read-only: it fetches and formats data, never trades.
---

# laevitas CLI

`laevitas` is a read-only crypto market-data client wrapping the Laevitas REST and WebSocket APIs. It is built to be driven by agents: stable JSON envelopes on REST, NDJSON on streams, a machine-readable command manifest, and a self-diagnosing `doctor`.

This skill front-loads the few things that actually trip agents up. The detail lives in `reference/` — load a file only when the task needs it.

## The five rules that prevent most failures

1. **Always pass `-o json` (or set `LAEVITAS_AGENT=1`) for REST**, then read `.success` *before* `.data` or `.error`. The payload is enveloped: success is `{success:true, data, meta}`, failure is `{success:false, error}`. Reading `.data[0]` without checking `.success` silently yields `null` on an error. **All errors (including invalid flags, unknown commands, and non-TTY refusals) print structured JSON to stdout** with stable `.error.code` and `.error.suggestion`, so one jq pipeline handles both paths.
   *Why:* the envelope is the contract. Branching on `.error.code` (stable) rather than `.error.message` (prose, may change) is what makes automation survive server updates. Setting `LAEVITAS_AGENT=1` defaults output to JSON, enables `--verified-only` metric filtering, and suppresses decorative stderr output.

2. **Never run interactive commands in non-TTY scripts.** Bare `laevitas`, `login` (without `--device`), `config init`, `wallet init` (without `--generate`), and `watch` refuse non-TTY execution immediately with `INTERACTIVE_REQUIRED` and an exact non-interactive suggestion. Always invoke a subcommand directly: `laevitas <group> <subcommand> … -o json`.

3. **Discover instrument names before fetching time-series.** Instrument identifiers are exchange-specific and the canonical form is whatever the catalog returns (`BTC-PERPETUAL` on Deribit, `BTCUSDT` on Binance, `BTC-27MAR26-70000-C` for an option). Don't invent them — list first: `laevitas <group> catalog …` or `laevitas instruments list …`. For single-instrument point-in-time reads (live mark, IV, Greeks, OI), pass `--instrument <name>` directly to `options snapshot`, `futures snapshot`, `perps snapshot`, or `spot snapshot`.
   *Why:* a guessed name returns `NOT_FOUND`; the catalog is the source of truth and also tells you which exchange lists what.

4. **Snapshots are point-in-time; don't hand them time-series flags.** `snapshot` commands reject `-n`, `-p/--period`, `--start`, `--end`, `-r/--resolution`, `--cursor` with `UNKNOWN_FLAG`. To trim a snapshot, filter by `--instrument` or downstream (`jq '.data[:3]'`). Time-series commands (`ohlcvt`, `oi`, `carry`, `trades`, `volume`, `volatility`, `orderbook`, `gex history`, …) take those flags and default to **newest-first** (`--sort-dir DESC`): `.data[0]` is "now", not the oldest row.

5. **REST and WS are different output contracts.** REST groups (`futures perps options spot predictions instruments analytics`) emit the JSON envelope. `ws` streams **NDJSON** — one `{channel, data}` object per line, no `.success` wrapper; parse line-by-line. `dash` is a TTY-only human dashboard — agents should never invoke it for data, use `ws` or REST instead.

## Metric verification (`LAEVITAS_AGENT=1` / `--verified-only`)

When an endpoint returns field-level verification status (`meta.verification`), the CLI exposes a clean `field -> bool` map:
- With `--verified-only` or `LAEVITAS_AGENT=1`, unverified fields (`false`) are recursively stripped from `.data` and listed in `.meta.withheld_fields`. Never fabricate values for withheld fields.
- Without `--verified-only` in human table mode, unverified columns are marked with `*` and listed in the table footer.

## Account login & natural-language analyst (`laevitas login`, `whoami`, `logout`, `ask`)

- **`laevitas login`** signs in to your Laevitas account via OAuth 2.0 (browser PKCE by default; pass `--no-browser` to print the link or `--device` for headless/SSH/CI machines). A single login grants `read`, `ask`, and `offline_access` scopes with automatic token refresh, authenticating both market-data REST commands and `laevitas ask`. Tokens are stored per API origin with `0600` permissions in `~/.config/laevitas/` (never in `config.json`) and are never printed.
- **`laevitas whoami [-o json]`** shows the active auth method (`oauth`, `api-key`, `internal`, or `wallet`), account email/user ID, plan, scopes, history limit, and token expiry.
- **`laevitas logout [-o json]`** revokes tokens at `/oauth/revoke` and deletes the local OAuth token file for the active API origin.
- **`laevitas ask "<question>"`** sends questions to your Laevitas AI analyst via `https://be.laevitas.ch` (override with `--backend-url` or `LAEVITAS_BACKEND_URL`) using `LAEVITAS_ACCESS_TOKEN` when explicitly set, otherwise your unified OAuth session (or legacy `~/.config/laevitas/session.json`). It supports `--follow-up`, `--session`, `--agent`, and `-o json`, and fails closed if `LAEVITAS_INTERNAL_TOKEN` is set (never using API keys or internal tokens). Autonomous data-fetching agents should stick to `laevitas commands --read-only` (which excludes `login`, `logout`, `whoami`, and `ask`).

## Wallet agent access

With browser access, [terminal.laevitas.ch](https://terminal.laevitas.ch) runs
the released CLI without installing it. Call
`window.laevitasTerminal.run({args:["agent","catalog"]})`; inspect `exitCode`
and `json.success`. `agent login` requests Base or Solana wallet approval;
never paste keys. The browser uses existing credits and never signs payments.
See [browser commands and limitations](../../../docs/browser-terminal.md).

Start with `laevitas agent catalog` and `laevitas agent sample` (free). Generate a
dedicated wallet with `laevitas wallet init --generate` only when the owner wants
one; it never prints the key and refuses to overwrite an existing wallet.
Use `agent login`, `account`, `balance` and `usage`. Wallet sign-in is not payment.
Only `agent pay CHECKOUT_ID --max-usdc LIMIT` signs an explicitly approved purchase.
After an interruption use `agent status` before retrying. Use `LAEVITAS_AUTH=credits`
for data automation. Never change it to `x402` to bypass a spending refusal.
API keys require active Agent Enterprise; never create keys into chat output.
See [all agent commands and flags](reference/agents.md), including `agent mcp`,
`agent keys`, `agent partner`, `--request-id`, `--cycle`, `--before`, `--origin`,
`--signer`, `--message`, `--context-id` and `LAEVITAS_CONFIG_DIR`.

For Welcome discovery (v0.12.3+), use `agent partner inspect --origin https://agents.laevitas.ch`
with the pinned `--signer` from [the partner instructions](../../examples/agents/partner-6022.md).
Only its exact discovery redirects to Railway are allowed. `partner ask` uses the
verified signed endpoint and stops at HTTP 402 without signing or paying.

## Quick start

```bash
laevitas doctor                                         # verify auth + API + WS health before anything
laevitas agent sample --offline                         # deterministic offline synthetic fixture (no network)
laevitas futures snapshot --currency BTC -o json        # full BTC futures term structure (point-in-time)
laevitas perps carry BTC-PERPETUAL -p 1h -n 1 -o json   # latest funding/carry reading
laevitas options snapshot --instrument BTC-27MAR26-100000-C -o json  # single-option live mark, IV, Greeks, OI
laevitas options trades-summary --currency BTC --group-by block_trade_id --block-only --sort-by notional -p 7d -n 10 -o json
laevitas options gex latest --currency BTC -o json      # dealer GEX & gamma flip summary
laevitas options gex strikes --currency BTC -o json     # call/put gamma walls by strike
laevitas options vol-surface term-structure --currency BTC -o json   # ATM IV / skew per maturity
laevitas instruments list --market-type perpetual --base-currency BTC -o json   # cross-venue discovery
laevitas ws perpetuals trades binance:BTCUSDT           # live NDJSON trade stream (Ctrl-C to stop)
```

Error-aware extraction — works on both success and failure because errors go to stdout:

```bash
RESP=$(LAEVITAS_AGENT=1 laevitas perps carry BTC-PERPETUAL -p 1h)
if [ "$(echo "$RESP" | jq -r '.success')" = "true" ]; then
  echo "$RESP" | jq '.data[0].funding_rate_close'
else
  echo "$RESP" | jq -r '.error.code, .error.suggestion'   # branch on the stable code
fi
```

## Self-discovery (prefer over crawling `--help`)

```bash
laevitas commands --read-only -o json   # intent-mapped manifest of safe read-only commands
laevitas commands -o json               # full command manifest (includes read_only, intent, answers)
laevitas commands --filter gex          # narrow the manifest by substring
laevitas doctor -o json                 # pass/warn/fail/skipped per check + environment block; never costs money
```

`laevitas commands` defaults to JSON regardless of TTY — it exists to be parsed. Reach for it whenever you're unsure a command, flag, or instrument-format exists; it is cheaper and more reliable than guessing.

## Reference (load on demand)

| Need | File |
|---|---|
| Every command group, subcommand, and instrument format | [reference/commands.md](reference/commands.md) |
| REST envelope, all stable error codes, reading `.data`/`.meta` | [reference/response-shape.md](reference/response-shape.md) |
| Auth: API key vs x402 wallet, budget-aware loops, `.meta.auth` | [reference/auth.md](reference/auth.md) |
| Time-series / catalog / snapshot flag tables, market & margin tokens | [reference/parameters.md](reference/parameters.md) |
| Live `ws` streaming: channels, wildcards, discriminators, reconnect | [reference/streaming.md](reference/streaming.md) |
| Order-book commands — snapshot vs stats shape, REST/WS parity | [reference/orderbooks.md](reference/orderbooks.md) |
| `dash` TUI dashboards (human-only) and their REST/WS equivalents | [reference/dashboards.md](reference/dashboards.md) |

When in doubt about a flag or shape, confirm with `laevitas <cmd> --help` or `laevitas commands -o json` rather than assuming — instrument names in `--help` are generated from today's date and may not match a real listing.

### Free starter credits

Run `laevitas update` and use your existing locally configured wallet. A newly generated empty wallet does not qualify for free live-data credits; `laevitas agent sample` remains free.
Run `laevitas agent login` and `laevitas agent claim`. The claim requires a verified wallet signature, accepts no wallet or amount arguments, and never signs a payment.
The live `agent catalog` publishes `starterOffer.eligibility` and `starterOffer.limits` (1,000 credits at launch). Eligibility requires three outgoing transactions confirmed at least seven days ago on Base/Solana mainnet, or a completed agent purchase of at least $1. Daily IP and global limits apply. One grant per wallet across sessions and networks; a duplicate returns HTTP 200 with `alreadyClaimed:true` and the original `creditsGranted`, adding no credits. Missing sign-in returns 401, ineligibility 403, limits 429, and unavailable eligibility checks 503. Credits have no expiry. Never buy a pack automatically to unlock a claim.
Use `agent balance` and `agent usage` to inspect the balance and starter claim. Claimed credits cover live REST and MCP. Connect `laevitas agent mcp` in your MCP client; it spends existing credits without buying more automatically.
When credits run out, request a credit-pack quote and approve its price explicitly. API keys still require paid Agent Enterprise.
Browser onboarding: https://app.laevitas.ch/claim.
