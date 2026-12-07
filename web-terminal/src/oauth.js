export const OAUTH_CLIENT_ID = 'laevitas-terminal';
export const OAUTH_SCOPES = 'read ask';
export const PENDING_TX_KEY = 'laevitas.oauth.pending';
export const OAUTH_SESSION_KEY = 'laevitas.oauth.session';
export const PENDING_TX_TTL_MS = 10 * 60 * 1000;

const encoder = new TextEncoder();

export function isLoopbackHost(host) {
  const h = String(host || '').trim().toLowerCase().replace(/\.$/, '');
  return h === 'localhost' || h === '127.0.0.1' || h === '::1' || h === '[::1]';
}

export function defaultOriginsForHost(hostname) {
  const host = String(hostname || '').trim().toLowerCase().replace(/\.$/, '');
  const dev = host === 'terminal.devitas.ch' || host.startsWith('dev.') || isLoopbackHost(host);
  return {
    dev,
    apiOrigin: dev ? 'https://apiv2.devitas.ch' : 'https://apiv2.laevitas.ch',
    backendOrigin: dev ? 'https://be.devitas.ch' : 'https://be.laevitas.ch',
  };
}

export function canonicalOrigin(raw) {
  const trimmed = String(raw || '').trim();
  if (!trimmed) throw new Error('OAuth origin is empty.');
  let u;
  try {
    u = new URL(trimmed);
  } catch {
    throw new Error(`Invalid OAuth origin: ${sanitizeOAuthText(trimmed)}`);
  }
  if (!u.host || u.username || u.password || u.search || u.hash || (u.pathname && u.pathname !== '/')) {
    throw new Error(`Invalid OAuth origin: ${sanitizeOAuthText(trimmed)}`);
  }
  const scheme = u.protocol.toLowerCase();
  const rawHost = u.hostname.toLowerCase().replace(/\.$/, '');
  if (!rawHost) throw new Error(`Invalid OAuth origin: ${sanitizeOAuthText(trimmed)}`);
  const loopback = isLoopbackHost(rawHost);
  if (scheme !== 'https:' && !(scheme === 'http:' && loopback)) {
    throw new Error(`OAuth origin must use HTTPS: ${sanitizeOAuthText(trimmed)}`);
  }
  let port = u.port;
  if ((scheme === 'https:' && port === '443') || (scheme === 'http:' && port === '80')) {
    port = '';
  }
  const hostFmt = rawHost.includes(':') && !rawHost.startsWith('[') ? `[${rawHost}]` : rawHost;
  return `${scheme}//${port ? `${hostFmt}:${port}` : hostFmt}`;
}

export function backendOriginForAPI(apiOrigin) {
  const canonical = canonicalOrigin(apiOrigin);
  if (canonical === 'https://apiv2.laevitas.ch') return 'https://be.laevitas.ch';
  if (canonical === 'https://apiv2.devitas.ch') return 'https://be.devitas.ch';
  const u = new URL(canonical);
  if (isLoopbackHost(u.hostname)) return canonical;
  throw new Error(`No allowlisted assistant backend for API origin ${canonical}.`);
}

export function isAllowedOAuthOrigin(raw, pageLocation = globalThis.location) {
  let canonical;
  try {
    canonical = canonicalOrigin(raw);
  } catch {
    return false;
  }
  const pageHost = String(pageLocation?.hostname || '').trim().toLowerCase().replace(/\.$/, '');
  if (!pageHost) return false;
  if (isLoopbackHost(pageHost)) {
    if (canonical === 'https://apiv2.devitas.ch') return true;
    return isLoopbackHost(new URL(canonical).hostname);
  }
  if (pageHost === 'terminal.devitas.ch' || pageHost.startsWith('dev.')) {
    return canonical === 'https://apiv2.devitas.ch';
  }
  return canonical === 'https://apiv2.laevitas.ch';
}

