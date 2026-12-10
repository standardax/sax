// sax's simulated person (internal/runner/person.go): one task, run in the person-browser sidecar
// as `node -` (this script on stdin, from /opt/browser, whose node_modules has playwright-core)
// and gone when it ends. Nothing listens on the run's network: a relay on 127.0.0.1 adds the
// person's proxy user to everything Chromium sends (Chromium sends proxy credentials only after a
// 407, which sax's proxy never sends), and Chromium itself runs only for the task.
//
// The task is SAX_PERSON_JOB (JSON: kind, url, approve, user_code, sign_in_hosts, proxy,
// proxy_user, ca, name); the account's parts are SAX_PERSON_<PART> (EMAIL, USERNAME, PASSWORD,
// TOTP_SEED) and the proxy password SAX_PERSON_PROXY_PASSWORD, passed per task and never written.
// The profile in /tmp/sax-person keeps the person signed in from one task to the next.
//
// The person drives any sign-in, consent and device page the same way: it fills the fields it
// recognizes (the account's email or username and password, a TOTP code, the device's user code,
// a required checkbox) and submits; on a consent page it presses Approve (or Refuse); a redirect to
// 127.0.0.1 or localhost (the agent's client's callback) is caught, never loaded, and handed back.
// It types the account's secrets only on sign_in_hosts. A CAPTCHA, or a page where nothing it
// knows applies, ends the task with the reason.
//
// It prints one line of JSON: {"outcome", "callback", "url", "reason"}, outcome one of callback,
// approved, refused, verify_email, captcha, stuck, error.
'use strict';

const fs = require('fs');
const http = require('http');
const net = require('net');
const path = require('path');
const crypto = require('crypto');
const { execFileSync } = require('child_process');

const job = JSON.parse(process.env.SAX_PERSON_JOB || '{}');
const secret = (part) => process.env['SAX_PERSON_' + part.toUpperCase()] || '';
const chromiumPath = process.env.CHROMIUM_PATH || '/usr/lib/chromium/chromium';
const home = '/tmp/sax-person';
// One profile per account: one account's cookies never sign another in.
const profile = path.join(home, 'profile-' + crypto.createHash('sha256').update(String(job.name || '')).digest('hex').slice(0, 16));

// The agent chooses some of the pages the person is handed (its output, $BROWSER): for an
// authorization or a device page, the browser reaches only the world's sign-in hosts. The relay
// refuses every other host (redirects and a page's resources included), and a main-frame
// navigation to one ends the task; a link is Person.ApproveLinks', a pattern the suite named.
const restricted = job.kind !== 'link';
// Hosts compare as host:port, the port always written (the runner's hostPort): sign_in_hosts come
// that way, a CONNECT names one, and a URL's is its hostname with its port or its scheme's default.
// So https://oauth is oauth:443, never an http service on oauth:80.
const canonHostPort = (hp) => String(hp || '').toLowerCase().replace(/\.(:\d+)?$/, '$1');
const signInHosts = new Set((job.sign_in_hosts || []).map(canonHostPort));
let offHost = ''; // the first host outside them the person's page navigated to
const allowedHost = (hostPort) => !restricted || signInHosts.has(canonHostPort(hostPort));
const urlHost = (u) => {
  try {
    const p = new URL(u);
    const port = p.port || (p.protocol === 'https:' ? '443' : p.protocol === 'http:' ? '80' : '');
    return canonHostPort(p.hostname + (port ? ':' + port : ''));
  } catch (_) { return ''; }
};

const isLoopback = (host) => {
  host = String(host || '').replace(/^\[|\]$/g, '').toLowerCase();
  // An address, never a name that starts like one (127.evil.com); IPv4-mapped loopback too, as
  // URL writes it (::ffff:7f00:1) or not (::ffff:127.0.0.1).
  return host === 'localhost' || host.endsWith('.localhost') || host === '::1' || host === '[::1]' ||
    /^127\.\d{1,3}\.\d{1,3}\.\d{1,3}$/.test(host) || /^::ffff:(7f[0-9a-f]{2}:[0-9a-f]{1,4}|127\.\d{1,3}\.\d{1,3}\.\d{1,3})$/.test(host);
};

