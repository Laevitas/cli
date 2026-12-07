import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile, readdir } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { checkedChallenge } from '../src/wallet.js';
import { commandTimeoutMs, extractFlagValue, formatWelcomeText, isAskCommand, parseCommand, validateArgs, safeOutput } from '../src/commands.js';
import {
  OAUTH_CLIENT_ID,
  OAUTH_SCOPES,
  PENDING_TX_KEY,
  OAUTH_SESSION_KEY,
  advertisesScope,
  backendOriginForAPI,
  buildAuthorizeURL,
  canonicalOrigin,
  computeS256Challenge,
  constantTimeEqual,
  consumePendingTransaction,
  defaultOriginsForHost,
  discoverAskScopeSupport,
  discoverOAuthEndpoints,
  exchangeAuthorizationCode,
  generatePKCEAndState,
  isAllowedBackendOrigin,
  isAllowedOAuthOrigin,
  loadOAuthSession,
  negotiateOAuthScope,
  prepareOAuthLogin,
  redirectUriForOrigin,
  saveOAuthSession,
  savePendingTransaction,
} from '../src/oauth.js';

const testDir = path.dirname(fileURLToPath(import.meta.url));
const webDir = path.resolve(testDir, '..');

function memoryStorage() {
  const map = new Map();
  return {
    get length() { return map.size; },
    getItem: k => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => { map.set(String(k), String(v)); },
    removeItem: k => { map.delete(k); },
    clear: () => { map.clear(); },
  };
}

const origin = 'https://apiv2.laevitas.ch';
const browserOrigin = 'https://terminal.laevitas.ch';
const wallet = '0x1111111111111111111111111111111111111111';
const now = Date.parse('2026-11-06T12:00:00Z');
function challenge() {
  const c = { id:'11111111-1111-4111-8111-111111111111', audience:browserOrigin, apiOrigin:origin, address:wallet, kind:'base', network:'eip155:8453', nonce:'a'.repeat(32), token:'b'.repeat(64), issuedAt:new Date(now).toISOString(), expiresAt:new Date(now+300000).toISOString() };
  c.message = `terminal.laevitas.ch wants you to sign in with your Ethereum account:\n${wallet}\n\nSign in to Laevitas Agents. This does not authorize a payment or access to a dashboard account.\n\nURI: ${origin}/api/v1/agents\nVersion: 1\nChain ID: 8453\nNonce: ${c.nonce}\nIssued At: ${c.issuedAt}\nExpiration Time: ${c.expiresAt}`;
  return c;
}
test('only the exact, fresh wallet sign-in challenge reaches a signer', () => {
  const c = challenge(); assert.equal(checkedChallenge(c,wallet,'base',origin,browserOrigin,now),c.message);
  for (const change of [ {audience:origin}, {apiOrigin:'https://evil.example'}, {audience:'https://evil.example'}, {address:'0x2222222222222222222222222222222222222222'}, {kind:'solana'}, {network:'eip155:84532'}, {id:'invalid'}, {nonce:'invalid'}, {token:'invalid'}, {message:c.message+'\nApprove a payment'}, {issuedAt:'2026-11-06T11:55:00Z'}, {expiresAt:'2026-11-06T12:00:00Z'}, {expiresAt:'invalid'} ]) {
    assert.throws(() => checkedChallenge({...c,...change},wallet,'base',origin,browserOrigin,now));
  }
});
test('commands are argv, never a shell, and reject pasted secrets and local-only commands', () => {
  assert.deepEqual(parseCommand('laevitas perps carry "BTC-PERPETUAL" -o json'), ['perps','carry','BTC-PERPETUAL','-o','json']);
  assert.deepEqual(parseCommand('login'), ['login']);
  assert.deepEqual(parseCommand('whoami -o json'), ['whoami','-o','json']);
  assert.deepEqual(parseCommand('logout'), ['logout']);
  assert.deepEqual(parseCommand('ask "What is BTC funding?"'), ['ask','What is BTC funding?']);
  assert.equal(extractFlagValue(['--base-url', 'https://apiv2.devitas.ch', 'login'], '--base-url'), 'https://apiv2.devitas.ch');
  assert.equal(extractFlagValue(['login', '--base-url=https://apiv2.devitas.ch'], '--base-url'), 'https://apiv2.devitas.ch');
  assert.equal(isAskCommand(['ask', 'What is BTC funding?']), true);
  assert.equal(isAskCommand(['-o', 'json', '--base-url', 'https://apiv2.laevitas.ch', 'ask', 'hello']), true);
  assert.equal(isAskCommand(['perps', 'carry', 'BTC-PERPETUAL']), false);
  assert.equal(commandTimeoutMs(['ask', 'What is BTC funding?']), 300000);
  assert.equal(commandTimeoutMs(['-o', 'json', '--base-url', 'https://apiv2.laevitas.ch', 'ask', 'hello']), 300000);
  assert.equal(commandTimeoutMs(['perps', 'carry', 'BTC-PERPETUAL']), 120000);
  for (const text of ['agent catalog; curl evil', 'agent catalog | sh', 'agent catalog > token', 'agent catalog\nagent claim', '$(whoami)', 'agent "unfinished', 'wallet set-key 0x'+'1'.repeat(64), 'agent pay checkout --max-usdc 1']) assert.throws(() => parseCommand(text));
  assert.throws(() => validateArgs(['config','show']));
  assert.throws(() => validateArgs(['agent','login','0x'+'1'.repeat(64)]));
  assert.throws(() => validateArgs(['agent','catalog\nagent claim']));
  assert.throws(() => validateArgs(Array(101).fill('help')));
  assert.throws(() => validateArgs(['unrecognized', 'words']));
});
test('output cannot keep terminal controls or exceed the display limit', () => {
  assert.equal(safeOutput('\x1b[31mhello\x1b[0m\x1b]0;title\x07'), 'hello');
  assert.equal(safeOutput('x'.repeat(2*1024*1024)).length,1024*1024);
});

