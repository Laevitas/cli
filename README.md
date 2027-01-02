# Laevitas CLI

[![Go](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![License](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Platform](https://img.shields.io/badge/Platform-macOS%20%7C%20Linux%20%7C%20Windows-lightgrey)]()
[![Twitter](https://img.shields.io/twitter/follow/laevitas1?style=social)](https://twitter.com/laevitas1)
[![Discord](https://img.shields.io/discord/laevitas?color=5865F2&logo=discord&logoColor=white)](https://discord.com/invite/yaXc4EFFay)

> **Derivatives Data Without The Spread** — in your terminal.

Human-friendly and agent-native market data for futures, perpetuals, options, spot, prediction markets, cross-product instruments, analytics, and live WebSocket streams.

REST commands return tables for humans and stable JSON envelopes for scripts and LLMs. Streaming commands emit live TUI views in a terminal and NDJSON when piped.

**Use it in your browser:** [terminal.laevitas.ch](https://terminal.laevitas.ch)
runs the released Go CLI as WebAssembly. Connect a Base or Solana wallet, explore
the free sample, claim starter credits if eligible and use existing API credits.
[Browser commands, agent interface and security](docs/browser-terminal.md).
Streaming, TUI, stdio MCP and payment signing use the installed CLI.

```
$ laevitas futures snapshot --currency BTC -o table

instrument_name  mark_price  index_price  open_interest  volume_usd_24h  days_to_expiry  annualized_carry
─────────────────────────────────────────────────────────────────────────────────────────────────────────
BTC-28MAR25      97,450.20   96,800.00    12,450.5       245,000,000     31              8.12%
BTC-27JUN25      99,100.00   96,800.00    8,230.1        89,000,000      122             6.94%
BTC-26SEP25      101,200.00  96,800.00    3,100.8        32,000,000      213             7.81%
```

## Install

```bash
# Homebrew (macOS / Linux)
brew install laevitas/cli/laevitas

# One-line installer (macOS / Linux)
curl -fsSL https://raw.githubusercontent.com/laevitas/cli/main/install.sh | sh

# Windows (PowerShell)
irm https://raw.githubusercontent.com/laevitas/cli/main/install.ps1 | iex

# Scoop (Windows)
scoop bucket add laevitas https://github.com/laevitas/scoop-bucket
scoop install laevitas

# Go (from source)
go install github.com/laevitas/cli@latest
```

Or grab a pre-built binary from the [latest release](https://github.com/laevitas/cli/releases/latest).

### Add the CLI skill (AI assistants)

To let AI coding assistants (Claude Code, Cursor, Codex, …) drive the Laevitas CLI correctly — JSON envelope handling, instrument discovery, streaming contracts, the snapshot-vs-time-series flag rules — add the official [Agent Skill](https://www.anthropic.com/engineering/equipping-agents-for-the-real-world-with-agent-skills):

```bash
npx skills add laevitas/cli
```

After adding the skill, the assistant can run `laevitas` commands, discover instruments and venues, and follow the CLI's output and auth contracts when helping you work with Laevitas data. The skill lives at [`skills/laevitas-cli/`](skills/laevitas-cli/) — a short `SKILL.md` plus on-demand reference files.

## Quick Start

```bash
# 1. Authenticate (OAuth login or API key)
laevitas login                             # browser PKCE login (or: laevitas login --device)
laevitas whoami                            # verify active auth method, plan, and scopes
# Or configure an API key / wallet:
laevitas config init

# 2. Explore available instruments
laevitas futures catalog
laevitas perps catalog --exchange binance
laevitas options catalog
laevitas spot catalog --exchange binance
laevitas instruments list --market-type perpetual --base-currency BTC

# 3. Fetch REST data
laevitas futures snapshot --currency BTC
laevitas perps carry BTC-PERPETUAL -r 1d -n 30
laevitas options flow --currency BTC --min-premium 5000
laevitas options vol-surface snapshot --currency BTC
laevitas spot ohlcvt BTCUSDT -p 24h -r 1h
laevitas predictions catalog --keyword bitcoin

# 4. Stream live data
laevitas ws perpetuals trades binance:BTCUSDT
laevitas ws perpetuals book "*:BTCUSDT"
```

## Commands

| Command | Description |
|---------|-------------|
| `futures` | Dated futures — catalog, snapshot, OHLCVT, OI, carry, trades, volume, L1/L2, **orderbook-raw**, ticker |
| `perps` | Perpetual swaps — catalog, snapshot, OHLCVT, OI, **carry**, trades, volume, L1/L2, **orderbook-raw**, ticker |
| `options` | Options — catalog, snapshot, OHLCVT, OI, **flow**, **trades**, **volatility**, L1, ticker, **vol-surface** |
| `spot` | Spot markets — catalog, snapshot, OHLCVT, ticker, volume, L1/L2, **orderbook-raw**, trades |
| `predictions` | Prediction markets — catalog, categories, snapshot, OHLCVT, trades, ticker, **orderbook** (raw L2) |
| `instruments` | Cross-product instrument registry — `list` + `detail` across all exchanges |
| `analytics` | Computed cross-asset analytics — realized volatility |
| `ws` | Live WebSocket streams — trades, OHLC ticker, OHLC vt, liquidations, **L2 book**, with `*` wildcards |
| `dash` | Multi-pane TUI dashboards — **`dash book`** multi-venue order book, **`dash flow`** perps/futures/spot screener + chart/book/tape/liquidations or large-prints drill-down |
| `login` | Sign in via OAuth 2.0 (browser PKCE or `--device` code) for REST data and `laevitas ask` |
| `logout` | Revoke stored OAuth tokens and remove local credentials |
| `whoami` | Show active auth method, account email/user ID, plan, scopes, history limit, and expiry |
| `ask` | Ask your Laevitas AI analyst a natural-language market question |
| `wallet` | x402 wallet — show, init, set-key, address, credits |
| `config` | Configuration — init, show, set |
| `watch` | Re-run REST commands at an interval with live-updating table output |
| `update` | Self-update from the latest GitHub Release |
| `version` | Print version and build information |

### Market type aliases

Wherever the CLI takes a market type (`--market-type`, `laevitas ws <market> ...`, `laevitas dash book <market> ...`), any common alias works — the CLI normalises to the canonical form internally. Type whichever feels natural:

| Canonical | Aliases |
|-----------|---------|
| `perpetuals` | `perp`, `perps`, `perpetual`, `swap`, `swaps` |
| `futures` | `fut`, `future`, `dated` |
| `options` | `opt`, `opts`, `option` |
| `spot` | `spot` |
| `predictions` | `prediction`, `predict`, `poly`, `polymarket` |

Margin type the same way (`--margin-type`, `--margin`):

| Canonical | Aliases |
|-----------|---------|
| `linear` | `lin`, `usdt`, `usdc`, `stable` |
| `inverse` | `inv`, `coin`, `coins`, `crypto` |

Examples — all equivalent:

```bash
laevitas instruments list --market-type perpetuals --margin-type linear --base-currency BTC
laevitas instruments list --market-type perp       --margin-type usdt   --base-currency BTC
laevitas instruments list --market-type swap       --margin-type lin    --base-currency BTC
```

```bash
laevitas dash book perpetuals BTCUSDT
laevitas dash book perp        BTCUSDT
laevitas dash book swap        BTCUSDT
```

### `dash book` — Multi-venue order book dashboard

Aggregates L2 depth across every venue listing the symbol into one TUI:

- **Aggregated ladder** (default) — consolidated centre-price ladder, bars
  segmented by per-venue contribution, cumulative liquidity columns either
  side, sparkline of recent microprice next to MID.
- **Split ladder** (toggle with `m`) — one narrow per-venue column
  side-by-side, useful for "which venue has a wall here?" comparisons.
- **Venue strip** (right) — per-venue BBO/spread/imbalance cards bordered
  in venue brand colour, plus a CONSOLIDATED summary card with ARB
  detection on crossed cross-venue books.

Two ways to call it:

```bash
# Currency mode (recommended) — resolves per-venue contracts via the
# instruments registry: BTCUSDT on binance, BTC-USDT-SWAP on okx,
# BTC-USD on hyperliquid, etc. Default per-venue quote cascade
# USDT → USDC → USD.
laevitas dash book perpetuals BTC --margin linear
laevitas dash book perpetuals BTC --margin inverse
laevitas dash book perpetuals ETH --margin linear --quote USDC
laevitas dash book spot BTC

# Literal mode (legacy) — exact symbol, every venue that names it
# this way contributes.
laevitas dash book perpetuals BTCUSDT
```

Markets supported: `perpetuals`, `futures`, `spot`, `predictions`. Options
has no L2 data on the streaming gateway and is rejected.

#### Keys

| Key | Action |
|-----|--------|
| `+` / `-` | Cycle price grouping (`tick → 0.01 → 0.05 → 0.10 → … → 50`) |
| `d` | Cycle stats depth tier (10 → 20 → 50) |
| `c` | Recenter viewport on the spread |
| `m` | Toggle aggregated ↔ split ladder mode |
| `v` | Open venue picker (hide/show specific venues) |
| `j` / `k` / `↓` / `↑` | Scroll one row |
| `PgUp` / `PgDn` | Scroll one page |
| `g` / `G` | Jump to top / bottom |
| `p` | Pause (freeze the visible state) |
| `?` / `h` | Help overlay |
| `q` / `Esc` | Quit |

The ladder shares its layout primitives (`internal/ladder` and
`internal/output/layout.go`) with `laevitas ws book` — both surfaces emit
the same top-line header and stats line, so muscle memory carries.

### `dash flow` — Flow screener + chart/book/tape drill-down

A two-mode TUI for market flow analysis across perpetuals, futures, and spot.
Open a screener narrowed by currency, by exchange, or by both; press `Enter`
on a row to drill into a four-pane detail view for that instrument.

```bash
# Currency mode — screener of every venue carrying the currency.
laevitas dash flow perpetuals BTC
laevitas dash flow futures BTC --sort basis

# Exchange mode — every instrument on one venue.
laevitas dash flow spot --exchange binance --sort quote-volume

# Narrow mode — one venue plus one currency.
laevitas dash flow spot BTC --exchange binance --sort liquidity
```

Markets supported: `perpetuals`, `futures`, `spot`. Options are rejected
because the detail panes require book/trade streams that are not wired for
options flow.

**Screener columns** (drops right-to-left at narrow widths):

| Market | Columns |
|--------|---------|
| Perpetuals | `INSTRUMENT / LAST / SPREAD / 24H VOL / OI / FUNDING` |
| Futures | `INSTRUMENT / LAST / SPREAD / 24H VOL / OI / BASIS / DTE` |
| Spot | `INSTRUMENT / LAST / SPREAD / 24H VOL / QUOTE VOL / LIQUIDITY` |

Sort with `--sort <key>`; default is descending `volume`. Use `--asc` to
invert. Valid keys are market-specific: `volume`, `quote-volume`, `oi`,
`funding`, `basis`, `dte`, `spread`, `last`, `instrument`.
Press `/` on the screener to filter rows by `venue:symbol` without leaving
the table.

**Detail view** (after `Enter` on a screener row):

- **Chart** (top-left) — candle chart seeded from REST OHLCVT history on
  drill so the pane paints immediately, then live trades fold into the
  rightmost candle. Cycle timeframe with `t`: `1m → 5m → 15m → 1h`. Each
  cycle re-fetches the appropriate native resolution (no client-side
  downsampling). Coloured bodies (green/red), volume strip, latest-close
  flag in the price gutter, right-anchored time axis with density-adaptive
  HH:MM labels.
- **Book** (right half) — single-venue stacked ladder. Same renderer family
  as `laevitas ws <market> book`, so the ladder, stats line, and key
  bindings carry over. Honours a viewport (`j/k` / `PgUp/PgDn` / `g/G`) so
  depth-100 is reachable when `d` cycles up.
- **Tape** (bottom-left) — rolling trade tape, colour-coded by direction.
- **Liquidations / Large prints** (bottom-right) — derivatives show
  forced-close events; spot replaces this pane with high-notional trade
  prints.

#### Keys

| Key | Action |
|-----|--------|
| `↑` / `↓` / `j` / `k` | Move screener cursor |
| `/` | Filter screener rows |
| `Enter` | Drill into selected row (screener) / toggle expanded focused pane (detail) |
| `Esc` | Back out of detail to the screener |
| `tab` / `shift+tab` | Cycle focused pane (detail) |
| `1` / `2` / `3` / `4` | Jump to chart / book / tape / liquidations or large prints and expand |
| `t` | Cycle chart timeframe `1m → 5m → 15m → 1h` (chart pane only) |
| `+` / `-` | Cycle book price grouping |
| `d` | Cycle book stats depth tier (10 → 20 → 50 → 100) |
| `c` | Recenter book viewport on the spread |
| `p` | Pause |
| `?` / `h` | Help overlay |
| `q` / `Esc` | Quit |

### Global Flags

```
-o, --output    Output format: auto, json, table, csv (default: auto)
    --exchange  Exchange filter/override. Valid values depend on market.
    --no-chart  Disable inline charts for table time-series output
    --wide      Disable column truncation in tables
    --width     Override terminal width for table formatting
    --verbose   Show redacted HTTP request/response diagnostics
    --version   Print version
    --help      Print help
```

### Time-Series Flags

Apply to time-series commands (`ohlcvt`, `oi`, `carry`, `trades`, `volume`, `level1`, `orderbook`, `ticker`, `ref-price`, `volatility`, `liquidations`, etc.):

```
-p, --period      Lookback period: 1h, 6h, 24h, 3d, 7d, 30d (default 7d)
    --start       Start datetime (ISO 8601)
    --end         End datetime (ISO 8601)
-r, --resolution  Candle resolution: 1m, 5m, 15m, 1h, 4h, 1d
-n, --limit       Number of records (1-1000)
    --cursor      Pagination cursor
    --currency    Base currency filter (BTC, ETH)
    --sort-dir    ASC or DESC (default DESC — newest first)
```

**Default sort: newest-first.** Row 0 of any time-series response is the most recent record in the window. Pass `--sort-dir ASC` to flip to chronological order. When you pass `--cursor` to continue a paginated scan, the CLI does not inject a default direction — the scan keeps the direction it started with.

Inline charts always render chronologically (left-to-right in time) regardless of sort direction.

### Catalog Flags (paginated)

`catalog` commands list available instruments and accept pagination plus per-product filters:

```
    --exchange         Filter by exchange (market-dependent)
    --currency         Filter by base currency (BTC, ETH, SOL)
    --maturity         Filter by expiry (e.g. 26JUN26)            [futures, perps, options]
    --option-type      Filter: C (call) or P (put)                 [options]
    --strike-min       Min strike price                            [options]
    --strike-max       Max strike price                            [options]
    --quote-currency   Filter by quote currency (USDT, USDC, USD)  [spot]
    --category         Filter by market category                   [predictions]
    --event            Filter by event slug                        [predictions]
    --keyword          Keyword search                              [predictions]
-n, --limit            Max records (1-1000)
    --cursor           Pagination cursor from previous response
```

### Snapshot Flags

`snapshot` commands return a complete point-in-time view of all matching instruments — they do **not** accept `-n`/`--limit`, `--start`/`--end`, `-r`/`--resolution`, `-p`/`--period`, or `--cursor`. Filter the response with the flags below, or trim downstream with `jq` / `head`.

```
    --currency        Filter by currency: BTC, ETH
    --quote-currency  Filter by quote currency: USDT, USDC, USD     [spot only]
    --date            Snapshot datetime in ISO 8601 (defaults to now)
    --exchange        Exchange override (market-dependent)
```

```bash
# Wrong — snapshot does not paginate
laevitas futures snapshot --currency BTC -n 3      # ✗ unknown flag

# Right — fetch the full snapshot, trim downstream
laevitas futures snapshot --currency BTC -o json | jq '.data[:3]'
```

## Output Contract

The CLI auto-detects output:

- **Interactive terminal** → colored table format
- **Piped/redirected** → JSON (machine-readable)

Override with `-o json`, `-o table`, or `-o csv`.

```bash
# Human-readable
laevitas perps carry BTC-PERPETUAL

# Machine-readable (piped)  — note: data lives under .data
laevitas perps carry BTC-PERPETUAL | jq '.data[0].funding_rate_close'

# Explicit JSON
laevitas perps carry BTC-PERPETUAL -o json

# CSV for spreadsheets
laevitas perps carry BTC-PERPETUAL -o csv > funding.csv
```

### REST JSON Envelope

REST commands using `-o json` are wrapped in a stable envelope so agents can parse one shape for both success and failure:

```json
// success
{
  "success": true,
  "data": [ ... ],
  "meta": {
    "next_cursor": "...",
    "count": 100,
    "auth": "api-key",
    "credits_remaining": 950,
    "latency_ms": 247
  }
}

// failure (printed to stdout, exit code is non-zero)
{
  "success": false,
  "error": {
    "message": "API key invalid or expired...",
    "code": "AUTH_INVALID",
    "status": 401,
    "endpoint": "/api/v1/perpetuals/carry"
  }
}
```

**Stable error codes for branching:** `AUTH_INVALID`, `AUTH_FORBIDDEN`, `RATE_LIMITED`, `PAYMENT_REQUIRED`, `WALLET_NOT_CONFIGURED`, `INSUFFICIENT_BALANCE`, `PAYMENT_REJECTED`, `PAYMENT_UNCONFIRMED`, `BAD_REQUEST`, `NOT_FOUND`, `SERVER_ERROR`, `NETWORK_ERROR`, `UNKNOWN_ERROR`. Use `.error.code` rather than `.error.message` (which is human-readable and may change).

`-o table` and `-o csv` are not enveloped — they format `.data` directly. The envelope is JSON-only.

### WebSocket NDJSON

`laevitas ws ...` is a streaming command, not a REST request. In a terminal it renders a live TUI. When piped or forced with `-o json`, it emits newline-delimited JSON:

```json
{"channel":"trades.perpetuals.binance.BTCUSDT","data":{...}}
```

Read one object per line. Reconnect warnings and slow-consumer warnings are diagnostic output, not market data.

## Agent Integration

The CLI is designed to be used by AI agents (Claude, GPT, Codex, etc.) as a native tool.

### Why agents love CLIs

- **No SDK needed** — any agent with terminal access can use it
- **Structured REST output** — `-o json` returns a stable `{success,data,meta}` envelope
- **Streaming output** — `ws` emits NDJSON when piped
- **Composable** — pipe, filter, combine with `jq`, `awk`, other CLIs
- **Discoverable** — `--help` on every command, plus `laevitas commands -o json` for a full machine-readable manifest
- **Deterministic** — same input → same output
- **Self-diagnosing** — `laevitas doctor` validates auth, config, API reachability, and wallet state in one shot

### Introspection (v0.9.0+)

```bash
# Full command manifest — every path, flag, arg, example
laevitas commands -o json

# Narrow by substring
laevitas commands --filter ws

# Find streaming-only commands
laevitas commands -o json | jq '.data.commands[] | select(.streaming) | .path'

# Health check — pass/warn/fail/skipped per check
laevitas doctor
laevitas doctor -o json | jq '.data.summary'
```

### Agent examples

```bash
# "What's the current BTC futures term structure?"
laevitas futures snapshot --currency BTC -o json | jq '[.data[] | {instrument: .instrument_name, basis: .mark_price - .index_price, days: .days_to_expiry, carry: .annualized_carry}]'

# "Is funding positive or negative right now?"
laevitas perps carry BTC-PERPETUAL -o json -n 1 | jq '.data[0].funding_rate_close'

# "Show me the biggest BTC options trades today"
laevitas options trades --currency BTC --sort premium_usd --sort-dir DESC -n 10 -o json

# "What does the vol surface look like?"
laevitas options vol-surface snapshot --currency BTC -o json | jq '[.data[] | {maturity, atm_iv, skew_25d}]'

# "What's the probability of Bitcoin reaching 250k?"
laevitas predictions ohlcvt will-bitcoin-reach-250000-YES -o json -n 1 | jq '.data[0].close'

# Combined pipeline: find the highest-carry future and get its order book
BEST=$(laevitas futures snapshot --currency BTC -o json | jq -r '.data | sort_by(.annualized_carry) | last | .instrument_name')
laevitas futures orderbook "$BEST" -o json

# Historical orderbook metrics: table is compact, JSON/CSV keep every metric column
laevitas perps orderbook BTCUSDT --exchange binance -p 1h -r 1m
laevitas perps orderbook BTCUSDT --exchange binance -p 1h -r 1m -o json

# Spot reference price for derivatives basis calculation
laevitas spot ohlcvt BTCUSDT -p 24h -o json -n 1 | jq '.data[0].close'

# Browse all active BTC perpetuals across exchanges
laevitas instruments list --market-type perpetual --base-currency BTC -o json

# Full contract specification for a single instrument
laevitas instruments detail BTC-PERPETUAL --exchange deribit -o json

# Realized volatility (snapshot — latest reading)
laevitas analytics rv --instrument BTC-PERPETUAL --window-days 30 -o json

# Realized volatility (historical time-series, 30d daily)
laevitas analytics rv --instrument BTC-PERPETUAL --window-days 30 -p 30d -r 1d -o json

# Live perpetuals trades on Binance — NDJSON stream, one event per line
laevitas ws perpetuals trades binance:BTCUSDT

# OHLC ticker stream for two options at once, 5m candles
laevitas ws options ticker deribit:BTC-30JAN26-100000-C,deribit:BTC-30JAN26-110000-C --tf 5m

# Append a live spot tape to a file for later replay
laevitas ws spot trades binance:BTCUSDT > btc-spot.ndjson

# Live forced-close events (liquidations) on the most active perps
laevitas ws perpetuals liquidations binance:BTCUSDT,bybit:BTCUSDT,okx:BTC-USDT-SWAP

# Live L2 order book — single pair opens straight into the centre-price ladder
laevitas ws perpetuals book binance:BTCUSDT

# Multi-pair book scan — list view; press Enter to drill into a ladder
laevitas ws perpetuals book binance:BTCUSDT,bybit:BTCUSDT,okx:BTC-USDT-SWAP

# Wildcards (`*`) — every BTCUSDT perp book across all venues at once
laevitas ws perpetuals book "*:BTCUSDT"

# Wildcards firehose — every perpetual liquidation across every exchange
laevitas ws perpetuals liquidations "*:*"

# Error-aware REST extraction — works for both success and failure
RESP=$(laevitas perps carry BTC-PERPETUAL -p 1h -o json)
if [ "$(echo "$RESP" | jq -r '.success')" = "true" ]; then
  echo "$RESP" | jq '.data[0].funding_rate_close'
else
  echo "$RESP" | jq -r '"Error: \(.error.code) — \(.error.message)"'
fi
```

> **Note on examples:** instrument names like `BTC-26JUN26` in `--help` output are computed dynamically from today's date — the CLI substitutes a plausible near-term quarterly expiry at runtime. Examples in `--help` will always look current; they may not always match a *real* exchange listing exactly. Use `laevitas futures catalog --currency BTC` (or the equivalent `perps`/`options`/`spot` catalog) to discover real active instruments.

### Claude / Codex Skill

The fastest path is the installable Agent Skill — `npx skills add laevitas/cli` (see [Add the CLI skill](#add-the-cli-skill-ai-assistants) above). It bundles the full operating guide: REST/WS contracts, error codes, auth paths, and the instrument-discovery workflow. The source lives at [`skills/laevitas-cli/`](skills/laevitas-cli/).

For a lighter touch — or an agent without skill support — point it at the `--help` output, run `laevitas commands -o json` for the machine-readable manifest, or paste this into your system prompt:

```
The laevitas CLI provides REST and WebSocket crypto market data. For REST commands, always use -o json and parse .success before reading .data or .error.
- laevitas futures snapshot --currency BTC -o json  (all BTC futures)
- laevitas perps carry <instrument> -o json          (funding/carry)
- laevitas options flow --currency BTC -o json      (options flow)
- laevitas options vol-surface snapshot --currency BTC      (vol surface)
- laevitas spot ohlcvt BTCUSDT -o json              (spot reference price)
- laevitas instruments list --market-type perpetual -o json (instrument discovery)
- laevitas ws perpetuals trades binance:BTCUSDT     (NDJSON live stream)
- laevitas predictions catalog --keyword <term>     (prediction markets)
Use .data for REST result rows. WebSocket events are one JSON object per line.
```

## Authentication

Three user-facing REST auth paths (plus in-cluster `LAEVITAS_INTERNAL_TOKEN`), configurable via `login`, `config`, and `wallet`.

### OAuth Login (Recommended — Unified REST + `ask`)

```sh
laevitas login                             # browser PKCE S256 login (loopback 127.0.0.1)
laevitas login --no-browser                # print authorize URL without opening a browser
laevitas login --device                    # headless / SSH / CI device-code flow
laevitas whoami [-o json]                  # inspect active auth, plan, scopes, history limit
laevitas logout [-o json]                  # revoke tokens via /oauth/revoke & remove local file
```

Tokens are stored per API origin with `0600` permissions in `~/.config/laevitas/oauth-<hash>.json` (never in `config.json`), auto-refresh transparently, and authenticate both market-data REST commands and `laevitas ask`. OAuth tokens are never sent to `/x402/*` or `/agents/*` endpoints and never fall back to x402 payments.

### API Key

```sh
laevitas config init                       # interactive, picks API key path
laevitas config set api_key <key>          # non-interactive
LAEVITAS_API_KEY=<key> laevitas …          # env override
```

### x402 Wallet (Pay Per Request, USDC on Base)

Pay per request with an EVM wallet — no signup, no API key. Each request triggers an on-chain payment if no credit token is cached; subsequent requests use the cached token until it expires.

A payment buys a bundle of credits (currently 100 for $0.10 USDC). Each request draws credits by the age of the oldest data it asks for: 1 credit up to 1 year back, 5 for 1–3 years, 10 beyond. Empty results are not charged, and `laevitas wallet credits` shows what is left. Retained history and the v1-compatible history routes are payable the same way.

```sh
laevitas wallet                            # show address, credits, auth mode
laevitas wallet init                       # interactive: paste private key
laevitas wallet set-key 0x<hex>            # non-interactive
laevitas wallet address                    # pipe-friendly address
laevitas wallet credits                    # pipe-friendly credit count

LAEVITAS_WALLET_KEY=0x<hex> laevitas …     # env override for REST wallet agents
LAEVITAS_AUTH=x402 laevitas …              # force wallet path even if API key is configured
```

WebSocket streaming currently requires API-key authentication. x402 and OAuth are REST-only until the streaming gateway supports them.

When multiple credentials are configured, the `auth` config field decides:

- `auto` (default) — `LAEVITAS_INTERNAL_TOKEN` > API key > OAuth session > x402 wallet.
- `api-key` — always use API key, ignore OAuth and wallet.
- `oauth` — always use OAuth Bearer session (overridden if `LAEVITAS_API_KEY` env var is explicitly set without `LAEVITAS_AUTH`).
- `credits` — spend prepaid credits only without automatic on-chain payment signing.
- `x402` — always use wallet, ignore API key and OAuth.

Set via `laevitas config set auth <mode>` or `LAEVITAS_AUTH`.

## Configuration

Config is stored at `~/.config/laevitas/config.json`:

```json
{
  "api_key": "your-api-key",
  "wallet_key": "0x...",
  "auth": "auto",
  "base_url": "https://apiv2.laevitas.ch",
  "exchange": "deribit",
  "output": "auto"
}
```

OAuth tokens (when present) live separately per API origin at `~/.config/laevitas/oauth-<hash>.json` (`0600`), and cached x402 credit tokens live separately at `~/.config/laevitas/x402-token`.

Environment variables override config file values:

| Variable | Description |
|----------|-------------|
| `LAEVITAS_API_KEY` | API key |
| `LAEVITAS_WALLET_KEY` | Hex-encoded EVM private key for x402 |
| `LAEVITAS_AUTH` | `auto` / `api-key` / `oauth` / `credits` / `x402` |
| `LAEVITAS_BASE_URL` | API base URL |
| `LAEVITAS_EXCHANGE` | Default exchange |
| `LAEVITAS_OUTPUT` | Default output format |

## Build from Source

```bash
git clone https://github.com/laevitas/cli.git
cd cli
make build       # → bin/laevitas
make install     # → $GOPATH/bin/laevitas
make release     # → dist/ (all platforms)
```

## License

MIT

## Wallet agents

Use `laevitas agent catalog` and `laevitas agent sample` without credentials.
`laevitas wallet init --generate` creates a dedicated local wallet without printing
its key. Sign in with `laevitas agent login`, then inspect `account`, `balance`
and `usage`. Quote a product with `agent quote`; pay only after reviewing it,
using `agent pay CHECKOUT_ID --max-usdc LIMIT`. Check `agent status` after any
interruption. `wallet credits` reads the live balance.

API keys require active Agent Enterprise (25% below the same Enterprise billing
period). Manage them with `agent keys list`, `create --label NAME` and
`revoke KEY_ID`. `agent logout` revokes the local management session.

`agent mcp` connects stdio MCP clients using existing credits or an Enterprise key.
`agent partner inspect` and `agent partner ask` support signed 6022 discovery and
A2A messages without automatic partner payments. [Welcome connection details](examples/agents/partner-6022.md)
support `--origin https://agents.laevitas.ch --signer 0x0E0ea97e037d079a36EDeb37824c1bE0E2BA0F4C`
from v0.12.3. The onboarding website redirects discovery to the signed Railway
documents; messages use the canonical endpoint in the verified Agent Card.
Welcome's free Polygon access requires a zero-amount x402 v2 signature; the CLI
reports the challenge and does not sign it. Never automatically accept a paid
offer. `LAEVITAS_AUTH=credits` prevents
automatic on-chain purchases; `LAEVITAS_CONFIG_DIR` isolates local credentials.

See [complete commands and flags](skills/laevitas-cli/reference/agents.md) and
[Hermes, Muse, Grok Bot, chat, Telegram and partner examples](examples/agents/README.md).

### Free starter credits

Run `laevitas update` and use your existing locally configured wallet. A newly generated empty wallet does not qualify for free live-data credits; `laevitas agent sample` remains free.
Run `laevitas agent login` and `laevitas agent claim`. The claim requires a verified wallet signature, accepts no wallet or amount arguments, and never signs a payment.
The live `agent catalog` publishes `starterOffer.eligibility` and `starterOffer.limits` (1,000 credits at launch). Eligibility requires three outgoing transactions confirmed at least seven days ago on Base/Solana mainnet, or a completed agent purchase of at least $1. Daily IP and global limits apply. One grant per wallet across sessions and networks; a duplicate returns HTTP 200 with `alreadyClaimed:true` and the original `creditsGranted`, adding no credits. Missing sign-in returns 401, ineligibility 403, limits 429, and unavailable eligibility checks 503. Credits have no expiry. Never buy a pack automatically to unlock a claim.
Use `agent balance` and `agent usage` to inspect the balance and starter claim. Claimed credits cover live REST and MCP. Connect `laevitas agent mcp` in your MCP client; it spends existing credits without buying more automatically.
When credits run out, request a credit-pack quote and approve its price explicitly. API keys still require paid Agent Enterprise.
Browser onboarding: https://app.laevitas.ch/claim.
