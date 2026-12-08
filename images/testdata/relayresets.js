// relayresets.js: a node harness for a relay (person.js's, in internal/runner's
// TestPersonRelaySurvivesResets, and browser.js's, in images' TestBrowserRelaySurvivesResets),
// appended to the relay's script with startRelay(proxy) defined. A proxy holds every request (but
// /half, whose answer it resets midway); then come requests the relay refuses or forwards, each
// reset by its client as Chromium resets a request or a tunnel it no longer wants (closing the
// browser does). The relay must outlive every reset and still answer: it prints "alive". CASES is a
// JSON list of a request and when its client resets: "reply" once the relay answered, "later" with
// the request in flight, "close" never (the relay must close it).
const reset = (port, write, when) => new Promise((resolve) => {
  const c = net.connect(port, '127.0.0.1', () => c.write(write));
  c.on('error', () => {});
  c.on('close', resolve);
  if (when === 'reply') c.once('data', () => c.resetAndDestroy());
  else if (when === 'later') setTimeout(() => c.resetAndDestroy(), 200);
  // 'close': the proxy resets its answer midway, and the relay must close this request.
  else {
    const t = setTimeout(() => { console.log('not closed: ' + write.split('\r\n')[0]); process.exit(0); }, 5000);
    c.on('close', () => clearTimeout(t));
    c.resume();
  }
});
// The proxy holds every request, never answering, except /half: it answers with headers and
// part of a body, then resets.
const proxy = net.createServer((s) => {
  s.on('error', () => {});
  s.on('data', (b) => {
    if (b.toString().includes('/half ')) {
      s.write('HTTP/1.1 200 OK\r\nContent-Length: 100000\r\n\r\npartial');
      setTimeout(() => s.resetAndDestroy(), 100);
    }
  });
});
proxy.listen(0, '127.0.0.1', async () => {
  const srv = await startRelay('127.0.0.1:' + proxy.address().port);
  const port = srv.address().port;
  for (const [write, when] of JSON.parse(process.env.CASES)) await reset(port, write, when);
  const c = net.connect(port, '127.0.0.1', () => c.write('CONNECT update.googleapis.com:443 HTTP/1.1\r\n\r\n'));
  c.on('error', (err) => { console.log('relay gone: ' + err.message); process.exit(0); });
  c.once('data', (b) => { console.log(b.toString().startsWith('HTTP/1.1 403') ? 'alive' : 'answer: ' + b); process.exit(0); });
});
