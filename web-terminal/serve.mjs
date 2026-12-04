import http from 'node:http';
import { readFile } from 'node:fs/promises';
import path from 'node:path';

const root = new URL('./dist/', import.meta.url);
const rawHeaders = await readFile(new URL('_headers', root), 'utf8');

function parseHeadersFile(text) {
  const rules = [];
  let current = null;
  for (const rawLine of text.split(/\r?\n/)) {
    const trimmed = rawLine.trim();
    if (!trimmed || trimmed.startsWith('#')) continue;
    if (/^\s+/.test(rawLine)) {
      if (!current) continue;
      if (trimmed.startsWith('!')) {
        const detachName = trimmed.slice(1).trim();
        if (detachName) current.ops.push({ op: 'detach', name: detachName });
        continue;
      }
      const idx = rawLine.indexOf(':');
      if (idx > 0) {
        current.ops.push({
          op: 'set',
          name: rawLine.slice(0, idx).trim(),
          value: rawLine.slice(idx + 1).trim(),
        });
      }
    } else {
      current = { pattern: trimmed, ops: [] };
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
      for (const item of rule.ops) {
        if (item.op === 'detach') {
          const target = item.name.toLowerCase();
          for (const existing of Object.keys(out)) {
            if (existing.toLowerCase() === target) delete out[existing];
          }
        } else {
          out[item.name] = item.value;
        }
      }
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