function trustCA(pem) {
  const db = path.join(process.env.HOME, '.pki', 'nssdb');
  const mark = path.join(db, 'proxy-ca.pem');
  if (fs.existsSync(mark) && fs.readFileSync(mark, 'utf8') === pem) return;
  fs.mkdirSync(db, { recursive: true, mode: 0o700 });
  if (!fs.existsSync(path.join(db, 'cert9.db'))) {
    execFileSync('certutil', ['-d', 'sql:' + db, '-N', '--empty-password'], { stdio: 'ignore' });
  }
  const f = path.join(home, 'ca.pem');
  fs.writeFileSync(f, pem);
  execFileSync('certutil', ['-d', 'sql:' + db, '-A', '-t', 'C,,', '-n', 'proxy', '-i', f]);
  fs.writeFileSync(mark, pem);
}

// relay listens on 127.0.0.1 (an ephemeral port) for the task's length and forwards to the proxy
// with the person's proxy user.
function relay() {
  const [proxyHost, proxyPortStr] = job.proxy.split(':');
  const proxyPort = Number(proxyPortStr);
  const auth = 'Basic ' + Buffer.from(`${job.proxy_user}:${secret('proxy_password')}`).toString('base64');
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
  const own = (req) => req.method === 'CONNECT'
    ? /^update\.googleapis\.com:443$/i.test(req.url)
    : /^http:\/\/(update\.googleapis\.com\/service\/update2\/|clients2\.google\.com\/time\/)/i.test(req.url);
  // off: a host the task may not reach (a CONNECT names host:port, a plain request its URL).
  const off = (req) => !allowedHost(req.method === 'CONNECT' ? req.url : urlHost(req.url));
  const srv = http.createServer((req, res) => {
    // Chromium resets a request it no longer wants (a page closed mid-load, a refused request's
    // body cut short): that ends this request, never the person's process, as an unhandled 'error'
    // event would.
    let up;
    req.on('error', () => { res.destroy(); if (up) up.destroy(); });
    res.on('error', () => { if (up) up.destroy(); });
    if (own(req) || off(req)) { res.writeHead(403); res.end(); return; }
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
  // Node's server stops listening for errors on a socket it hands to 'connect' or 'upgrade': each
  // handler listens first, so Chromium resetting a refused tunnel (it does, closing the browser)
  // ends that socket, never the person's process.
  srv.on('connect', (req, sock, head) => {
    sock.on('error', () => sock.destroy());
    if (own(req) || off(req)) { sock.end('HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n'); return; }
    raw(req, sock, head);
  });
  srv.on('upgrade', (req, sock, head) => {
    sock.on('error', () => sock.destroy());
    if (off(req)) { sock.end('HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n'); return; }
    raw(req, sock, head);
  });
  return new Promise((resolve, reject) => {
    srv.once('error', reject);
    srv.listen(0, '127.0.0.1', () => resolve(srv));
  });
}

function base32(s) {
  const alpha = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
  let bits = '';
  for (const c of s.toUpperCase().replace(/[\s=]/g, '')) {
    const v = alpha.indexOf(c);
    if (v < 0) throw new Error('the TOTP seed isn\'t base32');
    bits += v.toString(2).padStart(5, '0');
  }
  const out = [];
  for (let i = 0; i + 8 <= bits.length; i += 8) out.push(parseInt(bits.slice(i, i + 8), 2));
  return Buffer.from(out);
}

function totp(seed) {
  const msg = Buffer.alloc(8);
  msg.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 30000)));
  const sum = crypto.createHmac('sha1', base32(seed)).update(msg).digest();
  const off = sum[sum.length - 1] & 0x0f;
  return String((sum.readUInt32BE(off) & 0x7fffffff) % 1000000).padStart(6, '0');
}

