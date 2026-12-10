//go:build docker

// go test -tags docker -p 1 ./images (needs the harness images, make -C images)

// Package images tests the harness images themselves: what an agent finds in them.
package images

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

// harnessImages are the images the tests check: SAX_TEST_IMAGES (space-separated), else the
// defaults (each internal/harness/<name>/register.go's Defaults.Image, and internal/harness/chat's Image). An image that isn't built is skipped.
func harnessImages(t *testing.T) []string {
	t.Helper()
	list := strings.Fields(os.Getenv("SAX_TEST_IMAGES"))
	if len(list) == 0 {
		list = []string{"sax/claude-code:2.1.336-r7", "sax/codex:0.173.0-r7", "sax/agy:1.5.24-r7", "sax/opencode:1.19.6-r7", "sax/pi:1.8.0-r7", "sax/cursor:2026.12.04-3564be9-r7", "sax/chat:7"}
	}
	var have []string
	for _, img := range list {
		if exec.Command("docker", "image", "inspect", img).Run() == nil {
			have = append(have, img)
		} else {
			t.Logf("%s isn't built (make -C images): skipped", img)
		}
	}
	if len(have) == 0 {
		t.Skip("no harness image is built (make -C images)")
	}
	return have
}

// run runs script as the agent in a fresh, offline container of img.
func run(t *testing.T, img string, env []string, script string) (stdout, stderr string, err error) {
	t.Helper()
	args := []string{"run", "--rm", "--network", "none", "--init", "--user", "agent"}
	for _, e := range env {
		args = append(args, "-e", e)
	}
	args = append(args, img, "sh", "-c", script)
	var o, e bytes.Buffer
	cmd := exec.Command("docker", args...)
	cmd.Stdout, cmd.Stderr = &o, &e
	err = cmd.Run()
	return o.String(), e.String(), err
}

// Agents install and run Python SDKs, stop the servers they start, look at documents and
// binaries, and launch headless Chromium: python, pip (a plain `pip install` isn't refused as
// externally managed), venv, requests, ps/pgrep/pkill, file, pdftotext, strings, and Chromium's
// shared libraries are there for the agent's user.
func TestImagesHaveAgentTools(t *testing.T) {
	libs := []string{"libnss3.so", "libnspr4.so", "libasound.so.2", "libatk-bridge-2.0.so.0", "libatk-1.0.so.0",
		"libatspi.so.0", "libcairo.so.2", "libcups.so.2", "libdbus-1.so.3", "libdrm.so.2", "libgbm.so.1",
		"libglib-2.0.so.0", "libpango-1.0.so.0", "libX11.so.6", "libxcb.so.1", "libXcomposite.so.1",
		"libXdamage.so.1", "libXext.so.6", "libXfixes.so.3", "libxkbcommon.so.0", "libXrandr.so.2",
		"libfontconfig.so.1", "libfreetype.so.6"}
	script := `set -e
python --version
python -c 'import requests'
pip --version
if ls /usr/lib/python3*/EXTERNALLY-MANAGED /usr/local/lib/python3*/EXTERNALLY-MANAGED 2>/dev/null; then exit 1; fi
python -m venv /tmp/v && /tmp/v/bin/pip --version >/dev/null
ps --version; pgrep --version; pkill --version
command -v file pdftotext strings >/dev/null
command -v certutil >/dev/null
ls /usr/share/fonts/truetype/liberation* >/dev/null
for l in ` + strings.Join(libs, " ") + `; do /sbin/ldconfig -p | grep -q "$l " || { echo "missing $l"; exit 1; }; done
id -un`
	for _, img := range harnessImages(t) {
		out, errOut, err := run(t, img, nil, script)
		if err != nil || !strings.HasSuffix(strings.TrimSpace(out), "agent") {
			t.Errorf("%s: %v\n%s%s", img, err, out, errOut)
		}
	}
}

