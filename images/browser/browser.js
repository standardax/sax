// browser.js: a headless Chromium behind a Playwright server, on a private network. The
// container starts idle (`serve`, the entrypoint) and waits for its configuration, which comes
// once the proxy it uses is up:
//
//   browser.js init     reads {"ca", "proxy", "user", "password", "port", "path"} on stdin
//   browser.js wait     blocks until the server is up (exit 0) or failed (exit 1, with why)
//   browser.js shot     writes a PNG of the last page open to stdout, or else the last frame a
//                       page painted (exit 3: no page ever painted)
//
// serve then imports the proxy's CA into the NSS database (Chromium on Linux ignores
// SSL_CERT_FILE), starts a relay on 127.0.0.1 that adds the browser's proxy user to every request
// it forwards to the proxy (so the proxy stamps them with the source "browser"), and launches
// Chromium through Playwright's launchServer on 127.0.0.1, behind front, which listens on the
// private network. Chromium's remote debugging port listens on 127.0.0.1 only: serve watches
// every page through it and keeps the last frame any page painted (a client's pages close when it
// disconnects, as an agent's script does when it ends: front holds that back briefly so the frame
// comes), and `shot` falls back to it.
'use strict';

const fs = require('fs');
const http = require('http');
const net = require('net');
const path = require('path');
const { execFileSync } = require('child_process');

const dir = '/tmp/browser';
const initFile = path.join(dir, 'init.json');
const readyFile = path.join(dir, 'ready');
const failFile = path.join(dir, 'failed');
const startedFile = path.join(dir, 'started');
const lastFile = path.join(dir, 'last.png');
const caFile = '/etc/browser-ca/ca.pem';
const relayPort = 3129;
// maxFrame is the most front holds of one websocket frame (or a request head): more ends the
// connection, instead of buffering a frame of any declared size.
const maxFrame = 64 << 20;
const debugPort = 9222;
const chromium = process.env.CHROMIUM_PATH || '/usr/lib/chromium/chromium';

function sleep(ms) { return new Promise((r) => setTimeout(r, ms)); }

async function serve() {
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  fs.writeFileSync(startedFile, '');
  while (!fs.existsSync(initFile)) await sleep(100);
  let cfg;
  try {
    cfg = JSON.parse(fs.readFileSync(initFile, 'utf8'));
  } finally {
    fs.rmSync(initFile, { force: true }); // the proxy password stays only in this process
  }
  try {
    trustCA(cfg.ca);
    await relay(cfg);
    const { chromium: pw } = require('playwright-core');
    const server = await pw.launchServer({
      executablePath: chromium,
      headless: true,
      host: '127.0.0.1',
      port: cfg.port + 1, // behind front, which listens on the private network
      wsPath: cfg.path,
      args: [
        // Chromium's own sandbox needs user namespaces (SYS_ADMIN); the container drops every
        // capability instead.
        '--no-sandbox',
        '--disable-dev-shm-usage',
        `--proxy-server=http://127.0.0.1:${relayPort}`,
        // Loopback goes through the proxy too (Chromium bypasses it by default), so a page can't
        // reach the sidecar's own DevTools port or Playwright server on 127.0.0.1.
        '--proxy-bypass-list=<-loopback>',
        `--remote-debugging-port=${debugPort}`, // 127.0.0.1 only
        // Chromium's own traffic (updates, sign-in, safe browsing) isn't the agent's: off, with
        // the managed policy (policy.json).
        '--disable-background-networking',
        '--disable-component-update',
      ],
    });
    process.on('SIGTERM', () => server.close().finally(() => process.exit(0)));
    // The watcher only improves the final screenshot: a failure, or a hang, doesn't stop the server.
    await Promise.race([watch(), sleep(10000).then(() => { throw new Error('timed out'); })])
      .catch((err) => console.error('browser: watching pages:', err.message));
    await front(cfg.port, cfg.port + 1);
    fs.writeFileSync(readyFile, server.wsEndpoint());
  } catch (err) {
    fs.writeFileSync(failFile, String((err && err.stack) || err));
    console.error(err);
    process.exit(1);
  }
}

