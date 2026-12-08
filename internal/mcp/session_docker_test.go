//go:build docker

package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/sandbox"
)

// slowServer never answers initialize (a slow npx install), ignores SIGTERM, and leaves a setsid
// child holding its stdout, outside its process group.
const slowServer = `import os, signal, sys, time
signal.signal(signal.SIGTERM, signal.SIG_IGN)
if os.fork() == 0:
    os.setsid()
    time.sleep(600)
    sys.exit(0)
time.sleep(600)
`

// In the real sidecar (mcp-host as root, the server as the agent's user): a client that gives up
// on a server still starting (its relay killed, as a harness's connect timeout does) leaves a
// session whose server ignores SIGTERM and whose setsid child holds its stdout. mcp-host stop
// still ends it (KILL reaches the server's user), and its record, read as collect reads it, is
// whole: no started line, no call, ended client_closed about when the client went.
func TestMCPSidecarClientGaveUpDocker(t *testing.T) { sidecarGaveUp(t, slowServer) }

// The same with a plain slow server (no signal handling, no child): it only never answers.
func TestMCPSidecarSlowServerDocker(t *testing.T) {
	sidecarGaveUp(t, "import time\ntime.sleep(600)\n")
}

func sidecarGaveUp(t *testing.T, script string) {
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
		os.MkdirAll(p, 0o777)
		os.Chmod(p, 0o777)
		return p
	}
	ws, home, etc, work := mk(filepath.Join(root, "ws")), mk(filepath.Join(root, "home")), mk(filepath.Join(root, "etc")), mk(filepath.Join(root, "start"))
	t.Logf("server:\n%s", script)
	os.WriteFile(filepath.Join(work, "server.py"), []byte(script), 0o644)
	relay, _ := json.Marshal(mcp.TapConfig{Servers: map[string]mcp.TapServer{"slow": {Addr: mcp.SidecarName("slow") + ":7300"}}})
	os.WriteFile(filepath.Join(etc, "relay.json"), relay, 0o644)
	tap, err := sandbox.BuildLinux(ctx, mod, "sax-mcp-tap")
	if err != nil {
		t.Fatal(err)
	}
	name := mcp.SidecarName("slow")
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
	pcfg, _ := json.Marshal(map[string]any{"listen": ":3128", "out_dir": "/sax/out"})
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
	inSidecar := func(argv []string, stdin []byte) sandbox.ExecResult {
		t.Helper()
		res, err := g.Exec(ctx, name, argv, sandbox.ExecOptions{Stdin: stdin})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	var initTar bytes.Buffer
	if err := mcp.WriteHostInit(&initTar, mcp.HostConfig{Server: "slow", Cmd: []string{"python3", "/work/server.py"},
		ProxyEnv: sandbox.ProxyEnv("http://proxy:3128"), Peer: agentAddr.String()}, ca, work); err != nil {
		t.Fatal(err)
	}
	if res := inSidecar([]string{mcp.HostPath, "init"}, initTar.Bytes()); res.ExitCode != 0 {
		t.Fatalf("init: %s", res.Stderr)
	}
	// The harness's connect timeout: its relay is killed 3s into a startup that never answers.
	res, err := in.Exec(ctx, []string{"bash", "-c", `(printf '%s\n' '{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}'; sleep 30) | timeout -s KILL 3 ` +
		sandbox.MCPTapPath + ` --server slow -- python3 /work/server.py; echo "relay exit $?"`}, sandbox.ExecOptions{})
	t.Logf("relay: %s %s %v", res.Stdout, res.Stderr, err)
	time.Sleep(2 * time.Second)
	if sres := inSidecar([]string{mcp.HostPath, "stop"}, nil); sres.ExitCode != 0 {
		t.Fatalf("stop: exit %d: %s", sres.ExitCode, sres.Stderr)
	}
	rres := inSidecar([]string{mcp.HostPath, "records"}, nil)
	var sessions []mcp.Session
	if _, err := mcp.ReadHostRecords(bytes.NewReader(rres.Stdout), mcp.MaxHostRecords, func(fname string, b []byte) error {
		s, perr := mcp.ParseSession(b, true, true)
		if perr != nil {
			t.Errorf("%s: %v\n%s", fname, perr, b)
		}
		sessions = append(sessions, s)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].End == nil {
		t.Fatalf("sessions: %+v", sessions)
	}
	s := sessions[0]
	if s.Started != "" || len(s.Calls) != 0 || s.End.How != mcp.EndClientClosed || s.End.HostFault() || !s.End.Asked {
		t.Errorf("session: started %q, %d calls, end %+v", s.Started, len(s.Calls), s.End)
	}
	if d := s.End.Canceled.Sub(s.End.Began); d < time.Second || d > 20*time.Second {
		t.Errorf("the client went %s after the session began, want about 3s", d)
	}
}