// Node's warning that its proxy agent is experimental (on every fetch through NODE_USE_ENV_PROXY)
// tells the agent there's a proxy: it's off, and Node's other warnings still show.
func TestImagesSilenceNodeProxyWarning(t *testing.T) {
	env := []string{"NODE_USE_ENV_PROXY=1", "HTTPS_PROXY=http://proxy:3128"}
	script := `node -e 'fetch("https://example.com").catch(() => {}); Buffer(1)'`
	for _, img := range harnessImages(t) {
		_, errOut, _ := run(t, img, env, script)
		if strings.Contains(errOut, "UNDICI-EHPA") || strings.Contains(errOut, "EnvHttpProxyAgent") {
			t.Errorf("%s: node warns about its proxy agent:\n%s", img, errOut)
		}
		if !strings.Contains(errOut, "DEP0005") {
			t.Errorf("%s: node's other warnings are hidden too:\n%s", img, errOut)
		}
	}
}

// Node routes only its global agents through the proxy variables (NODE_USE_ENV_PROXY); the images'
// preload (NODE_OPTIONS) gives every agent a program makes the same settings: a keep-alive agent
// (stripe-node), a subclass (agentkeepalive), an old-style one, and Agent imported by name from
// ESM. An agent that sets proxyEnv itself keeps it; one that makes its own sockets (agent-base's
// proxy agents, whose protocol getter breaks under proxyEnv) is left alone; without
// NODE_USE_ENV_PROXY nothing changes. (TestClientsReachUpstreamThroughProxy, in internal/sandbox,
// runs the clients through a real proxy.)
func TestImagesNodeAgentsTakeProxy(t *testing.T) {
	cjs := `const https = require('https'), http = require('http'), util = require('util');
const px = a => a.options.proxyEnv && a.options.proxyEnv.HTTPS_PROXY;
function Old(o) { https.Agent.call(this, o) } util.inherits(Old, https.Agent);
class OwnSockets extends http.Agent { constructor(o) { super(o); this.s = {} } get protocol() { return this.s.protocol } set protocol(v) { if (this.s) this.s.protocol = v } createSocket(r, o, cb) { super.createSocket(r, o, cb) } }
console.log([px(new https.Agent({ keepAlive: true })), px(new (class extends https.Agent {})()), px(new Old()), px(https.Agent()),
  px(new http.Agent()), new https.Agent({ proxyEnv: {} }).options.proxyEnv.HTTPS_PROXY === undefined,
  new OwnSockets().options.proxyEnv === undefined, https.globalAgent instanceof https.Agent, new https.Agent() instanceof http.Agent,
  https.Agent.defaultMaxSockets === Infinity].join(' '))`
	esm := `import { Agent } from 'node:https'; console.log(new Agent().options.proxyEnv?.HTTPS_PROXY)`
	want := "http://proxy:3128 http://proxy:3128 http://proxy:3128 http://proxy:3128 http://proxy:3128 true true true true true\nhttp://proxy:3128\n"
	env := []string{"NODE_USE_ENV_PROXY=1", "HTTPS_PROXY=http://proxy:3128", "HTTP_PROXY=http://proxy:3128"}
	script := "node -e \"$CJS\" && node --input-type=module -e \"$ESM\""
	for _, img := range harnessImages(t) {
		out, errOut, err := run(t, img, append(env, "CJS="+cjs, "ESM="+esm), script)
		if err != nil || out != want {
			t.Errorf("%s: %v\ngot  %q\nwant %q\n%s", img, err, out, want, errOut)
		}
		out, errOut, err = run(t, img, []string{"HTTPS_PROXY=http://proxy:3128", "ESM=" + esm}, "node --input-type=module -e \"$ESM\"")
		if err != nil || out != "undefined\n" {
			t.Errorf("%s: without NODE_USE_ENV_PROXY an agent got proxy settings: %v %q %s", img, err, out, errOut)
		}
	}
}