export function isAllowedBackendOrigin(raw, pageLocation = globalThis.location) {
  let canonical;
  try {
    canonical = canonicalOrigin(raw);
  } catch {
    return false;
  }
  const pageHost = String(pageLocation?.hostname || '').trim().toLowerCase().replace(/\.$/, '');
  if (!pageHost) return false;
  if (isLoopbackHost(pageHost)) {
    if (canonical === 'https://be.devitas.ch') return true;
    return isLoopbackHost(new URL(canonical).hostname);
  }
  if (pageHost === 'terminal.devitas.ch' || pageHost.startsWith('dev.')) {
    return canonical === 'https://be.devitas.ch';
  }
  return canonical === 'https://be.laevitas.ch';
}

export function redirectUriForOrigin(pageOrigin) {
  return `${canonicalOrigin(pageOrigin)}/oauth/callback`;
}

export function sanitizeOAuthText(value) {
  return String(value ?? '')
    .replace(/\x1b\][^\x07]*(?:\x07|\x1b\\)/g, '')
    .replace(/\x1b\[[0-?]*[ -/]*[@-~]/g, '')
    .replace(/[\x00-\x1f\x7f]/g, ' ')
    .replace(/\s+/g, ' ')
    .trim()
    .slice(0, 300);
}

function base64url(bytes) {
  let binary = '';
  for (let i = 0; i < bytes.length; i++) binary += String.fromCharCode(bytes[i]);
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/g, '');
}

export function generateRandomToken(byteLength = 32) {
  const bytes = new Uint8Array(byteLength);
  crypto.getRandomValues(bytes);
  return base64url(bytes);
}

export async function computeS256Challenge(verifier) {
  const digest = await crypto.subtle.digest('SHA-256', encoder.encode(String(verifier)));
  return base64url(new Uint8Array(digest));
}

export async function generatePKCEAndState() {
  const codeVerifier = generateRandomToken(32);
  const state = generateRandomToken(32);
  const codeChallenge = await computeS256Challenge(codeVerifier);
  return { codeVerifier, codeChallenge, codeChallengeMethod: 'S256', state };
}

export function constantTimeEqual(a, b) {
  if (typeof a !== 'string' || typeof b !== 'string' || !a.length || !b.length) return false;
  const ab = encoder.encode(a);
  const bb = encoder.encode(b);
  let diff = ab.length ^ bb.length;
  const len = Math.max(ab.length, bb.length);
  for (let i = 0; i < len; i++) {
    diff |= (ab[i] ?? 0) ^ (bb[i] ?? 0);
  }
  return diff === 0;
}

export function validatePinnedEndpoint(rawEndpoint, expectedCanonicalOrigin) {
  const expected = canonicalOrigin(expectedCanonicalOrigin);
  let u;
  try {
    u = new URL(String(rawEndpoint || '').trim());
  } catch {
    throw new Error('Invalid OAuth endpoint URL.');
  }
  if (!u.host || u.username || u.password || u.hash) {
    throw new Error('Invalid OAuth endpoint URL.');
  }
  const epOrigin = canonicalOrigin(`${u.protocol}//${u.host}`);
  if (epOrigin !== expected) {
    throw new Error(`OAuth endpoint origin ${epOrigin} does not match pinned origin ${expected}.`);
  }
  return u.toString();
}