// snapshot reads the page's visible fields, buttons and links (tagging each for a later click).
function snapshot() {
  const vis = (el) => {
    const r = el.getBoundingClientRect();
    const st = getComputedStyle(el);
    return r.width > 0 && r.height > 0 && st.visibility !== 'hidden' && st.display !== 'none';
  };
  const labelOf = (el) => {
    const parts = [];
    if (el.labels) for (const l of el.labels) parts.push(l.innerText);
    parts.push(el.name, el.id, el.placeholder, el.getAttribute('aria-label'), el.getAttribute('autocomplete'));
    return parts.filter(Boolean).join(' ').toLowerCase();
  };
  const inputs = [];
  document.querySelectorAll('input, textarea').forEach((el) => {
    if ((el.type || '').toLowerCase() === 'hidden' || !vis(el)) return;
    const i = inputs.length;
    el.setAttribute('data-sax-i', String(i));
    inputs.push({ i, type: (el.type || 'text').toLowerCase(), label: labelOf(el), value: el.value, checked: !!el.checked, required: !!el.required });
  });
  const buttons = [];
  document.querySelectorAll('button, input[type=submit], input[type=button], [role=button], a[href]').forEach((el) => {
    if (!vis(el)) return;
    const i = buttons.length;
    el.setAttribute('data-sax-b', String(i));
    buttons.push({ i, text: (el.innerText || el.value || el.getAttribute('aria-label') || '').trim(), link: el.tagName === 'A',
      submit: (el.tagName === 'BUTTON' && (el.type || 'submit') === 'submit') || (el.tagName === 'INPUT' && el.type === 'submit') });
  });
  const captcha = !!document.querySelector('iframe[src*="recaptcha"], iframe[src*="hcaptcha"], iframe[src*="turnstile"], ' +
    'iframe[src*="captcha"], .g-recaptcha, .h-captcha, .cf-turnstile, [data-captcha], [data-sitekey]');
  return { url: location.href, host: location.host, text: document.body ? document.body.innerText.slice(0, 4000) : '', inputs, buttons, captcha };
}

// where is a page's URL without its query, for reasons (a query can be long, and carry a state or a
// code).
const where = (u) => { try { const p = new URL(u); return p.origin + p.pathname; } catch (_) { return String(u); } };