// Nothing in an image names sax or standardax: no /etc/sax, no path, and no text file sax's
// Dockerfiles put there (the base image's own files, such as its keyrings and Python's xml.sax,
// are the baseline).
func TestImagesDontNameSax(t *testing.T) {
	images := harnessImages(t)
	df, err := os.ReadFile("claude-code/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	base := regexp.MustCompile(`(?m)^FROM (\S+)`).FindStringSubmatch(string(df))[1] // the harness images' FROM
	if exec.Command("docker", "image", "inspect", base).Run() != nil {
		if out, err := exec.Command("docker", "pull", base).CombinedOutput(); err != nil {
			t.Fatalf("the harness images are built but their base %s isn't present and doesn't pull: %v %s", base, err, out)
		}
	}
	// /usr/local/lib holds what the Dockerfiles copy (node-env-proxy.cjs); the harnesses' own
	// node_modules are their vendors' (an XML "sax" parser among them).
	script := `test ! -e /etc/sax || echo /etc/sax
dirs="/etc /opt /usr/local/bin /usr/local/sbin /usr/local/share /usr/local/libexec /usr/local/lib /home /work"
{ grep -rliF --exclude-dir=node_modules standardax $dirs; grep -rliIwF --exclude-dir=node_modules sax $dirs; } 2>/dev/null
find / -xdev \( -path /proc -o -path /sys -o -path '/usr/lib/python3*' \) -prune -o \( -iname '*sax*' -o -iname '*standardax*' \) -print 2>/dev/null
true`
	baseOut, err := exec.Command("docker", "run", "--rm", "--network", "none", "--entrypoint", "sh", base, "-c", script).Output()
	if err != nil {
		t.Fatalf("baseline: %v", err)
	}
	inBase := map[string]bool{}
	for _, l := range strings.Split(string(baseOut), "\n") {
		inBase[l] = true
	}
	for _, img := range images {
		out, errOut, err := run(t, img, nil, script)
		if err != nil {
			t.Fatalf("%s: %v %s", img, err, errOut)
		}
		var added []string
		for _, l := range strings.Split(out, "\n") {
			if l != "" && !inBase[l] && !cursorBundle(l) {
				added = append(added, l)
			}
		}
		if len(added) > 0 {
			t.Errorf("%s names sax:\n%s", img, strings.Join(added, "\n"))
		}
	}
}

// cursorBundle reports whether a file the scan found is Cursor's own release (its package under
// /opt/cursor-agent, as Cursor ships it), found by its contents, not its name: its minified
// bundle carries base64 data in which "sax" stands between a "/" and a "+". A path that names
// sax itself is still reported.
func cursorBundle(path string) bool {
	return strings.HasPrefix(path, "/opt/cursor-agent/") && !strings.Contains(strings.ToLower(path), "sax")
}

// The entrypoint runs nothing but the container's command: no background job waits for the
// proxy's CA (the sandbox adds it to the agent's NSS database itself), so an offline container has
// no process beside its command, and certutil is there for the sandbox to use.
func TestEntrypointLeavesNoProcess(t *testing.T) {
	for i, img := range harnessImages(t) {
		name := fmt.Sprintf("images-test-entry-%d-%d", os.Getpid(), i)
		if out, err := exec.Command("docker", "run", "-d", "--name", name, "--init", "--user", "agent", "--network", "none", img, "sleep", "infinity").CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", img, err, out)
		}
		t.Cleanup(func() { exec.Command("docker", "rm", "-f", name).Run() })
		time.Sleep(500 * time.Millisecond)
		ps, _ := exec.Command("docker", "exec", name, "ps", "-eo", "stat=,args=").CombinedOutput()
		for _, l := range strings.Split(strings.TrimSpace(string(ps)), "\n") {
			f := strings.Fields(l)
			if len(f) < 2 || strings.HasPrefix(f[1], "ps") {
				continue
			}
			if strings.HasPrefix(f[0], "Z") || !(strings.Contains(l, "docker-init") || strings.Contains(l, "sleep infinity")) {
				t.Errorf("%s: a process beside the command: %s", img, l)
			}
		}
		if out, err := exec.Command("docker", "exec", name, "sh", "-c", "command -v certutil").CombinedOutput(); err != nil {
			t.Errorf("%s: no certutil: %v %s", img, err, out)
		}
	}
}

// Nothing the build left in /tmp is closed to the agent (OpenCode's /tmp/opencode, its scratch
// folder, was root's once `opencode --version` ran at build time). Node's compile cache, made by
// every image's build, is the one exception: Node only skips it.
func TestTmpIsTheAgents(t *testing.T) {
	for _, img := range harnessImages(t) {
		out, errOut, err := run(t, img, nil, `find /tmp -mindepth 1 -maxdepth 1 ! -writable ! -name node-compile-cache`)
		if err != nil || strings.TrimSpace(out) != "" {
			t.Errorf("%s: %v\n%s%s", img, err, out, errOut)
		}
	}
}
