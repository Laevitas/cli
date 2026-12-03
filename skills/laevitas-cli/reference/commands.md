# Commands & instrument formats

Every command group, its subcommands, and the instrument-name format each expects. For the authoritative live list use `laevitas commands --read-only -o json` — it emits one entry per command with `path`, `read_only`, `intent`, `answers`, `args`, `flags`, `examples`, `requires_auth`, `streaming`, and `output_modes`.

## Quick intent table

| Trader question | Command |
|---|---|
| Largest options block trades (up to 30d) | `laevitas options trades --currency BTC --block-only --sort notional --top-n 10 -p 30d -o json` |
| Multi-day top block trades grouped by block ID | `laevitas options trades-summary --currency BTC --group-by block_trade_id --block-only --sort-by notional -p 7d -n 10 -o json` |
| All legs of a specific block trade | `laevitas options trades --currency BTC --block-trade-id <id> -o json` |
| Single option live mark, IV, Greeks, OI | `laevitas options snapshot --instrument BTC-27MAR26-100000-C -o json` |
| Dealer GEX & gamma flip summary | `laevitas options gex latest --currency BTC -o json` |
| Dealer GEX call/put walls by strike | `laevitas options gex strikes --currency BTC -o json` |
| Dealer GEX spot profile / zero-gamma curve | `laevitas options gex profile --currency BTC -o json` |
| Single perp / future / spot live snapshot | `laevitas perps\|futures\|spot snapshot --instrument <name> -o json` |
| Realized vol vs implied vol | `laevitas analytics realized-volatility --instrument BTC-PERPETUAL --window-days 30 -o json` |
| Ask the Laevitas AI analyst (user account login) | `laevitas ask "<question>" [--follow-up] [-o json]` |

## Futures (dated contracts)

```bash
laevitas futures catalog [--exchange deribit|binance]
laevitas futures snapshot [--currency BTC|ETH] [--instrument <instrument>] [--date ISO]
laevitas futures ohlcvt <instrument> [-p PERIOD] [-r RESOLUTION] [-n LIMIT]
laevitas futures oi <instrument> [-p PERIOD] [-r RESOLUTION] [-n LIMIT]
laevitas futures carry <instrument> [-p PERIOD] [-r RESOLUTION] [-n LIMIT]
laevitas futures trades <instrument> [-p PERIOD] [-n LIMIT]
laevitas futures volume <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas futures level1 <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas futures orderbook <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas futures orderbook-raw <instrument> [-p PERIOD]
laevitas futures ticker <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas futures ref-price <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas futures metadata <instrument>
```

Instrument format: `BTC-27MAR26`, `ETH-26JUN26` (currency-DDMMMYY expiry).

## Perpetual swaps

```bash
laevitas perps catalog [--exchange deribit|binance]
laevitas perps snapshot [--currency BTC|ETH] [--instrument <instrument>] [--date ISO]
laevitas perps carry <instrument> [-p PERIOD] [-r RESOLUTION] [-n LIMIT]
laevitas perps ohlcvt <instrument> [-p PERIOD] [-r RESOLUTION] [-n LIMIT]
laevitas perps oi <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas perps trades <instrument> [-p PERIOD] [-n LIMIT]
laevitas perps volume <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas perps level1 <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas perps orderbook <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas perps orderbook-raw <instrument> [-p PERIOD]
laevitas perps ticker <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas perps ref-price <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas perps metadata <instrument>
```

Deribit instruments: `BTC-PERPETUAL`, `ETH-PERPETUAL`. Binance: `BTCUSDT`, `ETHUSDT`, `SOLUSDT` (pass `--exchange binance`).

`carry` is the funding/basis command — `funding_rate_close`, `mark_price`, `index_price` per row.

## Options

