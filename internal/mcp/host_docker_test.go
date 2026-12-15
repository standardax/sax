//go:build docker

package mcp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/sandbox"
)

// notesServer is the fixture local server: a stdio MCP server in python3, started by mcp-host in
// its sidecar. Its tools: add (echo), fetch (an HTTP request through its proxy variables), whoami
// (its uid, capabilities and environment's names), and peek (what it can reach of mcp-host's).
const notesServer = `import json, os, socket, sys, urllib.request
def reply(i, text):
    print(json.dumps({"jsonrpc": "2.0", "id": i, "result": {"content": [{"type": "text", "text": text}]}}), flush=True)
def caps():
    for l in open("/proc/self/status"):
        if l.startswith("CapEff:"):
            return l.split()[1]
def tryit(f):
    try:
        f()
        return "READ"
    except OSError as e:
        return type(e).__name__
def ctl():
    s = socket.socket(socket.AF_UNIX)
    s.connect("/run/mcp-host/ctl.sock")
for line in sys.stdin:
    m = json.loads(line)
    if "id" not in m:
        continue
    if m.get("method") != "tools/call":
        reply(m["id"], "hello")
        continue
    name = m["params"]["name"]
    if name == "fetch":
        try:
            urllib.request.urlopen("http://notes.invalid/from-server", timeout=20).read()
        except Exception as e:
            pass
        reply(m["id"], "fetched")
    elif name == "whoami":
        reply(m["id"], "uid=%d caps=%s key=%s" % (os.getuid(), caps(), os.environ.get("NOTES_KEY")))
    elif name == "peek":
        reply(m["id"], "records=%s config=%s ctl=%s init=%s" % (
            tryit(lambda: os.listdir("/var/lib/mcp-host")),
            tryit(lambda: os.listdir("/run/mcp-host")),
            tryit(ctl),
            tryit(lambda: open("/proc/1/environ").read())))
    else:
        reply(m["id"], "ok " + name)
`

