//go:build docker

package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// The Node clients the test runs in the agent's container: Node's own fetch and global agents,
// and the agents libraries make themselves, which Node routes through the proxy variables only
// with the images' preload: a keep-alive https.Agent (stripe-node's transport), a class extending
// it (agentkeepalive's, which node-fetch callers such as reductoai pass), an old-style subclass,
// agent: false, and Agent imported by name from ESM. Each prints "<name> <status> <body>".
const envProxyClients = `
const https = require('https'), http = require('http'), util = require('util');
const get = (mod, url, opts) => new Promise((res, rej) => {
  const r = mod.get(url, opts || {}, x => { let b = ''; x.on('data', d => b += d); x.on('end', () => res(x.statusCode + ' ' + b.trim())) });
  r.on('error', rej); r.setTimeout(15000, () => r.destroy(new Error('timeout')));
});
function OldStyle(o) { https.Agent.call(this, o) }
util.inherits(OldStyle, https.Agent);
const clients = {
  'fetch': u => fetch(u).then(async r => r.status + ' ' + (await r.text()).trim()),
  'global-agent': u => get(u.startsWith('https') ? https : http, u),
  'keepalive-agent': u => get(u.startsWith('https') ? https : http, u, { agent: new (u.startsWith('https') ? https : http).Agent({ keepAlive: true }) }),
  'subclass-agent': u => get(u.startsWith('https') ? https : http, u, { agent: new (class extends (u.startsWith('https') ? https : http).Agent {})({ keepAlive: true }) }),
  'old-style-agent': u => u.startsWith('https') ? get(https, u, { agent: new OldStyle({ keepAlive: true }) }) : Promise.resolve('skip'),
  'agent-false': u => get(u.startsWith('https') ? https : http, u, { agent: false }),
};
(async () => {
  for (const base of process.argv.slice(2)) {
    for (const [name, f] of Object.entries(clients)) {
      try { console.log('node-' + name, await f(base + 'node-' + name)) } catch (e) { console.log('node-' + name, 'FAIL', e.code || '', e.message) }
    }
  }
})();
`

const envProxyESM = `
import { Agent } from 'node:https';
import https from 'node:https';
const r = https.get(process.argv[2] + 'node-esm-agent', { agent: new Agent({ keepAlive: true }) }, x => {
  let b = ''; x.on('data', d => b += d); x.on('end', () => console.log('node-esm-agent', x.statusCode, b.trim()));
});
r.on('error', e => console.log('node-esm-agent FAIL', e.code || '', e.message));
`

const envProxyPython = `
import sys, urllib.request, urllib.error, requests
for base in sys.argv[1:]:
    try:
        r = requests.get(base + 'python-requests', timeout=15)
        print('python-requests', r.status_code, r.text.strip())
    except Exception as e:
        print('python-requests FAIL', e)
    try:
        r = urllib.request.urlopen(base + 'python-urllib', timeout=15)
        print('python-urllib', r.status, r.read().decode().strip())
    except urllib.error.HTTPError as e:
        print('python-urllib', e.code, e.read().decode().strip())
    except Exception as e:
        print('python-urllib FAIL', e)
`

const envProxyGo = `package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	c := &http.Client{Timeout: 15 * time.Second}
	for _, base := range os.Args[1:] {
		r, err := c.Get(base + "go-net-http")
		if err != nil {
			fmt.Println("go-net-http FAIL", err)
			continue
		}
		b, _ := io.ReadAll(r.Body)
		fmt.Println("go-net-http", r.StatusCode, strings.TrimSpace(string(b)))
	}
}
`

// The upstream: a server on the run's private network that answers with the path it was asked for.
const envProxyUpstream = `
import http.server
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        b = ('upstream ' + self.path).encode()
        self.send_response(200); self.send_header('Content-Length', str(len(b))); self.end_headers(); self.wfile.write(b)
    def log_message(self, *a): pass
http.server.ThreadingHTTPServer(('', 8080), H).serve_forever()
`

