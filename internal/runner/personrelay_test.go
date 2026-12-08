package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// relayResets is a node harness for a relay (person.js's here, browser.js's in images'
// TestBrowserRelaySurvivesResets, which keeps a copy), given as startRelay(proxy): a proxy that
// holds every request (but /half, whose answer it resets midway), then requests the relay refuses
// or forwards, each reset by its client as Chromium resets a request or a tunnel it no longer wants
// (closing the browser does). The relay must outlive every reset and still answer: it prints
// "alive". CASES is a JSON list of a request and when its client resets: "reply" once the relay
// answered, "later" with the request in flight, "close" never (the relay must close it).
const relayResets = `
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
`

// person.js's relay outlives Chromium resetting what it refused (a CONNECT or an upgrade off the
// sign-in hosts, Chromium's own update traffic) and what it forwarded: an unhandled 'error' event
// on any of them ends the person's process (TestPersonDocker/signup failed so, on Linux, when
// Chromium reset a refused tunnel).
func TestPersonRelaySurvivesResets(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	src, _, ok := strings.Cut(string(personJS), "\nrun().then(")
	if !ok {
		t.Fatal("person.js's entry point moved")
	}
	start := "\nconst startRelay = (proxy) => { job.proxy = proxy; return relay(); };\n"
	cases := strings.ReplaceAll(`[
		["CONNECT elsewhere.test:443 HTTP/1.1\r\nHost: elsewhere.test:443\r\n\r\n", "reply"],
		["GET http://elsewhere.test/ws HTTP/1.1\r\nHost: elsewhere.test\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", "reply"],
		["POST http://elsewhere.test/form HTTP/1.1\r\nHost: elsewhere.test\r\nContent-Length: 100000\r\n\r\npartial", "later"],
		["CONNECT update.googleapis.com:443 HTTP/1.1\r\n\r\n", "reply"],
		["POST http://update.googleapis.com/service/update2/json HTTP/1.1\r\nHost: update.googleapis.com\r\nContent-Length: 100000\r\n\r\npartial", "later"],
		["POST http://DOCS/form HTTP/1.1\r\nHost: DOCS\r\nContent-Length: 100000\r\n\r\npartial", "later"],
		["GET http://DOCS/half HTTP/1.1\r\nHost: DOCS\r\n\r\n", "close"],
		["CONNECT DOCS HTTP/1.1\r\n\r\n", "later"],
		["GET http://DOCS/ws HTTP/1.1\r\nHost: DOCS\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", "later"]
	]`, "DOCS", "oauth:8080")
	f := filepath.Join(t.TempDir(), "relay.js")
	if err := os.WriteFile(f, []byte(src+start+relayResets), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, f)
	cmd.Env = []string{`SAX_PERSON_JOB={"kind":"authorize","proxy_user":"person","sign_in_hosts":["oauth:8080"]}`, "CASES=" + cases}
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "alive" {
		t.Errorf("after the clients' resets: %v\n%s", err, out)
	}
}