```bash
laevitas options catalog
laevitas options snapshot --currency BTC|ETH | --instrument <instrument> [--date ISO]
laevitas options flow --currency BTC|ETH [--min-premium N] [--top-n N]
laevitas options trades --currency BTC|ETH [--block-trade-id ID] [--direction buy|sell] [--type C|P] [--maturity 28MAR26] [--block-only] [--sort premium_usd|notional|amount|timestamp] [--top-n N] [-p 30d]
laevitas options trades --instrument <instrument>
laevitas options trades-summary --currency BTC|ETH --group-by exchange|instrument_name|strike|maturity|option_type|direction|strategy|block_trade_id [--sort-by volume|notional|premium_usd] [--block-only] [-p PERIOD] [-n LIMIT]
laevitas options ohlcvt <instrument> [-p PERIOD] [-r RESOLUTION] [-n LIMIT]
laevitas options oi <instrument> [-p PERIOD] [-r RESOLUTION] [-n LIMIT]
laevitas options volatility <instrument> [-p PERIOD] [-r RESOLUTION] [-n LIMIT]
laevitas options level1 <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas options ticker <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas options volume <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas options ref-price <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas options metadata <instrument>
```

Instrument format: `BTC-27MAR26-70000-C` (currency-maturity-strike-type; `C` = call, `P` = put).

### Dealer GEX (under options)

```bash
laevitas options gex catalog [--currency BTC] [--exchange deribit]
laevitas options gex latest --currency BTC|ETH [--date ISO] [-n LIMIT]
laevitas options gex history --currency BTC|ETH [-p PERIOD] [--start ISO] [--end ISO] [--sort-dir ASC|DESC] [-n LIMIT]
laevitas options gex strikes --currency BTC|ETH [--date ISO] [--expiry 28MAR26] [--strike-min N] [--strike-max N] [--contribution-basis weighted|raw] [--min-abs-contribution N] [--include-expiries] [--cursor CURSOR] [-n LIMIT] [--sort-dir ASC|DESC]
laevitas options gex term-structure --currency BTC|ETH [--date ISO] [--expiry 28MAR26] [-n LIMIT] [--sort-dir ASC|DESC]
laevitas options gex profile --currency BTC|ETH [--date ISO] [--profile-group GROUP] [--strike-min N] [--strike-max N] [--cursor CURSOR] [-n LIMIT] [--sort-dir ASC|DESC]
```

### Volatility surface (under options)

```bash
laevitas options vol-surface snapshot --currency BTC|ETH [--date ISO] [-r RESOLUTION]
laevitas options vol-surface term-structure --currency BTC|ETH [--date ISO] [-r RESOLUTION]
laevitas options vol-surface history --currency BTC|ETH --maturity 28MAR26 [-p PERIOD] [-r RESOLUTION]
```

Returns ATM IV, 25-delta call/put IV, skew, and butterfly per maturity/tenor. Note the path mirrors the API: `options vol-surface …`, not a top-level command.

## Spot markets

```bash
laevitas spot catalog [--exchange binance|coinbase|bybit|okx|kraken] [--currency BTC] [--quote-currency USDT|USDC|USD] [-n LIMIT]
laevitas spot snapshot --exchange binance [--currency BTC] [--instrument BTCUSDT] [--quote-currency USDT] [--date ISO]
laevitas spot metadata <instrument> --exchange binance
laevitas spot ohlcvt <instrument> [-p PERIOD] [-r RESOLUTION] [-n LIMIT]
laevitas spot ticker <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas spot volume <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas spot level1 <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas spot orderbook <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas spot orderbook-raw <instrument> [-p PERIOD]
laevitas spot trades [<instrument>] [--currency BTC] [--quote-currency USDT] [--direction buy|sell] [--min-quote-amount N] [--top-n N]
```

Instrument format: `BTCUSDT`, `BTC-USD`, `ETHUSDC` (exchange-specific). **Default exchange is `binance`** — Deribit does not trade spot, so spot commands fall back to Binance even when the global default exchange is Deribit. Use spot as the reference-price layer for basis: `(perp_mark − spot_close)` is perp basis; `(future_mark − spot_close)` is the cash-and-carry premium.

## Cross-product instruments registry

```bash
laevitas instruments list [--market-type spot|perpetual|future|option] [--exchange EX] [--base-currency BTC] [--quote-currency USD] [--status active|expired|all] [--name PATTERN] [--margin-type linear|inverse] [--option-type call|put] [--expiry-from ISO] [--expiry-to ISO] [-n LIMIT]
laevitas instruments detail <instrument> --exchange EX
```