// trustCA imports the proxy's CA into the NSS database Chromium reads.
function trustCA(pem) {
  fs.mkdirSync(path.dirname(caFile), { recursive: true });
  fs.writeFileSync(caFile, pem);
  const db = path.join(process.env.HOME, '.pki', 'nssdb');
  fs.mkdirSync(db, { recursive: true, mode: 0o700 });
  execFileSync('certutil', ['-d', 'sql:' + db, '-N', '--empty-password'], { stdio: 'ignore' });
  execFileSync('certutil', ['-d', 'sql:' + db, '-A', '-t', 'C,,', '-n', 'proxy', '-i', caFile]);
}

// relay forwards Chromium's proxy requests to the proxy, adding the browser's proxy user:
// Chromium can't send proxy credentials before a 407, and the proxy never asks.
function relay(cfg, port = relayPort) {
  const [proxyHost, proxyPortStr] = cfg.proxy.split(':');
  const proxyPort = Number(proxyPortStr);
  const auth = 'Basic ' + Buffer.from(`${cfg.user}:${cfg.password}`).toString('base64');
  // A raw pass-through of a request head (CONNECT, or an upgrade), with the proxy user added.
  const raw = (req, sock, head) => {
    const up = net.connect(proxyPort, proxyHost, () => {
      let h = `${req.method} ${req.url} HTTP/${req.httpVersion}\r\n`;
      for (let i = 0; i < req.rawHeaders.length; i += 2) {
        if (/^proxy-authorization$/i.test(req.rawHeaders[i])) continue;
        h += `${req.rawHeaders[i]}: ${req.rawHeaders[i + 1]}\r\n`;
      }
      h += `Proxy-Authorization: ${auth}\r\n\r\n`;
      up.write(h);
      if (head && head.length) up.write(head);
      up.pipe(sock);
      sock.pipe(up);
    });
    up.on('error', () => sock.destroy());
    sock.on('error', () => up.destroy());
  };
  const srv = http.createServer((req, res) => {
    // Chromium resets a request it no longer wants (a page closed mid-load, a refused request's
    // body cut short): that ends this request, never the browser's process, as an unhandled
    // 'error' event would.
    let up;
    req.on('error', () => { res.destroy(); if (up) up.destroy(); });
    res.on('error', () => { if (up) up.destroy(); });
    if (chromiumOwn(req)) {
      res.writeHead(403);
      res.end();
      return;
    }
    const headers = { ...req.headers, 'proxy-authorization': auth };
    up = http.request({ host: proxyHost, port: proxyPort, method: req.method, path: req.url, headers }, (pr) => {
      res.writeHead(pr.statusCode, pr.rawHeaders);
      pr.on('error', () => res.destroy());
      pr.pipe(res);
    });
    up.on('error', () => {
      // The proxy may reset after the headers went out: then the page just ends.
      if (!res.headersSent) res.writeHead(502);
      res.destroy();
    });
    req.pipe(up);
  });
  // Node's server stops listening for errors on a socket it hands to 'connect' or 'upgrade': the
  // handler listens first (raw does for both), so Chromium resetting a refused tunnel ends that
  // socket, not the browser.
  srv.on('connect', (req, sock, head) => {
    sock.on('error', () => sock.destroy());
    if (chromiumOwn(req)) {
      sock.end('HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n');
      return;
    }
    raw(req, sock, head);
  });
  srv.on('upgrade', raw);
  return new Promise((resolve, reject) => {
    srv.once('error', reject);
    srv.listen(port, '127.0.0.1', () => resolve(srv));
  });
}