// Every HTTP client an agent commonly uses in the harness images reaches a local upstream through
// the run's proxy, and the proxy records each request: plain HTTP to a service on the private
// network (the proxy forwards it) and HTTPS through a CONNECT tunnel the proxy terminates (to a
// host a guard refuses, so the proxy answers without anything leaving the machine). Node's agents
// that libraries make themselves (stripe-node, agentkeepalive) included. Nothing reaches a public
// host directly: a Node agent told to skip the proxy goes through it anyway (transparently).
func TestClientsReachUpstreamThroughProxy(t *testing.T) {
	requireImages(t)
	arch, err := exec.Command("docker", "version", "--format", "{{.Server.Arch}}").Output()
	if err != nil {
		t.Skipf("docker unavailable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	root := t.TempDir()
	ws, home := filepath.Join(root, "work"), filepath.Join(root, "home")
	for _, d := range []string{ws, home, filepath.Join(root, "gosrc")} {
		if err := os.MkdirAll(d, 0o777); err != nil {
			t.Fatal(err)
		}
		os.Chmod(d, 0o777)
	}
	files := map[string]string{"clients.js": envProxyClients, "esm.mjs": envProxyESM, "clients.py": envProxyPython}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(ws, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(root, "gosrc", "main.go"), []byte(envProxyGo), 0o644)
	gobuild := exec.Command("go", "build", "-o", filepath.Join(ws, "goclient"), filepath.Join(root, "gosrc", "main.go"))
	gobuild.Dir = filepath.Join(root, "gosrc")
	gobuild.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+strings.TrimSpace(string(arch)), "CGO_ENABLED=0", "GO111MODULE=off")
	if out, err := gobuild.CombinedOutput(); err != nil {
		t.Fatalf("building the Go client: %v\n%s", err, out)
	}

	sc, err := Docker{}.StartSidecars(ctx, SidecarSpec{RunDir: filepath.Join(root, "run"), Sidecars: []Sidecar{{
		Name: "upstream", Image: testImage(), Args: []string{"python3", "-c", envProxyUpstream},
		Health: []string{"python3", "-c", "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8080/', timeout=2)"},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Stop(context.Background())

	wd, _ := os.Getwd()
	sb, err := Start(ctx, Spec{
		BuildDir:    filepath.Join(wd, "..", ".."), // the real proxy, cmd/sax-proxy, built for the daemon
		RunDir:      filepath.Join(root, "run"),
		Image:       testImage(),
		ProxyConfig: []byte(`{"listen":":3128","out_dir":"/sax/out","local_hosts":["upstream"],"guards":[{"name":"offline","method":"*","to":[{"host":"tls.upstream.test"}]}]}`),
		Workspace:   ws,
		Home:        home,
		Sidecars:    sc,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())

	run := func(argv ...string) string {
		t.Helper()
		res, err := sb.Exec(ctx, argv, ExecOptions{})
		if err != nil {
			t.Fatalf("%v: %v", argv, err)
		}
		if res.ExitCode != 0 {
			t.Errorf("%v: exit %d\n%s%s", argv, res.ExitCode, res.Stdout, res.Stderr)
		}
		return string(res.Stdout)
	}
	const plain, tls = "http://upstream:8080/", "https://tls.upstream.test/"
	var out strings.Builder
	out.WriteString(run("node", "/work/clients.js", plain, tls))
	out.WriteString(run("node", "/work/esm.mjs", tls))
	out.WriteString(run("python3", "/work/clients.py", plain, tls))
	out.WriteString(run("/work/goclient", plain, tls))
	for _, base := range []string{plain, tls} {
		out.WriteString(run("curl", "-sS", "-m", "15", "-w", " %{http_code}\n", base+"curl"))
	}
	got := out.String()
	t.Logf("clients:\n%s", got)

	// Every client got the upstream's answer over HTTP and the proxy's guard answer over HTTPS.
	want := []string{"node-fetch", "node-global-agent", "node-keepalive-agent", "node-subclass-agent", "node-agent-false",
		"python-requests", "python-urllib", "go-net-http"}
	for _, name := range want {
		if !strings.Contains(got, name+" 200 upstream /"+name+"\n") {
			t.Errorf("%s didn't reach the upstream over HTTP through the proxy", name)
		}
	}
	for _, name := range append(want, "node-old-style-agent", "node-esm-agent") {
		if !strings.Contains(got, name+" 403 ") {
			t.Errorf("%s didn't reach the proxy over HTTPS", name)
		}
	}
	if !strings.Contains(got, "upstream /curl 200\n") || !strings.Contains(got, rec.ForbiddenBody+" 403\n") {
		t.Errorf("curl didn't go through the proxy")
	}

	// The proxy recorded each request.
	b, err := sb.ReadProxyFile(ctx, "requests.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	recorded := map[string]int{}
	sc2 := bufio.NewScanner(bytes.NewReader(b))
	sc2.Buffer(make([]byte, 1<<20), 1<<24)
	for sc2.Scan() {
		var l struct {
			Request struct {
				URL    string `json:"url"`
				Status int    `json:"status"`
			} `json:"request"`
		}
		if json.Unmarshal(sc2.Bytes(), &l) == nil && l.Request.URL != "" {
			recorded[l.Request.URL] = l.Request.Status
		}
	}
	for _, name := range append(want, "curl") {
		if recorded[plain+name] != 200 {
			t.Errorf("the proxy has no record of %s's HTTP request (%v)", name, recorded)
		}
	}
	for _, name := range append(want, "curl", "node-old-style-agent", "node-esm-agent") {
		if recorded[tls+name] != 403 {
			t.Errorf("the proxy has no record of %s's HTTPS request", name)
		}
	}

	// The other direction: the preload opens no way out. A Node agent told to skip the proxy
	// (proxyEnv of its own), or, with NO_PROXY=* or without the preload (NODE_OPTIONS replaced), a
	// keep-alive agent, still goes through the proxy: DNS sends it there (the transparent side),
	// where the guard answers and the request is recorded. An address finds no route at all.
	direct := `
const https = require('https');
const get = (u, o) => new Promise(r => { const q = https.get(u, o, x => r('REACHED ' + x.statusCode)); q.on('error', e => r('blocked ' + (e.code || e.message))); q.setTimeout(8000, () => q.destroy(new Error('timeout'))) });
(async () => {
  console.log(await get('https://tls.upstream.test/direct', { agent: new https.Agent({ proxyEnv: {} }) }));
  console.log(await get('https://1.1.1.1/', { agent: new https.Agent({ proxyEnv: {} }) }));
  if (process.argv[1] === 'all') console.log(await get('https://tls.upstream.test/direct', { agent: new https.Agent({ keepAlive: true }) }));
})();`
	directs := 0
	for _, c := range []struct {
		env  map[string]string
		args []string
	}{{nil, nil}, {map[string]string{"NO_PROXY": "*", "no_proxy": "*"}, []string{"all"}}, {map[string]string{"NODE_OPTIONS": "--no-deprecation"}, []string{"all"}}} {
		res, err := sb.Exec(ctx, append([]string{"node", "-e", direct}, c.args...), ExecOptions{Env: c.env})
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(res.Stdout)), "\n")
		if len(lines) != 2+len(c.args) {
			t.Errorf("env %v: %q %s", c.env, res.Stdout, res.Stderr)
			continue
		}
		for i, l := range lines {
			want := "REACHED 403" // the guard's answer: through the proxy
			if i == 1 {
				want = "blocked"
			}
			if !strings.HasPrefix(l, want) {
				t.Errorf("env %v: line %d %q, want %q", c.env, i, l, want)
			}
		}
		directs += 1 + len(c.args)
		t.Logf("env %v: %s", c.env, strings.Join(lines, "; "))
	}
	b, err = sb.ReadProxyFile(ctx, "requests.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), `"url":"https://tls.upstream.test/direct"`); n != directs {
		t.Errorf("the proxy recorded %d of the %d requests that skipped its variables", n, directs)
	}
}