Use `instruments list` for cross-product queries ("every active BTC option across all venues"); use the product-specific `catalog` for product-scoped browsing. `instruments detail` returns one instrument's full contract spec including the raw exchange payload.

## Analytics

```bash
# Snapshot mode (latest readings — no time flags)
laevitas analytics realized-volatility --instrument <instrument> [--window-days 7|30|60|90|180|365] [--estimator close_to_close|parkinson|garman_klass] [--frequency daily|hourly] [--currency BTC]

# Historical mode (time-series — pass any of -p / --start / --end / -n)
laevitas analytics rv --instrument BTC-PERPETUAL --window-days 30 -p 30d -r 1d
```

`analytics rv` ≡ `analytics realized-volatility`. Values are annualised percentages (`38.76` = 38.76%). Snapshot mode returns one row per `(estimator, frequency, window_days)` matching the filters; pass `--estimator` and `--frequency` to narrow to one row. Passing any time flag switches to historical mode.

## Prediction markets (Polymarket)

```bash
laevitas predictions catalog [--keyword TERM] [--category CATEGORY] [-n LIMIT]
laevitas predictions categories
laevitas predictions snapshot [--category CATEGORY] [--event EVENT_SLUG]
laevitas predictions ohlcvt <instrument> [-p PERIOD] [-r RESOLUTION] [-n LIMIT]
laevitas predictions trades <instrument> [-p PERIOD] [-n LIMIT]
laevitas predictions ticker <instrument> [-p PERIOD] [-r RESOLUTION]
laevitas predictions orderbook <instrument>
laevitas predictions metadata <instrument>
```

Instrument format: `{market-slug}-YES` or `{market-slug}-NO`. The `close` of a `-YES` market is the implied probability (0–1). Discover slugs with `predictions catalog --keyword <term>`.

## Account authentication & AI Assistant (`login`, `logout`, `whoami`, `ask`)

```bash
laevitas login [--device] [--no-browser] [-o json]
laevitas whoami [-o json]
laevitas logout [-o json]
laevitas ask "<question>" [--agent ID] [--session ID] [--follow-up] [--backend-url URL] [-o json]
```

`laevitas login` signs in via OAuth 2.0 (`read`, `ask`, `offline_access`) using browser PKCE or `--device` for headless environments. Both REST market-data commands and `laevitas ask` share this unified OAuth session (with automatic refresh via `/oauth/token`). `laevitas ask` falls back to `LAEVITAS_ACCESS_TOKEN` or legacy `~/.config/laevitas/session.json` and never uses `LAEVITAS_API_KEY` or `LAEVITAS_INTERNAL_TOKEN`.

## Local / setup commands (no auth)

```bash
laevitas version                   # current version (no leading v internally)
laevitas commands --read-only      # intent-mapped read-only manifest (JSON default)
laevitas agent sample --offline    # deterministic embedded synthetic sample (no network)
laevitas doctor                    # health check: config, auth, API, WS, wallet
laevitas login [--device]          # OAuth sign-in (browser PKCE or device flow)
laevitas logout                    # revoke OAuth tokens and clear local session
laevitas whoami                    # active auth method, email, plan, scopes, expiry
laevitas config init|show|set|unset|path
laevitas wallet show|init|set-key|unset|address|credits
laevitas update                    # self-update from GitHub Releases
```

## Common multi-step patterns

```bash
# Latest BTC funding rate
laevitas perps carry BTC-PERPETUAL -p 1h -n 1 -o json | jq '.data[0].funding_rate_close'

# Highest-carry future, then its order book
BEST=$(laevitas futures snapshot --currency BTC -o json | jq -r '.data | sort_by(.annualized_carry) | last | .instrument_name')
laevitas futures orderbook-raw "$BEST" -o json

# Perp basis vs spot
PERP=$(laevitas perps carry BTC-PERPETUAL -n 1 -o json | jq '.data[0].mark_price')
SPOT=$(laevitas spot ohlcvt BTCUSDT -n 1 -o json | jq '.data[0].close')
echo "basis: $(echo "$PERP - $SPOT" | bc)"

# Prediction-market probability
laevitas predictions ohlcvt <slug>-YES -n 1 -o json | jq '.data[0].close'
```
