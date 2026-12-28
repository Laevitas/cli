# Authentication

Four REST auth paths with strict precedence; WebSocket is API-key only today.

## Auth precedence (`auto` mode)

1. `LAEVITAS_INTERNAL_TOKEN` (in-cluster harness only; pinned to internal API v2 hosts + loopback)
2. Explicit `LAEVITAS_API_KEY` or configured API key in `~/.config/laevitas/config.json`
3. **OAuth session** from `laevitas login` (stored per API origin in `~/.config/laevitas/oauth-<hash>.json` with `0600` perms)
4. x402 wallet / prepaid credits fallback

## OAuth login (recommended for humans & unified REST + `ask`)

```bash
laevitas login                       # Browser PKCE S256 login (loopback 127.0.0.1)
laevitas login --no-browser          # Print authorize URL without launching a browser
laevitas login --device              # Headless / SSH / CI device-code flow
laevitas whoami [-o json]            # Show auth method, email, plan, scopes, history limit, expiry
laevitas logout [-o json]            # Revoke tokens via /oauth/revoke and delete local 0600 file
```

- Requests `read`, `ask`, and `offline_access` scopes so one login authenticates both market-data REST commands and `laevitas ask`.
- Access tokens auto-refresh transparently via `POST /oauth/token` (proactively within 60s of expiry and once on HTTP 401).
- **Fail closed:** OAuth Bearer tokens are never sent to `/x402/*` or `/agents/*` routes (rejected locally with HTTP 403), never fall back to x402 payments on 401/403, are never stored in `config.json`, and are always redacted (`[redacted]`) in `--verbose` logs.
- `laevitas ask` checks explicit `LAEVITAS_ACCESS_TOKEN` first, then uses the stored OAuth session for the environment-matched API origin, then legacy `~/.config/laevitas/session.json`. It fails closed if `LAEVITAS_INTERNAL_TOKEN` is set and never uses `LAEVITAS_API_KEY`.

## API key

```bash
LAEVITAS_API_KEY=<key> laevitas …          # env override (takes precedence over OAuth)
laevitas config set api_key <key>          # persist to ~/.config/laevitas/config.json
laevitas config init                       # interactive setup
```

Required for `ws` streaming.

## x402 wallet (pay-per-request, USDC on Base)

```bash
LAEVITAS_WALLET_KEY=0x<hex> laevitas …     # env override
laevitas wallet set-key 0x<hex>            # persist
laevitas wallet show -o json               # inspect state without spending credits
```

Each request triggers an on-chain payment if no credit token is cached. After the first payment the API issues a JWT credit token cached at `~/.config/laevitas/x402-token` and reused until it expires. **REST only** — calling `laevitas ws` on the wallet path returns a clear error; switch to API-key auth for streaming.

Credits are drawn by the age of the oldest data a request asks for: **5 credits** up to 1 year back, **25** for 1–3 years, **50** beyond (current data and snapshots cost 5). A payment buys a bundle of credits (currently 100 for $0.10 USDC); empty results are not charged. Retained history and the v1-compatible history routes are payable the same way.

## Choosing the path

`LAEVITAS_AUTH=auto|api-key|oauth|credits|x402` controls preference when multiple credentials are configured. Default `auto` = API key > OAuth session > x402 wallet.

Read `.meta.auth` on every response to confirm which path served it: `oauth`, `api-key`, `credit` (cached x402 token), `on-chain` (fresh payment), or `internal`.

## Budget-aware loop (wallet path)

Self-throttle by reading `.meta.credits_remaining` after each request and handling the 402-family error codes. Budget in credits, not requests: a normal request draws 5, and data older than a year draws 25 or 50.

```bash
export LAEVITAS_WALLET_KEY=0x...
BUDGET=100

while …; do
  RESP=$(laevitas perps carry BTC-PERPETUAL -p 1h -o json)
  if [ "$(echo "$RESP" | jq -r '.success')" = "false" ]; then
    case "$(echo "$RESP" | jq -r '.error.code')" in
      INSUFFICIENT_BALANCE)  echo "fund $(echo "$RESP" | jq -r '.error.wallet_address')"; exit 2 ;;
      WALLET_NOT_CONFIGURED) echo "set LAEVITAS_WALLET_KEY"; exit 2 ;;
      RATE_LIMITED)          sleep 2; continue ;;
      *)                     echo "$RESP" | jq -r '.error.message'; exit 1 ;;
    esac
  fi

  echo "$RESP" | jq '.data[0]'
  remaining=$(echo "$RESP" | jq -r '.meta.credits_remaining // empty')
  if [ -n "$remaining" ] && [ "$remaining" -lt "$BUDGET" ]; then
    echo "credits below threshold ($remaining); stopping"; break
  fi
done
```

`laevitas doctor` validates auth locally (it decodes the wallet key without dialing chain) and never costs money.

## Agent credits and Enterprise

`LAEVITAS_AUTH=credits` disables automatic on-chain purchases. Start with
`laevitas agent login`; buy credits with a reviewed `agent quote` and explicit
`agent pay --max-usdc`. `agent balance` and `agent usage` read the shared wallet
balance and activity. API keys require paid Agent Enterprise. See
[agent commands](agents.md) for all flags, renewals and MCP setup.