test('strict CSP, security headers, and ! Cache-Control detach + no-store on /oauth/callback are enforced', async () => {
  const headersRaw = await readFile(path.join(webDir, 'public/_headers'), 'utf8');
  const sections = new Map();
  let current = null;
  for (const line of headersRaw.split(/\r?\n/)) {
    const trimmed = line.trim();
    if (!trimmed || trimmed.startsWith('#')) continue;
    if (/^\s+/.test(line)) {
      const entry = sections.get(current);
      if (trimmed.startsWith('!')) {
        entry.ops.push({ op: 'detach', name: trimmed.slice(1).trim() });
      } else {
        const idx = line.indexOf(':');
        const name = line.slice(0, idx).trim();
        const value = line.slice(idx + 1).trim();
        entry.ops.push({ op: 'set', name, value });
        entry.headers[name] = value;
      }
    } else {
      current = trimmed;
      sections.set(current, { headers: {}, ops: [] });
    }
  }
  const globalHeaders = sections.get('/*')?.headers;
  assert.ok(globalHeaders, '/* header rule must exist');
  const csp = globalHeaders['Content-Security-Policy'];
  assert.ok(csp, 'CSP header must exist');
  assert.match(csp, /default-src 'none'/);
  assert.match(csp, /script-src 'self' 'wasm-unsafe-eval'/);
  assert.doesNotMatch(csp, /unsafe-inline/);
  assert.match(csp, /frame-ancestors 'none'/);
  assert.match(csp, /object-src 'none'/);
  assert.match(csp, /base-uri 'none'/);
  assert.match(csp, /form-action 'none'/);
  assert.match(csp, /connect-src 'self' https:\/\/apiv2\.laevitas\.ch https:\/\/apiv2\.devitas\.ch https:\/\/be\.laevitas\.ch https:\/\/be\.devitas\.ch;/);
  assert.equal(globalHeaders['Referrer-Policy'], 'no-referrer');
  assert.equal(globalHeaders['X-Frame-Options'], 'DENY');
  assert.equal(globalHeaders['X-Content-Type-Options'], 'nosniff');

  for (const route of ['/oauth/callback', '/oauth/callback.html', '/build.json']) {
    const rule = sections.get(route);
    assert.ok(rule, `${route} header rule must exist`);
    const detachIdx = rule.ops.findIndex(o => o.op === 'detach' && o.name === 'Cache-Control');
    const setIdx = rule.ops.findIndex(o => o.op === 'set' && o.name === 'Cache-Control' && o.value === 'no-store');
    assert.ok(detachIdx >= 0, `${route} must detach inherited Cache-Control via ! Cache-Control`);
    assert.ok(setIdx > detachIdx, `${route} must set Cache-Control: no-store after ! Cache-Control`);
  }
});

