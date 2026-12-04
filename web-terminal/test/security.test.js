import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile, readdir } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { checkedChallenge } from '../src/wallet.js';
import { extractFlagValue, parseCommand, validateArgs, safeOutput } from '../src/commands.js';
import {
  OAUTH_CLIENT_ID,
  OAUTH_SCOPES,
  PENDING_TX_KEY,
  OAUTH_SESSION_KEY,
  backendOriginForAPI,
  buildAuthorizeURL,
  canonicalOrigin,
  computeS256Challenge,
  constantTimeEqual,
  consumePendingTransaction,
  defaultOriginsForHost,
  discoverOAuthEndpoints,
  exchangeAuthorizationCode,
  generatePKCEAndState,
  isAllowedOAuthOrigin,
  loadOAuthSession,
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

test('strict CSP, security headers, and no-store on /oauth/callback are enforced', async () => {
  const headersRaw = await readFile(path.join(webDir, 'public/_headers'), 'utf8');
  const sections = new Map();
  let current = null;
  for (const line of headersRaw.split(/\r?\n/)) {
    if (!line.trim() || line.trim().startsWith('#')) continue;
    if (/^\s+/.test(line)) {
      const idx = line.indexOf(':');
      sections.get(current)[line.slice(0, idx).trim()] = line.slice(idx + 1).trim();
    } else {
      current = line.trim();
      sections.set(current, {});
    }
  }
  const globalHeaders = sections.get('/*');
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

  assert.equal(sections.get('/oauth/callback')?.['Cache-Control'], 'no-store');
  assert.equal(sections.get('/oauth/callback.html')?.['Cache-Control'], 'no-store');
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
  assert.equal(backendOriginForAPI('https://apiv2.laevitas.ch'), 'https://be.laevitas.ch');
  assert.equal(backendOriginForAPI('https://apiv2.devitas.ch'), 'https://be.devitas.ch');
  assert.equal(canonicalOrigin('https://APIV2.Laevitas.CH.:443/'), 'https://apiv2.laevitas.ch');
  assert.throws(() => canonicalOrigin('http://apiv2.laevitas.ch'));
  assert.throws(() => canonicalOrigin('https://user@apiv2.laevitas.ch'));
  assert.throws(() => canonicalOrigin('https://apiv2.laevitas.ch/api'));

  assert.equal(isAllowedOAuthOrigin('https://apiv2.laevitas.ch', { hostname: 'terminal.laevitas.ch' }), true);
  assert.equal(isAllowedOAuthOrigin('https://apiv2.devitas.ch', { hostname: 'terminal.laevitas.ch' }), true);
  assert.equal(isAllowedOAuthOrigin('https://evil.example', { hostname: 'terminal.laevitas.ch' }), false);
  assert.equal(isAllowedOAuthOrigin('http://127.0.0.1:8080', { hostname: 'terminal.laevitas.ch' }), false);
  assert.equal(isAllowedOAuthOrigin('http://127.0.0.1:8080', { hostname: '127.0.0.1' }), true);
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