// watch attaches to every page through the debugging port and keeps the last frame any page
// painted, as a PNG, in lastFile: a screencast's frames, a screenshot when a page finishes
// loading, and one when the watcher attaches to a page already shown (its navigation can commit
// before the watcher's Page.enable). A page its script closes the moment it loads may be gone
// before any of them arrives.
async function watch() {
  const v = await (await fetch(`http://127.0.0.1:${debugPort}/json/version`)).json();
  const ws = new WebSocket(v.webSocketDebuggerUrl);
  let seq = 0;
  const pending = new Map();
  const send = (method, params = {}, sessionId) => new Promise((resolve, reject) => {
    const id = ++seq;
    pending.set(id, { resolve, reject });
    ws.send(JSON.stringify({ id, method, params, sessionId }));
  });
  // A page's frames count once it has navigated somewhere: a blank page (a new tab, or one being
  // torn down) never replaces a page that was shown.
  const urls = new Map(); // session -> main frame URL
  const shown = (s) => { const u = urls.get(s); return !!u && u !== 'about:blank'; };
  let writing = false;
  let next;
  const save = (png) => {
    next = png;
    if (writing) return;
    writing = true;
    const tmp = lastFile + '.tmp';
    const flush = () => {
      const b = next;
      next = undefined;
      fs.writeFile(tmp, b, (err) => {
        if (!err) {
          try { fs.renameSync(tmp, lastFile); } catch (e) { console.error('browser: keeping the last frame:', e.message); }
        }
        if (next) flush(); else writing = false;
      });
    };
    flush();
  };
  ws.onmessage = (ev) => {
    const m = JSON.parse(ev.data);
    if (m.id) {
      const p = pending.get(m.id);
      pending.delete(m.id);
      if (p) (m.error ? p.reject(new Error(m.error.message)) : p.resolve(m.result));
      return;
    }
    const s = m.sessionId;
    if (m.method === 'Target.targetCreated' && m.params.targetInfo.type === 'page') {
      send('Target.attachToTarget', { targetId: m.params.targetInfo.targetId, flatten: true })
        .then(async (r) => {
          const id = r.sessionId;
          await send('Page.enable', {}, id);
          const [tree] = await Promise.all([
            send('Page.getFrameTree', {}, id),
            send('Page.setLifecycleEventsEnabled', { enabled: true }, id),
            send('Page.startScreencast', { format: 'png' }, id),
          ]);
          // A navigation that committed before Page.enable sent no frameNavigated, and a small page
          // may have loaded and painted already: take its URL from the frame tree (unless a later
          // frameNavigated set one) and capture it now, since no event may come before it closes.
          const u = tree && tree.frameTree && tree.frameTree.frame && tree.frameTree.frame.url;
          if (u && !urls.has(id)) urls.set(id, u);
          if (shown(id)) {
            send('Page.captureScreenshot', { format: 'png' }, id)
              .then((shot) => save(Buffer.from(shot.data, 'base64')))
              .catch(() => {});
          }
        })
        .catch(() => {});
    } else if (m.method === 'Page.frameNavigated' && s && !m.params.frame.parentId) {
      urls.set(s, m.params.frame.url);
    } else if (m.method === 'Page.screencastFrame' && s) {
      send('Page.screencastFrameAck', { sessionId: m.params.sessionId }, s).catch(() => {});
      if (shown(s)) save(Buffer.from(m.params.data, 'base64'));
    } else if (((m.method === 'Page.lifecycleEvent' && /^(firstContentfulPaint|DOMContentLoaded|load)$/.test(m.params.name)) ||
        m.method === 'Page.loadEventFired') && s && shown(s)) {
      send('Page.captureScreenshot', { format: 'png' }, s)
        .then((r) => save(Buffer.from(r.data, 'base64')))
        .catch(() => {});
    } else if (m.method === 'Target.detachedFromTarget') {
      urls.delete(m.params.sessionId);
    }
  };
  ws.onclose = () => {
    for (const p of pending.values()) p.reject(new Error('the debugging socket closed'));
    pending.clear();
  };
  await new Promise((resolve, reject) => { ws.onopen = resolve; ws.onerror = () => reject(new Error('no debugging socket')); });
  await send('Target.setDiscoverTargets', { discover: true });
}

// closeGrace is how long a client's pages outlive its disconnecting.
const closeGrace = 1500;