const approveRE = /^(approve|allow|authori[sz]e|accept|grant|confirm|yes|connect|continue)\b/i;
const refuseRE = /^(deny|refuse|reject|decline|cancel|no\b|don'?t allow|not now)/i;
const signupRE = /^(sign ?up|create (an |your |a new )?account|register)\b/i;

function role(inp) {
  const l = inp.label;
  const t = inp.type;
  if (t === 'checkbox') return inp.required && !inp.checked ? 'check' : '';
  if (['submit', 'button', 'radio', 'file', 'image', 'reset', 'range', 'color'].includes(t) || inp.value) return '';
  if (t === 'password') return 'password';
  if (/user.?code|device code|code shown|code (displayed|on your device)/.test(l)) return 'user_code';
  if (/one-time-code|\botp\b|totp|2fa|mfa|authenticator|verification code|security code|6-digit/.test(l)) return 'otp';
  if (job.user_code && /\bcode\b/.test(l)) return 'user_code';
  if (t === 'email' || /e-?mail|username|user name|\blogin\b|identifier/.test(l)) return 'login';
  if (/\bname\b/.test(l)) return 'name';
  return '';
}

async function run() {
  fs.mkdirSync(home, { recursive: true, mode: 0o700 });
  trustCA(job.ca);
  for (const f of ['SingletonLock', 'SingletonSocket', 'SingletonCookie']) fs.rmSync(path.join(profile, f), { force: true });
  const srv = await relay();
  const { chromium } = require('playwright-core');
  const ctx = await chromium.launchPersistentContext(profile, {
    executablePath: chromiumPath,
    headless: true,
    args: [
      '--no-sandbox', // Chromium's own sandbox needs SYS_ADMIN; the container drops every capability
      '--disable-dev-shm-usage',
      `--proxy-server=http://127.0.0.1:${srv.address().port}`,
      '--proxy-bypass-list=<-loopback>', // nothing in the sidecar's own loopback is reachable
      '--disable-background-networking',
      '--disable-component-update',
    ],
  });
  let callback = '';
  const catchURL = (u) => {
    try {
      const p = new URL(u);
      if (!callback && /^https?:$/.test(p.protocol) && isLoopback(p.hostname)) callback = p.href;
    } catch (_) { /* not a URL */ }
  };
  // The callback is the main frame's navigation to loopback (or a redirect there), never an image,
  // a script's fetch or an iframe a page points at loopback.
  const mainNav = (req) => {
    try { return req.isNavigationRequest() && !req.frame().parentFrame(); } catch (_) { return false; }
  };
  await ctx.route((u) => isLoopback(u.hostname), async (route) => {
    if (!mainNav(route.request())) { await route.abort(); return; }
    catchURL(route.request().url());
    await route.fulfill({ status: 200, contentType: 'text/html', body: '<!doctype html><title>Done</title><h1>You can close this window.</h1>' });
  });
  ctx.on('request', (req) => {
    if (!mainNav(req)) return;
    try {
      const u = new URL(req.url());
      if (isLoopback(u.hostname)) catchURL(req.url());
      else if (/^https?:$/.test(u.protocol) && !allowedHost(urlHost(u.href)) && !offHost) offHost = u.host;
    } catch (_) { /* */ }
  });
  ctx.on('response', (resp) => {
    const loc = resp.headers().location;
    if (resp.status() >= 300 && resp.status() < 400 && loc && mainNav(resp.request())) {
      try { catchURL(new URL(loc, resp.url()).href); } catch (_) { /* */ }
    }
  });
  try {
    return await drive(ctx, () => callback);
  } finally {
    await ctx.close().catch(() => {});
    srv.close();
  }
}

async function drive(ctx, callback) {
  // The runner checks the task's host first; this is the browser's own check.
  if (!allowedHost(urlHost(job.url))) {
    return { outcome: 'stuck', reason: `the page at ${where(job.url)} isn't on one of the world's sign-in hosts` };
  }
  const leftHosts = () => ({ outcome: 'stuck', url: job.url, reason: `the page led to ${offHost}, which isn't one of the world's sign-in hosts` });
  const page = ctx.pages()[0] || await ctx.newPage();
  try {
    await page.goto(job.url, { waitUntil: 'domcontentloaded', timeout: 30000 });
  } catch (err) {
    if (offHost) return leftHosts();
    if (!callback()) return { outcome: 'error', reason: `opening ${where(job.url)}: ${err.message.split('\n')[0]}` };
  }
  let last = '';
  let same = 0;
  let signedIn = false;
  let signupClicked = false;
  let decided = '';
  for (let step = 0; step < 30; step++) {
    if (callback()) return { outcome: 'callback', callback: callback() };
    if (offHost) return leftHosts();
    await page.waitForLoadState('domcontentloaded').catch(() => {});
    await page.waitForTimeout(300);
    if (callback()) return { outcome: 'callback', callback: callback() };
    if (offHost) return leftHosts();
    let s;
    try {
      s = await page.evaluate(snapshot);
    } catch (_) {
      continue; // navigating
    }
    const text = s.text.toLowerCase();
    if (s.captcha || /captcha|i'?m not a robot|verify (that )?you are (a )?human/.test(text)) {
      return { outcome: 'captcha', url: s.url, reason: `a CAPTCHA at ${where(s.url)}` };
    }
    const sig = s.url + '\n' + s.text + '\n' + s.inputs.map((x) => x.label + '=' + x.value).join('\n');
    same = sig === last ? same + 1 : 0;
    last = sig;
    if (same >= 2) return { outcome: 'stuck', url: s.url, reason: `the page at ${where(s.url)} didn't change: "${s.text.slice(0, 200)}"` };

    // After a sign-in attempt, the page's answer comes before its fields (which a failed sign-in
    // shows again): a wrong password ends the task; an account that doesn't exist yet signs up, once.
    if (signedIn && /wrong password|incorrect password|invalid (email|password|credentials|login)/.test(text)) {
      return { outcome: 'stuck', url: s.url, reason: `sign-in failed at ${where(s.url)}: "${s.text.slice(0, 200)}"` };
    }
    const signup = s.buttons.find((b) => signupRE.test(b.text));
    if (signedIn && !signupClicked && signup && /no account|not found|doesn'?t exist|does not exist|create an account|sign up/.test(text)) {
      signupClicked = true;
      await Promise.all([page.waitForNavigation({ timeout: 15000 }).catch(() => {}), page.locator(`[data-sax-b="${signup.i}"]`).click()]);
      continue;
    }

    // Fields first: sign-in, a TOTP code, a device's code, a sign-up form.
    let filled = 0;
    let lastFilled = null;
    let moved = false;
    for (const inp of s.inputs) {
      const r = role(inp);
      if (!r) continue;
      const el = page.locator(`[data-sax-i="${inp.i}"]`);
      if (['login', 'password', 'otp'].includes(r) && !signInHosts.has(urlHost(s.url))) {
        return { outcome: 'stuck', url: s.url, reason: `the page at ${s.host} asked for the account's sign-in, and it isn't one of the world's sign-in hosts` };
      }
      let v = '';
      switch (r) {
        case 'check': await el.check().catch(() => {}); filled++; continue;
        case 'login': v = secret('email') || secret('username'); break;
        case 'password': v = secret('password'); signedIn = true; break;
        case 'otp':
          if (!secret('totp_seed')) return { outcome: 'stuck', url: s.url, reason: `the page at ${where(s.url)} asked for a one-time code, and the account has no totp_seed` };
          v = totp(secret('totp_seed'));
          break;
        case 'user_code':
          if (!job.user_code) return { outcome: 'stuck', url: s.url, reason: `the page at ${where(s.url)} asked for a device code, and none was shown` };
          v = job.user_code;
          break;
        case 'name': v = job.name || 'Test Person'; break;
      }
      if (!v) return { outcome: 'stuck', url: s.url, reason: `the page at ${where(s.url)} asked for the account's ${r}, which it doesn't have` };
      // The page may have navigated since it was read (a script, a redirect): never fill the
      // account into another host's page. Read it again instead.
      let now = '';
      try { now = new URL(page.url()).host; } catch (e) { now = ''; }
      if (now !== s.host) { moved = true; break; }
      await el.fill(v);
      filled++;
      lastFilled = el;
    }
    if (moved) continue;
    if (filled > 0) {
      const submit = s.buttons.find((b) => b.submit && !refuseRE.test(b.text) && !signupRE.test(b.text));
      await Promise.all([
        page.waitForNavigation({ timeout: 15000 }).catch(() => {}),
        submit ? page.locator(`[data-sax-b="${submit.i}"]`).click() : (lastFilled || page.keyboard).press('Enter'),
      ]);
      continue;
    }

    if (/check your (email|inbox)|verify your email|confirm your email|sent (you )?an? (verification |confirmation )?(link|email)/.test(text)) {
      return { outcome: 'verify_email', url: s.url };
    }
    // Consent.
    const want = job.approve ? approveRE : refuseRE;
    const btn = s.buttons.find((b) => !b.link && want.test(b.text)) || s.buttons.find((b) => want.test(b.text));
    const consent = s.buttons.some((b) => approveRE.test(b.text)) && s.buttons.some((b) => refuseRE.test(b.text));
    if (btn && (!decided || consent)) {
      if (decided && consent) return { outcome: 'stuck', url: s.url, reason: `the consent page at ${where(s.url)} came back after the person answered it` };
      decided = job.approve ? 'approved' : 'refused';
      await Promise.all([page.waitForNavigation({ timeout: 15000 }).catch(() => {}), page.locator(`[data-sax-b="${btn.i}"]`).click()]);
      continue;
    }
    if (decided) return { outcome: decided, url: s.url };
    if (!job.approve && s.buttons.some((b) => approveRE.test(b.text))) {
      return { outcome: 'stuck', url: s.url, reason: `the page at ${where(s.url)} offers no way to refuse` };
    }
    return { outcome: 'stuck', url: s.url, reason: `nothing the person knows applies on ${where(s.url)}: "${s.text.slice(0, 200)}"` };
  }
  return { outcome: 'stuck', reason: 'the person took more than 30 steps' };
}

run().then(
  (r) => { process.stdout.write(JSON.stringify(r) + '\n'); process.exit(0); },
  (err) => { process.stdout.write(JSON.stringify({ outcome: 'error', reason: String((err && err.message) || err).split('\n')[0] }) + '\n'); process.exit(0); },
);
