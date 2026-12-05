import './wasm_exec.js';

let module, origin, backendOrigin = '', active = false, signedOut = false, session = '', state = {}, sequence = 0;
let oauthSession = null, oauthChanged = false, oauthCleared = false;
const pending = new Map();
const rawFetch = globalThis.fetch.bind(globalThis);
globalThis.fetch = (input, options = {}) => {
  const url = new URL(typeof input === 'string' ? input : input.url);
  const allowedAPI = url.origin === origin && (
    url.pathname.startsWith('/api/v1/') ||
    url.pathname.startsWith('/oauth/') ||
    url.pathname === '/.well-known/oauth-authorization-server'
  );
  const allowedBackend = Boolean(backendOrigin) && url.origin === backendOrigin && url.pathname.startsWith('/assistant/');
  if ((!allowedAPI && !allowedBackend) || url.username || url.password) {
    return Promise.reject(new Error('Request outside the configured Laevitas API was refused.'));
  }
  return rawFetch(input, { ...options, credentials: 'omit', redirect: 'error', cache: 'no-store', referrerPolicy: 'no-referrer' });
};

globalThis.laevitasBrowser = {
  get session() { return session; },
  load: key => state[key] || '',
  save: (key, value) => { state[key] = value; },
  clear: () => { session = ''; state = {}; signedOut = true; },
  login: requestedOrigin => new Promise((resolve, reject) => {
    if (requestedOrigin !== origin) { reject(new Error('Wrong sign-in origin.')); return; }
    const id = ++sequence; pending.set(id, { resolve, reject }); postMessage({ type: 'login', id });
  }),
  getOAuth: requestedOrigin => {
    if (!oauthSession || typeof oauthSession !== 'object') return '';
    if (requestedOrigin && oauthSession.origin !== requestedOrigin) return '';
    return JSON.stringify(oauthSession);
  },
  saveOAuth: raw => {
    try {
      const parsed = JSON.parse(String(raw || ''));
      if (parsed && typeof parsed === 'object' && typeof parsed.origin === 'string' && typeof parsed.access_token === 'string') {
        oauthSession = parsed;
        oauthChanged = true;
        oauthCleared = false;
      }
    } catch {}
  },
  clearOAuth: requestedOrigin => {
    if (!requestedOrigin || !oauthSession || oauthSession.origin === requestedOrigin) {
      oauthSession = null;
      oauthCleared = true;
      oauthChanged = false;
    }
  },
  startOAuthLogin: requestedOrigin => new Promise((resolve, reject) => {
    const id = ++sequence;
    pending.set(id, { resolve, reject });
    postMessage({ type: 'oauth-login', id, origin: requestedOrigin });
  }),
};

onmessage = async ({ data }) => {
  if (data.type === 'login-result') {
    const callbacks = pending.get(data.id); if (!callbacks) return;
    pending.delete(data.id);
    if (data.error) callbacks.reject(new Error('Sign-in cancelled.'));
    else { session = JSON.stringify(data.session); callbacks.resolve(session); }
    return;
  }
  if (data.type === 'oauth-login-result') {
    const callbacks = pending.get(data.id); if (!callbacks) return;
    pending.delete(data.id);
    if (data.error) callbacks.reject(new Error(String(data.error)));
    else callbacks.resolve(String(data.scope || ''));
    return;
  }
  if (data.type !== 'run' || active) return;
  active = true; signedOut = false; oauthChanged = false; oauthCleared = false;
  origin = data.origin; backendOrigin = data.backendOrigin || '';
  session = JSON.stringify(data.session || null);
  oauthSession = data.oauthSession || null;
  state = data.state || {};
  let stdout = '', stderr = '', exitCode = 0;
  const decoder = new TextDecoder();
  fs.writeSync = (fd, bytes) => {
    const text = decoder.decode(bytes, { stream: true });
    if (stdout.length + stderr.length + text.length > 1024 * 1024) throw new Error('Output exceeded the browser limit. Narrow the query.');
    if (fd === 2) stderr += text; else stdout += text;
    return bytes.length;
  };
  try {
    module ||= data.module;
    const go = new Go();
    go.argv = ['laevitas', ...data.args];
    go.env = {
      HOME: '/browser',
      LAEVITAS_CONFIG_DIR: '/browser',
      LAEVITAS_BASE_URL: origin,
      LAEVITAS_BACKEND_URL: backendOrigin,
      LAEVITAS_AUTH: 'auto',
      TERM: 'dumb',
      NO_COLOR: '1',
    };
    go.exit = code => { exitCode = code; };
    const instance = await WebAssembly.instantiate(module, go.importObject);
    await go.run(instance);
    postMessage({
      type: 'result',
      stdout,
      stderr,
      exitCode,
      state,
      signedOut,
      oauthCleared,
      oauthChanged,
      ...(oauthChanged ? { oauthSession } : {}),
    });
  } catch {
    postMessage({
      type: 'result',
      stdout,
      stderr: 'Browser CLI could not finish. Retry or narrow the query.',
      exitCode: 1,
      state,
      signedOut,
      oauthCleared,
      oauthChanged,
      ...(oauthChanged ? { oauthSession } : {}),
    });
  } finally {
    active = false;
  }
};
