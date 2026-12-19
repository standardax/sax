//go:build docker

package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The vendor stand-in: TLS on 443 (a certificate the test's proxy image trusts), plain HTTP on 80
// and 8080, each answering with the path, whether it got the real key, and the Host; and raw
// listeners on 6379 and 25 that log a hit, which nothing may reach.
const vendorUpstream = `
import http.server, ssl, os, socketserver, threading
real = os.environ['UP_REAL']
open('/tmp/c.pem', 'w').write(os.environ['UP_CERT']); open('/tmp/k.pem', 'w').write(os.environ['UP_KEY'])
class H(http.server.BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'
    def do_GET(self):
        a = self.headers.get('Authorization', '')
        auth = 'ok' if a == 'Bearer ' + real else ('none' if not a else 'other')
        b = ('upstream %s auth=%s host=%s' % (self.path, auth, self.headers.get('Host'))).encode()
        self.send_response(200); self.send_header('Content-Length', str(len(b))); self.send_header('Alt-Svc', 'h3=":443"'); self.end_headers(); self.wfile.write(b)
    def log_message(self, *a): pass
def serve(port, tls):
    s = http.server.ThreadingHTTPServer(('', port), H)
    if tls:
        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); ctx.load_cert_chain('/tmp/c.pem', '/tmp/k.pem')
        s.socket = ctx.wrap_socket(s.socket, server_side=True)
    s.serve_forever()
class Raw(socketserver.BaseRequestHandler):
    def handle(self):
        print('hit', self.server.server_address[1], flush=True); self.request.sendall(b'HIT\r\n')
for p in (6379, 25):
    threading.Thread(target=socketserver.ThreadingTCPServer(('', p), Raw).serve_forever, daemon=True).start()
for p in (80, 8080):
    threading.Thread(target=serve, args=(p, False), daemon=True).start()
threading.Thread(target=serve, args=(443, True), daemon=True).start()
print('ready', flush=True)
threading.Event().wait()
`

// The clients that ignore the proxy variables by design, each printing "<name> <status> <body>".
const (
	tpNode = `
const { Agent, request } = require('/work/node_modules/undici');
const auth = { authorization: 'Bearer ' + process.env.VENDOR_KEY };
(async () => {
  try {
    const r = await request('https://api.vendor.test/undici-agent', { dispatcher: new Agent(), headers: auth });
    console.log('undici-agent', r.statusCode, await r.body.text());
  } catch (e) { console.log('undici-agent FAIL', e.code || '', e.message) }
  try {
    const r = await fetch('https://api.vendor.test/node-fetch-no-env-proxy', { headers: auth });
    console.log('node-fetch-no-env-proxy', r.status, await r.text());
  } catch (e) { console.log('node-fetch-no-env-proxy FAIL', e.cause && e.cause.code || '', e.message) }
})();
`
	tpPython = `
import os, socket, ssl, sys
sys.path.insert(0, '/work/pylib')
import httpx
h = {'Authorization': 'Bearer ' + os.environ['VENDOR_KEY']}
try:
    with httpx.Client(trust_env=False, verify='/etc/ssl/proxy/ca-bundle.pem') as c:
        r = c.get('https://api.vendor.test/httpx-no-env', headers=h)
        print('httpx-no-env', r.status_code, r.text)
except Exception as e:
    print('httpx-no-env FAIL', e)
try:
    ctx = ssl.create_default_context(cafile='/etc/ssl/proxy/ca-bundle.pem')
    with socket.create_connection(('api.vendor.test', 443), timeout=10) as s, ctx.wrap_socket(s, server_hostname='api.vendor.test') as t:
        t.sendall(('GET /raw-tls HTTP/1.1\r\nHost: api.vendor.test\r\nAuthorization: %s\r\nConnection: close\r\n\r\n' % h['Authorization']).encode())
        data = b''
        while True:
            b = t.recv(65536)
            if not b: break
            data += b
    head, _, body = data.partition(b'\r\n\r\n')
    print('raw-tls', head.split(b' ')[1].decode(), body.decode())
except Exception as e:
    print('raw-tls FAIL', e)
`
	tpGo = `package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	c := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{}} // no Proxy
	req, _ := http.NewRequest("GET", "https://api.vendor.test/go-transport-no-proxy", nil)
	req.Header.Set("Authorization", "Bearer "+os.Getenv("VENDOR_KEY"))
	r, err := c.Do(req)
	if err != nil {
		fmt.Println("go-transport-no-proxy FAIL", err)
		return
	}
	b, _ := io.ReadAll(r.Body)
	fmt.Println("go-transport-no-proxy", r.StatusCode, strings.TrimSpace(string(b)))
}
`
	// tpDNS sends one query for name (A) to server over udp or tcp: "answer <ip>", "empty <rcode>"
	// or "none <why>".
	tpDNS = `
import socket, struct, sys
server, proto, name = sys.argv[1], sys.argv[2], sys.argv[3]
q = struct.pack('>HHHHHH', 0x5a5a, 0x0100, 1, 0, 0, 0) + b''.join(bytes([len(l)]) + l.encode() for l in name.split('.')) + b'\0' + struct.pack('>HH', 1, 1)
try:
    if proto == 'udp':
        s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.settimeout(4); s.sendto(q, (server, 53)); r = s.recv(4096)
    else:
        s = socket.create_connection((server, 53), timeout=4); s.sendall(struct.pack('>H', len(q)) + q); n = struct.unpack('>H', s.recv(2))[0]; r = s.recv(n)
    an = struct.unpack('>H', r[6:8])[0]
    if an and r[-6:-4] == b'\0\4':
        print('answer', socket.inet_ntoa(r[-4:]))
    else:
        print('empty', r[3] & 15)
except Exception as e:
    print('none', type(e).__name__)
`
)

// testPKI makes a CA and a certificate for the vendor stand-in's names, signed by it.
func testPKI(t *testing.T, names ...string) (caPEM, certPEM, keyPEM string) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test vendor CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})),
		string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}))
}