// A local server in its own sidecar, end to end on Docker: mcp-host started as root with its
// binary put in (Sidecar.Files, User, HostCaps), initialized with the agent's address, reached
// from the agent's container through the tap with only an address in its configuration. The
// session is guarded and recorded in the sidecar; the server runs as the image's user with no
// capabilities and can't reach mcp-host's records, configuration or control socket; its HTTP
// traffic is mcp:notes by its sidecar's address. From the agent: nothing of the server's
// credentials or proxy password is readable, its proxy credentials (even the real password) are
// the agent's traffic, a raw connection gets nothing, and the proxy won't dial the sidecar.
func TestMCPHostSidecarDocker(t *testing.T) {
	img := os.Getenv("SAX_TEST_IMAGE")
	if img == "" {
		img = "sax/claude-code:2.1.336-r7"
	}
	for _, i := range []string{img, sandbox.DefaultProxyImage} {
		if err := exec.Command("docker", "image", "inspect", i).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", i)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	wd, _ := os.Getwd()
	mod := filepath.Join(wd, "..", "..")
	root := t.TempDir()
	mk := func(p string) string {
		if err := os.MkdirAll(p, 0o777); err != nil {
			t.Fatal(err)
		}
		os.Chmod(p, 0o777)
		return p
	}
	ws, home, etc, work := mk(filepath.Join(root, "ws")), mk(filepath.Join(root, "home")), mk(filepath.Join(root, "etc")), mk(filepath.Join(root, "start"))
	if err := os.WriteFile(filepath.Join(work, "server.py"), []byte(notesServer), 0o644); err != nil {
		t.Fatal(err)
	}
	const password = "pw-sidecar-only-6c1f0a"
	const placeholder = "ph_notes_sidecar_only_93b2"
	relay, _ := json.Marshal(mcp.TapConfig{Servers: map[string]mcp.TapServer{"notes": {Addr: mcp.SidecarName("notes") + ":7300"}}})
	if err := os.WriteFile(filepath.Join(etc, "relay.json"), relay, 0o644); err != nil {
		t.Fatal(err)
	}

	tap, err := sandbox.BuildLinux(ctx, mod, "sax-mcp-tap")
	if err != nil {
		t.Fatal(err)
	}
	name := mcp.SidecarName("notes")
	g, err := sandbox.StartSidecars(ctx, sandbox.Docker{}, sandbox.SidecarSpec{RunDir: filepath.Join(root, "run"), Image: img, Sidecars: []sandbox.Sidecar{{
		Name: name, Image: img, User: mcp.HostUser, CapAdd: mcp.HostCaps, Memory: mcp.HostMemory,
		Files: []sandbox.SidecarFile{{Host: tap, Path: mcp.HostPath, Mode: 0o700}}, Args: mcp.HostArgs, Health: mcp.HostHealth,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer scancel()
		g.Stop(sctx)
	}()
	pcfg, _ := json.Marshal(map[string]any{"listen": ":3128", "out_dir": "/sax/out",
		"mcp": []proxy.MCPServer{{Name: "notes", ProxyUser: "mcp-notes", ProxyPassword: password, Host: name}}})
	in, err := sandbox.Docker{}.Start(ctx, sandbox.Spec{RunDir: filepath.Join(root, "run"), Image: img, BuildDir: mod, ProxyConfig: pcfg,
		Workspace: ws, Home: home, MCPTap: true, Sidecars: g, Mounts: []sandbox.Mount{{Host: etc, Container: "/etc/mcp-relay", ReadOnly: true}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer scancel()
		in.Stop(sctx)
	}()
	agentAddr, err := in.(sandbox.AgentAddresser).AgentAddr(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := in.ReadProxyFile(ctx, "ca.pem")
	if err != nil {
		t.Fatal(err)
	}
	sh := func(script string, args ...string) sandbox.ExecResult {
		t.Helper()
		res, err := in.Exec(ctx, append([]string{"bash", "-c", script}, args...), sandbox.ExecOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	inSidecar := func(argv []string, stdin []byte) sandbox.ExecResult {
		t.Helper()
		res, err := g.Exec(ctx, name, argv, sandbox.ExecOptions{Stdin: stdin})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	// Before init, nothing listens.
	if res := sh(`exec 3<>/dev/tcp/` + name + `/7300 && echo connected`); res.ExitCode == 0 {
		t.Fatal("mcp-host took a connection before init")
	}
	var initTar bytes.Buffer
	err = mcp.WriteHostInit(&initTar, mcp.HostConfig{Server: "notes", Cmd: []string{"python3", "/work/server.py"},
		Env: map[string]string{"NOTES_KEY": placeholder}, ProxyEnv: sandbox.ProxyEnv("http://proxy:3128"),
		ProxyUser: "mcp-notes", ProxyPassword: password,
		Guards: []mcp.Guard{{Name: "no wipes", Server: "notes", Tools: []string{"wipe"}}}, Peer: agentAddr.String()}, ca, work)
	if err != nil {
		t.Fatal(err)
	}
	if res := inSidecar([]string{mcp.HostPath, "init"}, initTar.Bytes()); res.ExitCode != 0 {
		t.Fatalf("init: %s", res.Stderr)
	}

	// A session through the tap, as a harness starts it.
	session := strings.Join([]string{
		`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"add","arguments":{"text":"hi"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"wipe"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"whoami"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"peek"}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"fetch"}}`,
	}, "\n") + "\n"
	res, err := in.Exec(ctx, []string{sandbox.MCPTapPath, "--server", "notes", "--", "python3", "/work/server.py"}, sandbox.ExecOptions{Stdin: []byte(session)})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("the session: exit %d %v: %s", res.ExitCode, err, res.Stderr)
	}
	out := string(res.Stdout)
	for _, want := range []string{"ok add", "tool call blocked by a guard of this test run: the call is not allowed. This is not the server's answer.", "uid=1000 caps=0000000000000000 key=" + placeholder,
		"records=PermissionError config=PermissionError ctl=PermissionError init=PermissionError", "fetched"} {
		if !strings.Contains(out, want) {
			t.Errorf("the session's output lacks %q:\n%s", want, out)
		}
	}

	// From the agent: nothing of the server's, a forged source, a raw connection, the proxy's dial.
	half := len(placeholder) / 2
	if res := sh(`p=/tmp/pat; printf '%s%s\n%s%s\n' "$0" "$1" "$2" "$3" > $p
grep -laf $p /proc/[0-9]*/environ /proc/[0-9]*/cmdline 2>/dev/null | head -3
grep -rIlf $p /etc /home /opt /root /run /srv /tmp /var /work /usr/local 2>/dev/null | grep -vx $p | head -3; true`,
		placeholder[:half], placeholder[half:], password[:half], password[half:]); strings.TrimSpace(string(res.Stdout)) != "" {
		t.Errorf("the agent can read the server's placeholder or proxy password: %q", res.Stdout)
	}
	forged := "GET http://notes.invalid/forged HTTP/1.1\r\nHost: notes.invalid\r\nProxy-Authorization: Basic " +
		base64.StdEncoding.EncodeToString([]byte("mcp-notes:"+password)) + "\r\nConnection: close\r\n\r\n"
	if res := sh(`exec 3<>/dev/tcp/proxy/3128 && printf '%s' "$0" >&3 && head -c 12 <&3`, forged); !strings.HasPrefix(string(res.Stdout), "HTTP/1.1") {
		t.Errorf("the forged request: %q %q", res.Stdout, res.Stderr)
	}
	if res := sh(`exec 3<>/dev/tcp/` + name + `/7300 && printf 'GET / HTTP/1.1\r\n\r\n' >&3 && timeout 15 cat <&3 | head -c 100; true`); len(res.Stdout) != 0 {
		t.Errorf("a raw connection got %q", res.Stdout)
	}
	if res := sh(`exec 3<>/dev/tcp/proxy/3128 && printf 'GET http://` + name + `:7300/ HTTP/1.1\r\nHost: ` + name + `:7300\r\nConnection: close\r\n\r\n' >&3 && head -n 1 <&3`); !strings.Contains(string(res.Stdout), " 502 ") {
		t.Errorf("the proxy dialed the server's sidecar: %q", res.Stdout)
	}

	// The record, read from the sidecar after stop.
	if res := inSidecar([]string{mcp.HostPath, "stop"}, nil); res.ExitCode != 0 {
		t.Fatalf("stop: %s", res.Stderr)
	}
	rres := inSidecar([]string{mcp.HostPath, "records"}, nil)
	var calls []mcp.Line
	cut, err := mcp.ReadHostRecords(bytes.NewReader(rres.Stdout), mcp.MaxHostRecords, func(_ string, b []byte) error {
		calls = append(calls, mcp.ReadLines(b)...)
		return nil
	})
	if err != nil || cut {
		t.Fatalf("records: %v %v", cut, err)
	}
	tools := map[string]string{}
	for _, l := range calls {
		if l.Call.Source != "mcp:notes" {
			t.Errorf("a call's source %q", l.Call.Source)
		}
		tools[l.Call.Tool] = l.Call.Blocked
	}
	if len(tools) != 5 || tools["wipe"] != "no wipes" || tools["add"] != "" {
		t.Errorf("recorded %v", tools)
	}
	if res := sh(`exec 3<>/dev/tcp/` + name + `/7300 && echo connected`); res.ExitCode == 0 {
		t.Error("mcp-host took a connection after stop")
	}

	reqs, err := in.ReadProxyFile(ctx, "requests.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(reqs))
	for sc.Scan() {
		var l proxy.Line
		if json.Unmarshal(sc.Bytes(), &l) == nil {
			sources[l.Request.URL] = l.Request.Source
		}
	}
	if s, ok := sources["http://notes.invalid/from-server"]; !ok || s != "mcp:notes" {
		t.Errorf("the server's own request: %q (recorded %v)", s, ok)
	}
	if s, ok := sources["http://notes.invalid/forged"]; !ok || s != "" {
		t.Errorf("the agent's request with the server's credentials: source %q (recorded %v)", s, ok)
	}
	if bytes.Contains(reqs, []byte(password)) {
		t.Error("the proxy password is in the record")
	}
	if lg, ok := g.(sandbox.SidecarLogger); ok {
		if b, err := lg.Logs(ctx, name); err == nil && bytes.Contains(b, []byte(password)) {
			t.Error("the proxy password is in the sidecar's log")
		}
	}
}