export async function discoverOAuthEndpoints(oauthOrigin, fetchImpl = globalThis.fetch, { timeoutMs = 10000 } = {}) {
  const canonical = canonicalOrigin(oauthOrigin);
  const endpoints = {
    issuer: canonical,
    authorizationEndpoint: `${canonical}/oauth/authorize`,
    tokenEndpoint: `${canonical}/oauth/token`,
    revocationEndpoint: `${canonical}/oauth/revoke`,
    userinfoEndpoint: `${canonical}/oauth/userinfo`,
    scopesSupported: [],
  };
  let response;
  try {
    response = await fetchImpl(`${canonical}/.well-known/oauth-authorization-server`, {
      method: 'GET',
      headers: { Accept: 'application/json' },
      credentials: 'omit',
      redirect: 'error',
      cache: 'no-store',
      referrerPolicy: 'no-referrer',
      signal: AbortSignal.timeout(timeoutMs),
    });
  } catch {
    return endpoints;
  }
  if (!response || response.status !== 200) return endpoints;
  let meta;
  try {
    meta = await response.json();
  } catch {
    return endpoints;
  }
  if (!meta || typeof meta !== 'object') return endpoints;

  if (typeof meta.issuer === 'string' && meta.issuer.trim()) {
    const issuerOrigin = canonicalOrigin(meta.issuer);
    if (issuerOrigin !== canonical) {
      throw new Error(`OAuth discovery issuer ${issuerOrigin} does not match pinned origin ${canonical}.`);
    }
    endpoints.issuer = issuerOrigin;
  }
  const map = [
    ['authorization_endpoint', 'authorizationEndpoint'],
    ['token_endpoint', 'tokenEndpoint'],
    ['revocation_endpoint', 'revocationEndpoint'],
    ['userinfo_endpoint', 'userinfoEndpoint'],
  ];
  for (const [remoteKey, localKey] of map) {
    if (typeof meta[remoteKey] === 'string' && meta[remoteKey].trim()) {
      endpoints[localKey] = validatePinnedEndpoint(meta[remoteKey], canonical);
    }
  }
  if (Array.isArray(meta.scopes_supported)) {
    endpoints.scopesSupported = meta.scopes_supported
      .filter(s => typeof s === 'string' && s.trim())
      .map(s => s.trim());
  }
  return endpoints;
}

export function advertisesScope(scopesSupported, targetScope) {
  const target = typeof targetScope === 'string' ? targetScope.trim() : '';
  if (!target || !Array.isArray(scopesSupported)) return false;
  return scopesSupported.some(s => typeof s === 'string' && s.trim() === target);
}

export async function discoverAskScopeSupport(oauthOrigin, fetchImpl = globalThis.fetch, { timeoutMs = 3000 } = {}) {
  try {
    const endpoints = await discoverOAuthEndpoints(oauthOrigin, fetchImpl, { timeoutMs });
    return advertisesScope(endpoints.scopesSupported, 'ask');
  } catch {
    return false;
  }
}

export function negotiateOAuthScope(requestedScope = '', defaultScope = OAUTH_SCOPES, scopesSupported = []) {
  const explicit = typeof requestedScope === 'string' ? requestedScope.trim() : '';
  if (explicit) return explicit;
  if (!Array.isArray(scopesSupported) || scopesSupported.length === 0) return defaultScope;
  const supported = new Set(
    scopesSupported
      .filter(s => typeof s === 'string' && s.trim())
      .map(s => s.trim()),
  );
  if (supported.size === 0) return defaultScope;
  const filtered = String(defaultScope || '')
    .trim()
    .split(/\s+/)
    .filter(s => s && supported.has(s));
  return filtered.length > 0 ? filtered.join(' ') : defaultScope;
}

export function buildAuthorizeURL({
  authorizeEndpoint,
  redirectUri,
  codeChallenge,
  state,
  clientId = OAUTH_CLIENT_ID,
  scope = OAUTH_SCOPES,
}) {
  const u = new URL(authorizeEndpoint);
  u.searchParams.set('response_type', 'code');
  u.searchParams.set('client_id', clientId);
  u.searchParams.set('redirect_uri', redirectUri);
  u.searchParams.set('scope', scope);
  u.searchParams.set('code_challenge', codeChallenge);
  u.searchParams.set('code_challenge_method', 'S256');
  u.searchParams.set('state', state);
  return u.toString();
}

export function savePendingTransaction(storage, tx) {
  const payload = {
    codeVerifier: tx.codeVerifier,
    state: tx.state,
    oauthOrigin: tx.oauthOrigin,
    redirectUri: tx.redirectUri,
    createdAt: tx.createdAt ?? Date.now(),
  };
  if (typeof tx.scope === 'string' && tx.scope.trim()) {
    payload.scope = tx.scope.trim();
  }
  storage.setItem(PENDING_TX_KEY, JSON.stringify(payload));
}