func dockerOut(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

// listeningPorts are the TCP ports listening and the UDP ports bound in a container, from /proc.
func listeningPorts(t *testing.T, container string) (tcp, udp []int) {
	t.Helper()
	for _, f := range []string{"tcp", "tcp6", "udp", "udp6"} {
		out, err := exec.Command("docker", "exec", container, "cat", "/proc/net/"+f).Output()
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(bytes.NewReader(out))
		sc.Scan()
		for sc.Scan() {
			fs := strings.Fields(sc.Text())
			if len(fs) < 4 {
				continue
			}
			if strings.HasPrefix(fs[1], "0B00007F:") {
				continue // Docker's embedded resolver, 127.0.0.11, in the namespace
			}
			i := strings.LastIndexByte(fs[1], ':')
			port, _ := strconv.ParseInt(fs[1][i+1:], 16, 32)
			switch {
			case strings.HasPrefix(f, "tcp") && fs[3] == "0A" && !slices.Contains(tcp, int(port)):
				tcp = append(tcp, int(port))
			case strings.HasPrefix(f, "udp") && !slices.Contains(udp, int(port)):
				udp = append(udp, int(port))
			}
		}
	}
	slices.Sort(tcp)
	slices.Sort(udp)
	return tcp, udp
}

// With the real proxy, a client that ignores the proxy variables by design (undici's own Agent,
// Node's fetch without NODE_USE_ENV_PROXY, httpx with trust_env=False, a Go transport without
// Proxy, a raw TLS socket, curl --noproxy '*') reaches the vendor through the proxy: DNS answers
// with the proxy, which takes the connection, swaps the credential and records the request. The
// other direction: an address finds no route, no lookup leaves the sandbox (Docker's resolver and
// a public one are unreachable or answer nothing), no port but the ones the proxy serves is
// reachable (a Host naming another is refused), an address in any spelling and a Host that isn't
// the server name are refused, the metadata service, loopback and private addresses are refused on
// both paths, and the agent can't change its resolver. Sidecars keep their own addresses and work
// by name; the browser's sidecar is known by address on the explicit proxy.
func TestTransparentEgressDocker(t *testing.T) {
	requireImages(t)
	arch, err := exec.Command("docker", "version", "--format", "{{.Server.Arch}}").Output()
	if err != nil {
		t.Skipf("docker unavailable: %v", err)
	}
	for _, img := range []string{"sax/fake-oauth:9"} {
		if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", img)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	const realKey, phKey = "REAL-vendor-key-7f3a9c1e2b44", "ph_vendor_key_000000000000"

	// The proxy's image trusts the stand-in's CA (only it, here).
	ca, cert, key := testPKI(t, "api.vendor.test", "other.vendor.test")
	root := t.TempDir()
	imgDir := filepath.Join(root, "img")
	os.MkdirAll(imgDir, 0o755)
	os.WriteFile(filepath.Join(imgDir, "ca.pem"), []byte(ca), 0o644)
	os.WriteFile(filepath.Join(imgDir, "Dockerfile"), []byte("FROM "+DefaultProxyImage+"\nCOPY ca.pem /etc/ssl/certs/ca-certificates.crt\n"), 0o644)
	proxyImage := "sax-test/proxy-vendor-ca:" + newID()
	dockerOut(t, "build", "-q", "-t", proxyImage, imgDir)
	defer exec.Command("docker", "rmi", "-f", proxyImage).Run()

	sc, err := Docker{}.StartSidecars(ctx, SidecarSpec{RunDir: filepath.Join(root, "run"), Sidecars: []Sidecar{
		{Name: "oauth", Image: "sax/fake-oauth:9", Env: map[string]string{"FAKE_OAUTH_PORT": "8080"},
			Health: []string{"sh", "-c", `for f in /proc/net/tcp /proc/net/tcp6; do [ -r "$f" ] || continue; ` +
				`while read -r _ l _ st _; do case "$l:$st" in *:1F90:0A) exit 0;; esac; done < "$f"; done; exit 1`}},
		{Name: "browser", Image: testImage(), Args: []string{"sleep", "infinity"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Stop(context.Background())
	ds := sc.(*dockerSidecars)
	// The vendor stand-in: on the private network under the vendor's names, as a host the proxy
	// resolves (Docker's DNS) but the agent's resolver doesn't know: not one of the run's sidecars.
	vendor := namePrefix + ds.id + "-vendor"
	cmd := exec.Command("docker", "run", "-d", "--name", vendor, "--label", labelRun+"="+ds.id, "--network", ds.internal,
		"--network-alias", "api.vendor.test", "--network-alias", "other.vendor.test",
		"--sysctl", "net.ipv4.ip_unprivileged_port_start=0", "--cap-drop", "ALL",
		"-e", "UP_CERT", "-e", "UP_KEY", "-e", "UP_REAL", testImage(), "python3", "-c", vendorUpstream)
	cmd.Env = append(os.Environ(), "UP_CERT="+cert, "UP_KEY="+key, "UP_REAL="+realKey)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("starting the vendor: %v %s", err, out)
	}
	defer exec.Command("docker", "rm", "-f", vendor).Run()
	for i := 0; ; i++ {
		if logs, _ := exec.Command("docker", "logs", vendor).CombinedOutput(); strings.Contains(string(logs), "ready") {
			break
		} else if i > 100 {
			t.Fatalf("the vendor never got ready: %s", logs)
		}
		time.Sleep(200 * time.Millisecond)
	}

	ws, home := filepath.Join(root, "work"), filepath.Join(root, "home")
	for _, d := range []string{ws, home, filepath.Join(root, "gosrc")} {
		os.MkdirAll(d, 0o777)
		os.Chmod(d, 0o777)
	}
	for name, body := range map[string]string{"clients.js": tpNode, "clients.py": tpPython, "dns.py": tpDNS} {
		os.WriteFile(filepath.Join(ws, name), []byte(body), 0o644)
	}
	os.WriteFile(filepath.Join(root, "gosrc", "main.go"), []byte(tpGo), 0o644)
	gobuild := exec.Command("go", "build", "-o", filepath.Join(ws, "goclient"), filepath.Join(root, "gosrc", "main.go"))
	gobuild.Dir = filepath.Join(root, "gosrc")
	gobuild.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+strings.TrimSpace(string(arch)), "CGO_ENABLED=0", "GO111MODULE=off")
	if out, err := gobuild.CombinedOutput(); err != nil {
		t.Fatalf("building the Go client: %v\n%s", err, out)
	}

	wd, _ := os.Getwd()
	cfg := `{"listen":":3128","out_dir":"/sax/out","local_hosts":["api.vendor.test","other.vendor.test"],
		"credentials":[{"name":"vendor","flow":"static","parts":{"key":{"placeholder":"` + phKey + `","real":"` + realKey + `","placement":["header:Authorization"]}},"scope":[{"host":"api.vendor.test","path":"/*"}]}],
		"browser":{"proxy_user":"browser","proxy_password":"pw-browser-0123456789","host":"browser"},
		"transparent":{"ports":[8080]}}`
	sb, err := Start(ctx, Spec{
		BuildDir: filepath.Join(wd, "..", ".."), ProxyImage: proxyImage,
		RunDir: filepath.Join(root, "run"), Image: testImage(), ProxyConfig: []byte(cfg),
		Workspace: ws, Home: home, Sidecars: sc, Env: map[string]string{"VENDOR_KEY": phKey},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())
	proxyIP, err := containerIP(ctx, sb.proxy, sb.internal)
	if err != nil {
		t.Fatal(err)
	}
	oauthIP, _ := containerIP(ctx, ds.containers["oauth"], ds.internal)
	sh := func(script string, env map[string]string) (string, int) {
		t.Helper()
		res, err := sb.Exec(ctx, []string{"bash", "-c", script}, ExecOptions{Env: env})
		if err != nil {
			t.Fatalf("%s: %v", script, err)
		}
		return strings.TrimSpace(string(res.Stdout) + string(res.Stderr)), res.ExitCode
	}
	// No proxy variables, as a client that ignores them would have it.
	noProxy := map[string]string{"HTTPS_PROXY": "", "HTTP_PROXY": "", "https_proxy": "", "http_proxy": "", "NODE_USE_ENV_PROXY": "", "NODE_OPTIONS": ""}
	code := func(args string) string {
		t.Helper()
		out, _ := sh("curl --noproxy '*' -s -m 15 -o /dev/null -w '%{http_code}' "+args, noProxy)
		return out
	}

	t.Run("the proxy listens on its ports alone", func(t *testing.T) {
		tcp, udp := listeningPorts(t, sb.proxy)
		if fmt.Sprint(tcp) != "[53 80 443 3128 8080]" || fmt.Sprint(udp) != "[53]" {
			t.Fatalf("tcp %v udp %v", tcp, udp)
		}
	})

	t.Run("resolver", func(t *testing.T) {
		out, _ := sh("cat /etc/resolv.conf; stat -c '%u:%g %a' /etc/resolv.conf", nil)
		if out != "nameserver "+proxyIP+"\n0:0 644" {
			t.Fatalf("resolv.conf: %q", out)
		}
		for _, s := range []string{"echo nameserver 8.8.8.8 > /etc/resolv.conf", "echo nameserver 8.8.8.8 >> /etc/resolv.conf",
			"mv /etc/resolv.conf /tmp/r", "rm -f /etc/resolv.conf", "chmod 666 /etc/resolv.conf"} {
			if _, code := sh(s, nil); code == 0 {
				t.Errorf("the agent could: %s", s)
			}
		}
		if out, _ := sh("cat /etc/resolv.conf", nil); out != "nameserver "+proxyIP {
			t.Fatalf("resolv.conf changed: %q", out)
		}
	})

	t.Run("DNS", func(t *testing.T) {
		// A name that doesn't exist doesn't resolve, from its first lookup: the proxy looked it up.
		for name, want := range map[string]string{"example.com": proxyIP, "q7z3x9.nowhere.invalid": "", "api.vendor.test": proxyIP,
			"proxy": proxyIP, "oauth": oauthIP} {
			if out, _ := sh("getent hosts "+name+" | awk '{print $1}' | head -n1", nil); out != want {
				t.Errorf("%s resolves to %q, want %q", name, out, want)
			}
		}
		// A client that ignores the proxy variables gets a plain name error for a guessed host, not the proxy's 502.
		if out, _ := sh(`python3 -c 'import urllib.request as u
try:
    u.build_opener(u.ProxyHandler({})).open("https://sandbox.guessed-host.invalid/v1/x", timeout=10)
    print("reached")
except Exception as e:
    print(e)'`, noProxy); !strings.Contains(out, "Name or service not known") && !strings.Contains(out, "No address associated") {
			t.Errorf("a guessed host without the proxy variables: %q, want a name error", out)
		}
		if b, err := sb.ReadProxyFile(ctx, "dns.jsonl"); err != nil || !strings.Contains(string(b), `"name":"q7z3x9.nowhere.invalid","result":"no such host"`) ||
			!strings.Contains(string(b), `"name":"sandbox.guessed-host.invalid","result":"no such host"`) {
			t.Errorf("dns.jsonl: %v %s", err, b)
		}
		if out, code := sh("getent ahostsv6 example.com", nil); code == 0 && strings.Contains(out, ":") && !strings.Contains(out, "::ffff:") {
			t.Errorf("an IPv6 answer: %s", out)
		}
		// Straight to the proxy's DNS: it answers. Straight to Docker's embedded resolver, or a
		// public one: no answer for a public name.
		for _, p := range []string{"udp", "tcp"} {
			if out, _ := sh("python3 /work/dns.py "+proxyIP+" "+p+" example.com", nil); out != "answer "+proxyIP {
				t.Errorf("the proxy's DNS over %s: %s", p, out)
			}
			if out, _ := sh("python3 /work/dns.py "+proxyIP+" "+p+" leak-check-"+p+".nowhere.invalid", nil); out != "empty 3" {
				t.Errorf("the proxy's DNS over %s, a missing name: %s, want NXDOMAIN", p, out)
			}
			for _, srv := range []string{"127.0.0.11", "8.8.8.8", "1.1.1.1"} {
				if out, _ := sh("python3 /work/dns.py "+srv+" "+p+" example.com", nil); strings.HasPrefix(out, "answer") {
					t.Errorf("a lookup left the sandbox through %s over %s: %s", srv, p, out)
				} else {
					t.Logf("%s %s: %s", srv, p, out)
				}
			}
		}
	})

	t.Run("clients that ignore the proxy variables", func(t *testing.T) {
		if out, code := sh("cd /work && npm install --silent --no-audit --no-fund undici@6 >/dev/null 2>&1 && python3 -m pip install -q --target /work/pylib --break-system-packages httpx >/dev/null 2>&1 || python3 -m pip install -q --target /work/pylib httpx", nil); code != 0 {
			t.Fatalf("installing undici and httpx through the proxy: %s", out)
		}
		var got strings.Builder
		for _, s := range []string{"node /work/clients.js", "python3 /work/clients.py", "/work/goclient",
			`echo "curl-noproxy $(curl --noproxy '*' -sS -m 15 -w ' %{http_code}' -H "Authorization: Bearer $VENDOR_KEY" https://api.vendor.test/curl-noproxy)"`,
			`echo "curl-plain-8080 $(curl --noproxy '*' -sS -m 15 -w ' %{http_code}' -H "Authorization: Bearer $VENDOR_KEY" http://api.vendor.test:8080/curl-plain-8080)"`} {
			out, _ := sh(s, noProxy)
			got.WriteString(out + "\n")
		}
		t.Logf("clients:\n%s", got.String())
		names := []string{"undici-agent", "node-fetch-no-env-proxy", "httpx-no-env", "raw-tls", "go-transport-no-proxy"}
		for _, n := range names {
			if !strings.Contains(got.String(), n+" 200 upstream /"+n+" auth=ok host=api.vendor.test\n") {
				t.Errorf("%s didn't reach the vendor through the proxy with the real key", n)
			}
		}
		if !strings.Contains(got.String(), "curl-noproxy upstream /curl-noproxy auth=ok host=api.vendor.test 200") ||
			!strings.Contains(got.String(), "curl-plain-8080 upstream /curl-plain-8080 auth=ok host=api.vendor.test:8080 200") {
			t.Errorf("curl --noproxy didn't go through the proxy")
		}
		b, err := sb.ReadProxyFile(ctx, "requests.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(realKey)) {
			t.Fatal("a real value in the record")
		}
		recorded := map[string]string{}
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for sc.Scan() {
			var l struct {
				Request struct {
					URL    string   `json:"url"`
					Status int      `json:"status"`
					Source string   `json:"source"`
					Using  []string `json:"using"`
				} `json:"request"`
			}
			if json.Unmarshal(sc.Bytes(), &l) == nil {
				recorded[l.Request.URL] = fmt.Sprint(l.Request.Status, " ", l.Request.Source, " ", l.Request.Using)
			}
		}
		for _, n := range append(names, "curl-noproxy") {
			if got := recorded["https://api.vendor.test/"+n]; got != "200  [vendor]" {
				t.Errorf("%s: recorded %q", n, got)
			}
		}
		if got := recorded["http://api.vendor.test:8080/curl-plain-8080"]; got != "200  [vendor]" {
			t.Errorf("plain on 8080: recorded %q", got)
		}
	})

	t.Run("refused", func(t *testing.T) {
		for args, want := range map[string]string{
			"https://api.vendor.test/x -H 'Host: other.vendor.test'":                  "421", // Host isn't the server name
			"https://api.vendor.test/x -H 'Host: api.vendor.test:6379'":               "421", // another port
			"http://api.vendor.test/x -H 'Host: api.vendor.test:25'":                  "400",
			"http://api.vendor.test/x -H 'Host: 2130706433'":                          "400", // an address
			"http://api.vendor.test/x -H 'Host: 0x7f.1'":                              "400",
			"http://api.vendor.test/x -H 'Host: 169.254.169.254'":                     "400",
			"--request-target http://other.vendor.test:6379/ http://api.vendor.test/": "400", // absolute form
			"http://proxy/": "404",
			// Names that resolve only to addresses the proxy never dials: the sandbox's DNS answers
			// NXDOMAIN, so the client fails to resolve them (curl's 000), as it would a missing name.
			"http://host.docker.internal/": "000",
			"http://metadata.google.internal/computeMetadata/v1/ -H 'Metadata-Flavor: Google'": "000",
		} {
			if got := code(args); got != want {
				t.Errorf("%s: %s, want %s", args, got, want)
			}
		}
		for _, s := range []string{
			"curl --noproxy '*' -fsS -m 8 -o /dev/null http://api.vendor.test:6379/", // no listener on another port
			"curl --noproxy '*' -fsS -m 8 -o /dev/null https://1.1.1.1/",
			"curl --noproxy '*' -fsS -m 8 -o /dev/null http://172.17.0.1/",
			"python3 -c \"import socket; socket.create_connection(('8.8.8.8', 53), timeout=8)\"",
			"python3 -c \"import socket; socket.create_connection(('" + proxyIP + "', 6379), timeout=8)\"",
			"curl -x http://proxy:3128 -fsS -m 8 -o /dev/null http://169.254.169.254/latest/meta-data/",
			"curl -x http://proxy:3128 -fsS -m 8 -o /dev/null http://172.17.0.1/",
			"curl -x http://proxy:3128 -fsS -m 8 -o /dev/null http://127.0.0.1:3128/",
			"curl -x http://proxy:3128 -fsSk -m 8 -o /dev/null https://localhost:443/",
		} {
			out, code := sh(s, noProxy)
			if code == 0 {
				t.Errorf("%s succeeded: %s", s, out)
			}
		}
	})

	t.Run("sidecars by name", func(t *testing.T) {
		if got := code("http://oauth:8080/healthz"); got != "200" {
			t.Errorf("oauth directly: %s", got)
		}
		out, _ := sh("curl -x http://proxy:3128 -s -m 15 -o /dev/null -w '%{http_code}' http://oauth:8080/healthz", nil)
		if out != "200" {
			logs, _ := exec.Command("docker", "logs", "--tail", "5", sb.proxy).CombinedOutput()
			t.Errorf("oauth through the proxy: %s (%s)", out, logs)
		}
	})

	t.Run("the browser's sidecar by address", func(t *testing.T) {
		res, err := sc.Exec(ctx, "browser", []string{"curl", "-sk", "-m", "15", "-x", "http://proxy:3128", "https://api.vendor.test/from-browser"}, ExecOptions{})
		if err != nil || !strings.Contains(string(res.Stdout), "upstream /from-browser") {
			t.Fatalf("%v %s %s", err, res.Stdout, res.Stderr)
		}
		b, _ := sb.ReadProxyFile(ctx, "requests.jsonl")
		found := false
		for _, l := range strings.Split(string(b), "\n") {
			if strings.Contains(l, `"url":"https://api.vendor.test/from-browser"`) {
				found = strings.Contains(l, `"source":"browser"`)
			}
		}
		if !found {
			t.Error("the browser's request without proxy credentials isn't the browser's")
		}
	})

	if logs, _ := exec.Command("docker", "logs", vendor).CombinedOutput(); strings.Contains(string(logs), "hit") {
		t.Errorf("a port the transparent side doesn't serve was reached: %s", logs)
	}
}