test('web-terminal source never uses localStorage and index.html has no inline scripts', async () => {
  const srcFiles = (await readdir(path.join(webDir, 'src'))).filter(f => f.endsWith('.js'));
  assert.ok(srcFiles.length >= 4);
  for (const file of srcFiles) {
    const content = await readFile(path.join(webDir, 'src', file), 'utf8');
    assert.doesNotMatch(content, /\blocalStorage\b/, `${file} must never reference localStorage`);
  }
  const html = await readFile(path.join(webDir, 'public/index.html'), 'utf8');
  assert.doesNotMatch(html, /<script(?![^>]*\bsrc=)/i, 'index.html must not contain inline scripts');
  assert.doesNotMatch(html, /\son[a-z]+\s*=/i, 'index.html must not contain inline event handlers');
  assert.match(html, /<meta name="referrer" content="no-referrer">/);
});

test('OAuth PKCE S256, state constant-time check, origin mapping, and single-use pending tx', async () => {
  assert.deepEqual(defaultOriginsForHost('terminal.laevitas.ch'), {
    dev: false,
    apiOrigin: 'https://apiv2.laevitas.ch',
    backendOrigin: 'https://be.laevitas.ch',
  });
  assert.deepEqual(defaultOriginsForHost('terminal.devitas.ch'), {
    dev: true,
    apiOrigin: 'https://apiv2.devitas.ch',
    backendOrigin: 'https://be.devitas.ch',
  });
  assert.deepEqual(defaultOriginsForHost('127.0.0.1'), {
    dev: true,
    apiOrigin: 'https://apiv2.devitas.ch',
    backendOrigin: 'https://be.devitas.ch',
  });
  assert.deepEqual(defaultOriginsForHost('localhost'), {
    dev: true,
    apiOrigin: 'https://apiv2.devitas.ch',
    backendOrigin: 'https://be.devitas.ch',
  });
  assert.equal(backendOriginForAPI('https://apiv2.laevitas.ch'), 'https://be.laevitas.ch');
  assert.equal(backendOriginForAPI('https://apiv2.devitas.ch'), 'https://be.devitas.ch');
  assert.equal(canonicalOrigin('https://APIV2.Laevitas.CH.:443/'), 'https://apiv2.laevitas.ch');
  assert.throws(() => canonicalOrigin('http://apiv2.laevitas.ch'));
  assert.throws(() => canonicalOrigin('https://user@apiv2.laevitas.ch'));
  assert.throws(() => canonicalOrigin('https://apiv2.laevitas.ch/api'));

  // Strict per-environment pinning:
  // 1. terminal.laevitas.ch -> ONLY apiv2.laevitas.ch / be.laevitas.ch
  assert.equal(isAllowedOAuthOrigin('https://apiv2.laevitas.ch', { hostname: 'terminal.laevitas.ch' }), true);
  assert.equal(isAllowedOAuthOrigin('https://apiv2.devitas.ch', { hostname: 'terminal.laevitas.ch' }), false);
  assert.equal(isAllowedOAuthOrigin('http://127.0.0.1:8080', { hostname: 'terminal.laevitas.ch' }), false);
  assert.equal(isAllowedOAuthOrigin('https://evil.example', { hostname: 'terminal.laevitas.ch' }), false);
  assert.equal(isAllowedBackendOrigin('https://be.laevitas.ch', { hostname: 'terminal.laevitas.ch' }), true);
  assert.equal(isAllowedBackendOrigin('https://be.devitas.ch', { hostname: 'terminal.laevitas.ch' }), false);
  assert.equal(isAllowedBackendOrigin('http://127.0.0.1:8080', { hostname: 'terminal.laevitas.ch' }), false);

  // 2. terminal.devitas.ch -> ONLY apiv2.devitas.ch / be.devitas.ch
  assert.equal(isAllowedOAuthOrigin('https://apiv2.devitas.ch', { hostname: 'terminal.devitas.ch' }), true);
  assert.equal(isAllowedOAuthOrigin('https://apiv2.laevitas.ch', { hostname: 'terminal.devitas.ch' }), false);
  assert.equal(isAllowedOAuthOrigin('http://127.0.0.1:8080', { hostname: 'terminal.devitas.ch' }), false);
  assert.equal(isAllowedBackendOrigin('https://be.devitas.ch', { hostname: 'terminal.devitas.ch' }), true);
  assert.equal(isAllowedBackendOrigin('https://be.laevitas.ch', { hostname: 'terminal.devitas.ch' }), false);
  assert.equal(isAllowedBackendOrigin('http://127.0.0.1:8080', { hostname: 'terminal.devitas.ch' }), false);

  // 3. loopback -> dev + loopback ONLY (NEVER prod apiv2.laevitas.ch / be.laevitas.ch)
  assert.equal(isAllowedOAuthOrigin('https://apiv2.devitas.ch', { hostname: '127.0.0.1' }), true);
  assert.equal(isAllowedOAuthOrigin('http://127.0.0.1:8080', { hostname: '127.0.0.1' }), true);
  assert.equal(isAllowedOAuthOrigin('http://localhost:8080', { hostname: 'localhost' }), true);
  assert.equal(isAllowedOAuthOrigin('https://apiv2.laevitas.ch', { hostname: '127.0.0.1' }), false);
  assert.equal(isAllowedOAuthOrigin('https://apiv2.laevitas.ch', { hostname: 'localhost' }), false);
  assert.equal(isAllowedBackendOrigin('https://be.devitas.ch', { hostname: '127.0.0.1' }), true);
  assert.equal(isAllowedBackendOrigin('http://127.0.0.1:8080', { hostname: '127.0.0.1' }), true);
  assert.equal(isAllowedBackendOrigin('https://be.laevitas.ch', { hostname: '127.0.0.1' }), false);
  assert.equal(isAllowedBackendOrigin('https://be.laevitas.ch', { hostname: 'localhost' }), false);

  assert.equal(redirectUriForOrigin('https://terminal.laevitas.ch'), 'https://terminal.laevitas.ch/oauth/callback');

  const p1 = await generatePKCEAndState();
  const p2 = await generatePKCEAndState();
  assert.equal(p1.codeVerifier.length, 43);
  assert.equal(p1.state.length, 43);
  assert.equal(p1.codeChallengeMethod, 'S256');
  assert.notEqual(p1.codeVerifier, p2.codeVerifier);
  assert.notEqual(p1.state, p2.state);
  assert.equal(await computeS256Challenge(p1.codeVerifier), p1.codeChallenge);

  assert.equal(constantTimeEqual(p1.state, p1.state), true);
  assert.equal(constantTimeEqual(p1.state, p2.state), false);
  assert.equal(constantTimeEqual(p1.state, p1.state.slice(0, -1)), false);
  assert.equal(constantTimeEqual('', ''), false);

  const authUrl = new URL(buildAuthorizeURL({
    authorizeEndpoint: 'https://apiv2.laevitas.ch/oauth/authorize',
    redirectUri: 'https://terminal.laevitas.ch/oauth/callback',
    codeChallenge: p1.codeChallenge,
    state: p1.state,
  }));
  assert.equal(authUrl.searchParams.get('response_type'), 'code');
  assert.equal(authUrl.searchParams.get('client_id'), OAUTH_CLIENT_ID);
  assert.equal(authUrl.searchParams.get('scope'), OAUTH_SCOPES);
  assert.equal(authUrl.searchParams.get('code_challenge_method'), 'S256');
  assert.equal(authUrl.searchParams.get('code_challenge'), p1.codeChallenge);
  assert.equal(authUrl.searchParams.get('state'), p1.state);

  const store = memoryStorage();
  savePendingTransaction(store, {
    codeVerifier: p1.codeVerifier,
    state: p1.state,
    oauthOrigin: 'https://apiv2.laevitas.ch',
    redirectUri: 'https://terminal.laevitas.ch/oauth/callback',
    createdAt: now,
  });
  assert.ok(store.getItem(PENDING_TX_KEY));
  const first = consumePendingTransaction(store);
  assert.equal(first.state, p1.state);
  assert.equal(store.getItem(PENDING_TX_KEY), null, 'pending PKCE transaction must be deleted on first read');
  assert.equal(consumePendingTransaction(store), null, 'pending PKCE transaction must be single-use');

  // Discovery must pin endpoints strictly to the canonical origin.
  await assert.rejects(
    () => discoverOAuthEndpoints('https://apiv2.laevitas.ch', async () => ({
      status: 200,
      json: async () => ({ token_endpoint: 'https://evil.example/oauth/token' }),
    })),
    /does not match pinned origin/,
  );

  // State mismatch must fail closed without contacting /oauth/token.
  let fetchCalled = 0;
  await assert.rejects(
    () => exchangeAuthorizationCode({
      code: 'abc',
      state: 'wrong-state',
      pending: first,
      expectedRedirectUri: 'https://terminal.laevitas.ch/oauth/callback',
      pageLocation: { hostname: 'terminal.laevitas.ch', origin: 'https://terminal.laevitas.ch' },
      fetchImpl: async () => { fetchCalled++; throw new Error('must not be called'); },
      now,
    }),
    /state mismatch/i,
  );
  assert.equal(fetchCalled, 0);

  // M2: Forged ?error= without pending transaction or with mismatched state must be rejected
  // BEFORE processing error/error_description so attacker phishing text is never rendered.
  await assert.rejects(
    () => exchangeAuthorizationCode({
      code: '',
      state: 'forged',
      error: 'access_denied',
      errorDescription: 'Click https://evil.example to verify your account',
      pending: null,
      expectedRedirectUri: 'https://terminal.laevitas.ch/oauth/callback',
      pageLocation: { hostname: 'terminal.laevitas.ch', origin: 'https://terminal.laevitas.ch' },
      fetchImpl: async () => { fetchCalled++; throw new Error('must not be called'); },
      now,
    }),
    err => /No pending OAuth sign-in/i.test(err.message) && !err.message.includes('evil.example'),
  );
  await assert.rejects(
    () => exchangeAuthorizationCode({
      code: '',
      state: 'wrong-state',
      error: 'access_denied',
      errorDescription: 'Click https://evil.example to verify your account',
      pending: first,
      expectedRedirectUri: 'https://terminal.laevitas.ch/oauth/callback',
      pageLocation: { hostname: 'terminal.laevitas.ch', origin: 'https://terminal.laevitas.ch' },
      fetchImpl: async () => { fetchCalled++; throw new Error('must not be called'); },
      now,
    }),
    err => /state mismatch/i.test(err.message) && !err.message.includes('evil.example'),
  );
  // With valid matching pending state, legitimate provider errors ARE surfaced.
  await assert.rejects(
    () => exchangeAuthorizationCode({
      code: '',
      state: first.state,
      error: 'access_denied',
      errorDescription: 'User cancelled authorization',
      pending: first,
      expectedRedirectUri: 'https://terminal.laevitas.ch/oauth/callback',
      pageLocation: { hostname: 'terminal.laevitas.ch', origin: 'https://terminal.laevitas.ch' },
      fetchImpl: async () => { fetchCalled++; throw new Error('must not be called'); },
      now,
    }),
    /OAuth sign-in failed \(access_denied\): User cancelled authorization/,
  );
  assert.equal(fetchCalled, 0);

  // Session persistence enforces origin isolation and clears expired sessions.
  saveOAuthSession(store, {
    origin: 'https://apiv2.laevitas.ch',
    access_token: 'tok-123',
    expires_at: new Date(now + 60_000).toISOString(),
  });
  assert.ok(store.getItem(OAUTH_SESSION_KEY));
  assert.equal(loadOAuthSession(store, 'https://apiv2.devitas.ch', now), null);
  assert.equal(loadOAuthSession(store, 'https://apiv2.laevitas.ch', now)?.access_token, 'tok-123');
  assert.equal(loadOAuthSession(store, 'https://apiv2.laevitas.ch', now + 120_000), null);
  assert.equal(store.getItem(OAUTH_SESSION_KEY), null);
});