export function consumePendingTransaction(storage) {
  let raw = null;
  try {
    raw = storage.getItem(PENDING_TX_KEY);
  } finally {
    try {
      storage.removeItem(PENDING_TX_KEY);
    } catch {}
  }
  if (!raw) return null;
  try {
    const parsed = JSON.parse(raw);
    if (!parsed || typeof parsed !== 'object') return null;
    if (
      typeof parsed.codeVerifier !== 'string' || !parsed.codeVerifier ||
      typeof parsed.state !== 'string' || !parsed.state ||
      typeof parsed.oauthOrigin !== 'string' || !parsed.oauthOrigin ||
      typeof parsed.redirectUri !== 'string' || !parsed.redirectUri ||
      !Number.isFinite(parsed.createdAt)
    ) {
      return null;
    }
    return parsed;
  } catch {
    return null;
  }
}

export function saveOAuthSession(storage, session) {
  if (!session || typeof session.access_token !== 'string' || !session.access_token.trim()) {
    clearOAuthSession(storage);
    return;
  }
  storage.setItem(OAUTH_SESSION_KEY, JSON.stringify({
    origin: canonicalOrigin(session.origin),
    client_id: session.client_id || OAUTH_CLIENT_ID,
    access_token: session.access_token,
    refresh_token: typeof session.refresh_token === 'string' ? session.refresh_token : '',
    scope: typeof session.scope === 'string' && session.scope.trim() ? session.scope.trim() : OAUTH_SCOPES,
    expires_at: typeof session.expires_at === 'string' ? session.expires_at : '',
    email: typeof session.email === 'string' ? session.email : '',
    user_id: typeof session.user_id === 'string' ? session.user_id : '',
    plan: typeof session.plan === 'string' ? session.plan : '',
  }));
}

export function loadOAuthSession(storage, expectedOrigin = '', now = Date.now()) {
  let raw = null;
  try {
    raw = storage.getItem(OAUTH_SESSION_KEY);
  } catch {
    return null;
  }
  if (!raw) return null;
  try {
    const parsed = JSON.parse(raw);
    if (!parsed || typeof parsed !== 'object') {
      clearOAuthSession(storage);
      return null;
    }
    const origin = canonicalOrigin(parsed.origin);
    if (typeof parsed.access_token !== 'string' || !parsed.access_token.trim()) {
      clearOAuthSession(storage);
      return null;
    }
    if (parsed.expires_at) {
      const exp = Date.parse(parsed.expires_at);
      if (!Number.isFinite(exp) || exp <= now) {
        clearOAuthSession(storage);
        return null;
      }
    }
    if (expectedOrigin && origin !== canonicalOrigin(expectedOrigin)) {
      return null;
    }
    return {
      origin,
      client_id: typeof parsed.client_id === 'string' && parsed.client_id.trim() ? parsed.client_id.trim() : OAUTH_CLIENT_ID,
      access_token: parsed.access_token,
      refresh_token: typeof parsed.refresh_token === 'string' ? parsed.refresh_token : '',
      scope: typeof parsed.scope === 'string' && parsed.scope.trim() ? parsed.scope.trim() : OAUTH_SCOPES,
      expires_at: typeof parsed.expires_at === 'string' ? parsed.expires_at : '',
      email: typeof parsed.email === 'string' ? parsed.email : '',
      user_id: typeof parsed.user_id === 'string' ? parsed.user_id : '',
      plan: typeof parsed.plan === 'string' ? parsed.plan : '',
    };
  } catch {
    clearOAuthSession(storage);
    return null;
  }
}

export function clearOAuthSession(storage) {
  try {
    storage.removeItem(OAUTH_SESSION_KEY);
  } catch {}
}

