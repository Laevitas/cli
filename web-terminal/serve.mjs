import http from 'node:http';
import { readFile } from 'node:fs/promises';
import path from 'node:path';

const root = new URL('./dist/', import.meta.url);
const rawHeaders = await readFile(new URL('_headers', root), 'utf8');

function parseHeadersFile(text) {
  const rules = [];
  let current = null;
  for (const rawLine of text.split(/\r?\n/)) {
    if (!rawLine.trim() || rawLine.trim().startsWith('#')) continue;
    if (/^\s+/.test(rawLine)) {
      if (!current) continue;
      const idx = rawLine.indexOf(':');
      if (idx > 0) {
        current.headers[rawLine.slice(0, idx).trim()] = rawLine.slice(idx + 1).trim();
      }
    } else {
      current = { pattern: rawLine.trim(), headers: {} };
      rules.push(current);
    }
  }
  return rules;
}

const headerRules = parseHeadersFile(rawHeaders);

function headersForPath(pathname) {
  const out = {};
  for (const rule of headerRules) {
    if (rule.pattern === '/*' || rule.pattern === pathname) {
      Object.assign(out, rule.headers);
    }
  }
  delete out['Content-Type'];
  return out;
}

const types = {
  '.html': 'text/html',
  '.js': 'text/javascript',
  '.css': 'text/css',
  '.json': 'application/json',
  '.svg': 'image/svg+xml',
  '.wasm': 'application/wasm',
};

http.createServer(async (req, res) => {
  try {
    const pathname = new URL(req.url, 'http://localhost').pathname;
    if (req.method !== 'GET') {
      res.writeHead(404);
      res.end();
      return;
    }
    let file;
    if (pathname === '/') {
      file = 'index.html';
    } else if (pathname === '/oauth/callback' || pathname === '/oauth/callback/' || pathname === '/oauth/callback.html') {
      file = 'oauth/callback.html';
    } else if (/^\/[a-zA-Z0-9_.-]+$/.test(pathname)) {
      file = pathname.slice(1);
    } else {
      res.writeHead(404);
      res.end();
      return;
    }
    const data = await readFile(new URL(file, root));
    const responseHeaders = {
      ...headersForPath(pathname === '/oauth/callback/' ? '/oauth/callback' : pathname),
      'Content-Type': types[path.extname(file)] || 'application/octet-stream',
    };
    res.writeHead(200, responseHeaders);
    res.end(data);
  } catch {
    res.writeHead(404);
    res.end();
  }
}).listen(Number(process.env.PORT || 4173), '127.0.0.1');