test('OAuth scope negotiation filters default browser scopes against discovery scopes_supported', async () => {
  assert.equal(negotiateOAuthScope('', OAUTH_SCOPES, ['read', 'mcp:tools', 'offline_access']), 'read');
  assert.equal(negotiateOAuthScope('', OAUTH_SCOPES, ['read', 'mcp:tools', 'ask', 'offline_access']), 'read ask');
  assert.equal(negotiateOAuthScope('', OAUTH_SCOPES, []), 'read ask');
  assert.equal(negotiateOAuthScope('read custom', OAUTH_SCOPES, ['read']), 'read custom');

  const prodStore = memoryStorage();
  const prodDiscoveryFetch = async url => {
    if (url.endsWith('/.well-known/oauth-authorization-server')) {
      return {
        status: 200,
        json: async () => ({
          issuer: 'https://apiv2.laevitas.ch',
          authorization_endpoint: 'https://apiv2.laevitas.ch/oauth/authorize',
          token_endpoint: 'https://apiv2.laevitas.ch/oauth/token',
          userinfo_endpoint: 'https://apiv2.laevitas.ch/oauth/userinfo',
          scopes_supported: ['read', 'mcp:tools', 'offline_access'],
        }),
      };
    }
    if (url.endsWith('/oauth/token')) {
      return {
        ok: true,
        status: 200,
        json: async () => ({
          access_token: 'prod-read-only-tok',
          token_type: 'Bearer',
          expires_in: 3600,
        }),
      };
    }
    if (url.endsWith('/oauth/userinfo')) {
      return {
        ok: true,
        status: 200,
        json: async () => ({ sub: 'usr-prod', email: 'prod@laevitas.ch', plan: 'pro' }),
      };
    }
    return { ok: false, status: 404, json: async () => ({}) };
  };

  const prepared = await prepareOAuthLogin({
    oauthOrigin: 'https://apiv2.laevitas.ch',
    pageLocation: { hostname: 'terminal.laevitas.ch', origin: 'https://terminal.laevitas.ch' },
    storage: prodStore,
    fetchImpl: prodDiscoveryFetch,
  });
  assert.equal(prepared.scope, 'read');
  assert.equal(new URL(prepared.authorizeUrl).searchParams.get('scope'), 'read');

  const pending = consumePendingTransaction(prodStore);
  assert.equal(pending.scope, 'read');

  const { session } = await exchangeAuthorizationCode({
    code: 'prod-auth-code',
    state: pending.state,
    pending,
    expectedRedirectUri: 'https://terminal.laevitas.ch/oauth/callback',
    pageLocation: { hostname: 'terminal.laevitas.ch', origin: 'https://terminal.laevitas.ch' },
    fetchImpl: prodDiscoveryFetch,
  });
  assert.equal(session.scope, 'read');

  // When scopes_supported includes ask, browser terminal requests read ask.
  const devStore = memoryStorage();
  const devPrepared = await prepareOAuthLogin({
    oauthOrigin: 'https://apiv2.devitas.ch',
    pageLocation: { hostname: 'terminal.devitas.ch', origin: 'https://terminal.devitas.ch' },
    storage: devStore,
    fetchImpl: async () => ({
      status: 200,
      json: async () => ({
        issuer: 'https://apiv2.devitas.ch',
        authorization_endpoint: 'https://apiv2.devitas.ch/oauth/authorize',
        scopes_supported: ['read', 'mcp:tools', 'ask', 'offline_access'],
      }),
    }),
  });
  assert.equal(devPrepared.scope, 'read ask');
  assert.equal(new URL(devPrepared.authorizeUrl).searchParams.get('scope'), 'read ask');
});