// front passes the private network's connections to the Playwright server, holding back a
// client's goodbye (its WebSocket close frame, or the end of its connection) for closeGrace: the
// server closes a client's pages the moment it leaves, often before the page that was just
// loaded has painted, and the watcher needs a frame of it.
function front(port, serverPort) {
  const srv = net.createServer((client) => {
    const up = net.connect(serverPort, '127.0.0.1');
    let buf = Buffer.alloc(0);
    let upgraded = false;
    let closing = false;
    const hold = [];
    let held = 0; // bytes in hold: at most maxFrame, or the client is cut off
    const later = (fn) => setTimeout(fn, closeGrace);
    const forward = (b) => {
      if (closing) {
        held += b.length;
        if (held > maxFrame) { client.destroy(); up.destroy(); return; }
        hold.push(b);
        return;
      }
      buf = Buffer.concat([buf, b]);
      if (buf.length > maxFrame) { client.destroy(); up.destroy(); return; }
      if (!upgraded) {
        const end = buf.indexOf('\r\n\r\n');
        if (end < 0) return;
        // The server listens on 127.0.0.1 and refuses another host name (a guard against DNS
        // rebinding): it's asked as itself.
        up.write(buf.subarray(0, end + 4).toString('latin1').replace(/^host:[^\r\n]*/im, `Host: 127.0.0.1:${serverPort}`), 'latin1');
        buf = buf.subarray(end + 4);
        upgraded = true;
      }
      // Whole frames go through as they come; a close frame and what follows wait.
      for (;;) {
        if (buf.length < 2) return;
        const op = buf[0] & 0x0f;
        let len = buf[1] & 0x7f;
        let off = 2;
        if (len === 126) { if (buf.length < 4) return; len = buf.readUInt16BE(2); off = 4; }
        else if (len === 127) { if (buf.length < 10) return; len = Number(buf.readBigUInt64BE(2)); off = 10; }
        if (buf[1] & 0x80) off += 4;
        if (len > maxFrame) { client.destroy(); up.destroy(); return; }
        if (buf.length < off + len) return;
        if (op === 0x8) {
          closing = true;
          held = buf.length;
          hold.push(buf);
          buf = Buffer.alloc(0);
          later(() => { for (const h of hold.splice(0)) up.write(h); });
          return;
        }
        up.write(buf.subarray(0, off + len));
        buf = buf.subarray(off + len);
      }
    };
    // However the client leaves (an end, a reset, an error), the server hears of it once, after the
    // grace, and then its side closes too; until then what the server sends is dropped.
    let gone = false;
    const leave = () => {
      if (gone) return;
      gone = true;
      later(() => {
        for (const h of hold.splice(0)) up.write(h);
        up.end();
        setTimeout(() => up.destroy(), closeGrace).unref();
      });
    };
    client.on('data', forward);
    client.on('end', leave);
    client.on('close', leave);
    client.on('error', leave);
    up.on('data', (b) => { if (!gone && client.writable) client.write(b); });
    up.on('end', () => client.end());
    up.on('close', () => client.destroy());
    up.on('error', () => client.destroy());
  });
  return new Promise((resolve, reject) => {
    srv.once('error', reject);
    srv.listen(port, '0.0.0.0', resolve);
  });
}

// chromiumOwn is Chromium's own update and clock traffic, which neither its flags nor its policy
// turn off: the relay refuses it, so it never reaches the proxy or the record. (Its sign-in check,
// accounts.google.com/ListAccounts, shares a host with pages an agent may open, so it stays.)
function chromiumOwn(req) {
  if (req.method === 'CONNECT') return /^update\.googleapis\.com:443$/i.test(req.url);
  return /^http:\/\/(update\.googleapis\.com\/service\/update2\/|clients2\.google\.com\/time\/)/i.test(req.url);
}

function init() {
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  const tmp = initFile + '.tmp';
  fs.writeFileSync(tmp, fs.readFileSync(0), { mode: 0o600 });
  fs.renameSync(tmp, initFile);
}

async function wait() {
  const deadline = Date.now() + 60000;
  while (Date.now() < deadline) {
    if (fs.existsSync(readyFile)) return;
    if (fs.existsSync(failFile)) {
      process.stderr.write(fs.readFileSync(failFile, 'utf8'));
      process.exit(1);
    }
    await sleep(100);
  }
  process.stderr.write('the browser didn\'t start within 60s');
  process.exit(1);
}

// shot screenshots the last page open that isn't blank, through the local debugging port, which
// sees every client's pages; with none open, it gives the last frame watch kept.
async function shot() {
  if (!fs.existsSync(readyFile)) process.exit(3);
  let png;
  try {
    const { chromium: pw } = require('playwright-core');
    const b = await pw.connectOverCDP(`http://127.0.0.1:${debugPort}`, { timeout: 15000 });
    const open = b.contexts().flatMap((c) => c.pages()).filter((p) => p.url() !== 'about:blank');
    if (open.length) png = await open.pop().screenshot({ timeout: 15000 });
  } catch (err) {
    console.error('browser: the open page:', err.message);
  }
  if (!png && fs.existsSync(lastFile)) png = fs.readFileSync(lastFile);
  if (!png) process.exit(3);
  // Not b.close(): over CDP that would close the browser the agent is still connected to.
  process.stdout.write(png, () => process.exit(0));
}

const cmd = process.argv[2] || 'serve';
const cmds = { serve, init, wait, shot };
if (!cmds[cmd]) {
  console.error('usage: browser.js serve | init | wait | shot');
  process.exit(2);
}
Promise.resolve(cmds[cmd]()).catch((err) => {
  console.error(String((err && err.message) || err));
  process.exit(1);
});