export async function prepareOAuthLogin({
  oauthOrigin,
  pageLocation = globalThis.location,
  storage,
  fetchImpl = globalThis.fetch,
  scope: requestedScope = '',
}) {
  if (!isAllowedOAuthOrigin(oauthOrigin, pageLocation)) {
    throw new Error(`Refused OAuth sign-in for untrusted origin ${sanitizeOAuthText(oauthOrigin)}.`);
  }
  const canonical = canonicalOrigin(oauthOrigin);
  const redirectUri = redirectUriForOrigin(pageLocation.origin);
  const pkce = await generatePKCEAndState();
  const endpoints = await discoverOAuthEndpoints(canonical, fetchImpl);
  const scope = negotiateOAuthScope(requestedScope, OAUTH_SCOPES, endpoints.scopesSupported);
  savePendingTransaction(storage, {
    codeVerifier: pkce.codeVerifier,
    state: pkce.state,
    oauthOrigin: canonical,
    redirectUri,
    scope,
    createdAt: Date.now(),
  });
  const authorizeUrl = buildAuthorizeURL({
    authorizeEndpoint: endpoints.authorizationEndpoint,
    redirectUri,
    codeChallenge: pkce.codeChallenge,
    state: pkce.state,
    clientId: OAUTH_CLIENT_ID,
    scope,
  });
  return { authorizeUrl, oauthOrigin: canonical, redirectUri, scope };
}