test('welcome text and ask scope discovery fail closed unless discovery advertises ask', async () => {
  assert.equal(advertisesScope(['read', 'mcp:tools', 'ask', 'offline_access'], 'ask'), true);
  assert.equal(advertisesScope(['read', ' ask '], 'ask'), true);
  assert.equal(advertisesScope(['read', 'mcp:tools', 'offline_access'], 'ask'), false);
  assert.equal(advertisesScope([], 'ask'), false);
  assert.equal(advertisesScope(null, 'ask'), false);
  assert.equal(advertisesScope(['ask'], ''), false);

  assert.equal(
    await discoverAskScopeSupport('https://apiv2.devitas.ch', async () => ({
      status: 200,
      json: async () => ({
        issuer: 'https://apiv2.devitas.ch',
        scopes_supported: ['read', 'mcp:tools', 'ask', 'offline_access'],
      }),
    })),
    true,
  );
  assert.equal(
    await discoverAskScopeSupport('https://apiv2.laevitas.ch', async () => ({
      status: 200,
      json: async () => ({
        issuer: 'https://apiv2.laevitas.ch',
        scopes_supported: ['read', 'mcp:tools', 'offline_access'],
      }),
    })),
    false,
  );
  assert.equal(
    await discoverAskScopeSupport('https://apiv2.laevitas.ch', async () => ({
      status: 200,
      json: async () => ({ issuer: 'https://apiv2.laevitas.ch' }),
    })),
    false,
  );
  assert.equal(
    await discoverAskScopeSupport('https://apiv2.laevitas.ch', async () => ({
      status: 500,
      json: async () => ({ error: 'server_error' }),
    })),
    false,
  );
  assert.equal(
    await discoverAskScopeSupport('https://apiv2.laevitas.ch', async () => {
      throw new Error('network error');
    }),
    false,
  );
  assert.equal(
    await discoverAskScopeSupport('https://apiv2.laevitas.ch', async () => ({
      status: 200,
      json: async () => ({ issuer: 'https://evil.example', scopes_supported: ['read', 'ask'] }),
    })),
    false,
  );

  const withAsk = formatWelcomeText({ askSupported: true });
  assert.match(withAsk, /Welcome to Laevitas Terminal\./);
  assert.match(withAsk, /Try: login/);
  assert.match(withAsk, /agent catalog/);
  assert.match(withAsk, /ask "What is BTC perp funding right now\?"/);

  const withoutAsk = formatWelcomeText({ askSupported: false });
  assert.match(withoutAsk, /Welcome to Laevitas Terminal\./);
  assert.match(withoutAsk, /Try: login/);
  assert.match(withoutAsk, /agent catalog/);
  assert.doesNotMatch(withoutAsk, /ask "/);

  assert.equal(formatWelcomeText(), withoutAsk);
});