export async function exchangeAuthorizationCode({
  code,
  state,
  error,
  errorDescription,
  pending,
  expectedRedirectUri,
  pageLocation = globalThis.location,
  fetchImpl = globalThis.fetch,
  now = Date.now(),
}) {
  if (!pending) {
    throw new Error('No pending OAuth sign-in transaction found. Run `login` to start again.');
  }
  if (!Number.isFinite(pending.createdAt) || now - pending.createdAt > PENDING_TX_TTL_MS || now - pending.createdAt < -60000) {
    throw new Error('OAuth sign-in transaction expired. Run `login` to start again.');
  }
  if (!constantTimeEqual(pending.state, state)) {
    throw new Error('OAuth state mismatch. Sign-in aborted.');
  }
  if (error) {
    const cleanErr = sanitizeOAuthText(error);
    const cleanDesc = sanitizeOAuthText(errorDescription);
    throw new Error(cleanDesc ? `OAuth sign-in failed (${cleanErr}): ${cleanDesc}` : `OAuth sign-in failed (${cleanErr}).`);
  }
  if (typeof code !== 'string' || !code.trim()) {
    throw new Error('OAuth callback did not include an authorization code.');
  }
  if (!isAllowedOAuthOrigin(pending.oauthOrigin, pageLocation)) {
    throw new Error('OAuth origin is not allowlisted.');
  }
  const canonical = canonicalOrigin(pending.oauthOrigin);
  if (pending.redirectUri !== expectedRedirectUri) {
    throw new Error('OAuth redirect URI mismatch.');
  }

  const endpoints = await discoverOAuthEndpoints(canonical, fetchImpl);
  const tokenEndpoint = validatePinnedEndpoint(endpoints.tokenEndpoint, canonical);

  const form = new URLSearchParams({
    grant_type: 'authorization_code',
    client_id: OAUTH_CLIENT_ID,
    code: code.trim(),
    redirect_uri: pending.redirectUri,
    code_verifier: pending.codeVerifier,
  });

  const tokenResp = await fetchImpl(tokenEndpoint, {
    method: 'POST',
    headers: {
      'Content-Type': 'application/x-www-form-urlencoded',
      Accept: 'application/json',
    },
    body: form.toString(),
    credentials: 'omit',
    redirect: 'error',
    cache: 'no-store',
    referrerPolicy: 'no-referrer',
    signal: AbortSignal.timeout(15000),
  });

  let tokenData = null;
  try {
    tokenData = await tokenResp.json();
  } catch {
    tokenData = null;
  }

  if (!tokenResp.ok || !tokenData || typeof tokenData.access_token !== 'string' || !tokenData.access_token.trim()) {
    const errCode = sanitizeOAuthText(tokenData?.error || '');
    const errDesc = sanitizeOAuthText(tokenData?.error_description || '');
    const detail = errDesc || errCode || `HTTP ${tokenResp.status}`;
    throw new Error(`OAuth token exchange failed (${detail}).`);
  }

  const expiresIn = Number(tokenData.expires_in);
  const expiresAt = Number.isFinite(expiresIn) && expiresIn > 0
    ? new Date(now + expiresIn * 1000).toISOString()
    : '';

  const fallbackScope = typeof pending.scope === 'string' && pending.scope.trim()
    ? pending.scope.trim()
    : OAUTH_SCOPES;
  const session = {
    origin: canonical,
    client_id: OAUTH_CLIENT_ID,
    access_token: tokenData.access_token.trim(),
    refresh_token: typeof tokenData.refresh_token === 'string' ? tokenData.refresh_token.trim() : '',
    scope: typeof tokenData.scope === 'string' && tokenData.scope.trim() ? tokenData.scope.trim() : fallbackScope,
    expires_at: expiresAt,
    email: '',
    user_id: '',
    plan: '',
  };

  let userinfo = null;
  try {
    const userinfoEndpoint = validatePinnedEndpoint(endpoints.userinfoEndpoint, canonical);
    const uiResp = await fetchImpl(userinfoEndpoint, {
      method: 'GET',
      headers: {
        Authorization: `Bearer ${session.access_token}`,
        Accept: 'application/json',
      },
      credentials: 'omit',
      redirect: 'error',
      cache: 'no-store',
      referrerPolicy: 'no-referrer',
      signal: AbortSignal.timeout(15000),
    });
    if (uiResp.ok) {
      userinfo = await uiResp.json();
      if (userinfo && typeof userinfo === 'object') {
        if (typeof userinfo.email === 'string') session.email = userinfo.email.trim();
        const uid = typeof userinfo.user_id === 'string' && userinfo.user_id.trim()
          ? userinfo.user_id.trim()
          : (typeof userinfo.sub === 'string' ? userinfo.sub.trim() : '');
        if (uid) session.user_id = uid;
        const plan = typeof userinfo.plan === 'string' && userinfo.plan.trim()
          ? userinfo.plan.trim()
          : (typeof userinfo.tier === 'string' ? userinfo.tier.trim() : '');
        if (plan) session.plan = plan;
      }
    }
  } catch {
    // Non-fatal: token exchange succeeded even if /oauth/userinfo is temporarily unreachable.
  }

  return { session, userinfo };
}

export async function revokeOAuthSession({ session, fetchImpl = globalThis.fetch }) {
  if (!session || !session.access_token || !session.origin) {
    return { remoteRevoked: true };
  }
  const canonical = canonicalOrigin(session.origin);
  try {
    const endpoints = await discoverOAuthEndpoints(canonical, fetchImpl);
    const revocationEndpoint = validatePinnedEndpoint(endpoints.revocationEndpoint, canonical);
    const form = new URLSearchParams({
      token: session.access_token,
      token_type_hint: 'access_token',
      client_id: session.client_id || OAUTH_CLIENT_ID,
    });
    const resp = await fetchImpl(revocationEndpoint, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/x-www-form-urlencoded',
        Accept: 'application/json',
      },
      body: form.toString(),
      credentials: 'omit',
      redirect: 'error',
      cache: 'no-store',
      referrerPolicy: 'no-referrer',
      signal: AbortSignal.timeout(15000),
    });
    if (!resp.ok) {
      return {
        remoteRevoked: false,
        warning: `Remote token revocation failed (HTTP ${resp.status}); local session was cleared.`,
      };
    }
    return { remoteRevoked: true };
  } catch {
    return {
      remoteRevoked: false,
      warning: 'Remote token revocation could not be confirmed; local session was cleared.',
    };
  }
}
