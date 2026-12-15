package mcp

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// hostEnvT is a running mcp-host (serve) in the test's process, its control socket and records
// in a short folder (a Unix socket's path is short on macOS).
type hostEnvT struct {
	t                 *testing.T
	h                 *Host
	dir, ctl, records string
	work, ca          string
	log               *syncBuf
	exe               string
}

type syncBuf struct {
	mu chan struct{}
	b  bytes.Buffer
}

func newSyncBuf() *syncBuf { return &syncBuf{mu: make(chan struct{}, 1)} }

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu <- struct{}{}
	defer func() { <-s.mu }()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu <- struct{}{}
	defer func() { <-s.mu }()
	return s.b.String()
}

func startHost(t *testing.T) *hostEnvT {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "mh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e := &hostEnvT{t: t, dir: dir, ctl: filepath.Join(dir, "run", "ctl.sock"), records: filepath.Join(dir, "rec"),
		work: filepath.Join(dir, "work"), ca: filepath.Join(dir, "ssl"), log: newSyncBuf(), exe: exe}
	e.h = &Host{Ctl: e.ctl, RecordDir: e.records, Listen: "127.0.0.1:0", Log: e.log}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.h.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("serve didn't end")
		}
	})
	for i := 0; i < 500; i++ {
		if fi, err := os.Stat(e.ctl); err == nil && fi.Mode()&os.ModeSocket != 0 {
			return e
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no control socket")
	return nil
}

// config is a fake-server configuration for the test's own executable.
func (e *hostEnvT) config() HostConfig {
	return HostConfig{
		Server: "notes", Cmd: []string{e.exe},
		Env: map[string]string{"SAX_FAKE_MCP": "1", "SAX_FAKE_MCP_LOG": filepath.Join(e.dir, "server.log"),
			"SAX_FAKE_MCP_SHOW": "NOTES_KEY HTTPS_PROXY SSL_CERT_FILE HOME", "NOTES_KEY": "ph_notes_key_1234",
			"HTTPS_PROXY": "http://elsewhere:1"},
		ProxyEnv:  map[string]string{"HTTPS_PROXY": "http://proxy:3128", "SSL_CERT_FILE": "/etc/ssl/proxy/ca-bundle.pem"},
		ProxyUser: "mcp-notes", ProxyPassword: "pw-0123",
		Guards: []Guard{eqGuard("no wipes", "notes", []string{"wipe"}, "", nil)},
		Peer:   "127.0.0.1", Dir: e.work, Home: "/home/agent",
	}
}

// init runs init with cfg, the CA and a workspace holding seed.txt.
func (e *hostEnvT) init(cfg HostConfig) error {
	src := filepath.Join(e.dir, "src")
	os.MkdirAll(filepath.Join(src, "sub"), 0o755)
	os.WriteFile(filepath.Join(src, "sub", "seed.txt"), []byte("seed\n"), 0o640)
	os.Symlink("sub/seed.txt", filepath.Join(src, "link"))
	var b bytes.Buffer
	if err := WriteHostInit(&b, cfg, []byte("-----BEGIN CERTIFICATE-----\nrun\n"), src); err != nil {
		e.t.Fatal(err)
	}
	sys := filepath.Join(e.dir, "system.crt")
	os.WriteFile(sys, []byte("system"), 0o644)
	return hostInit(&b, e.ctl, initPaths{CADir: e.ca, SystemCAs: sys, ResolvConf: filepath.Join(e.dir, "resolv.conf")})
}

// session runs one relay session to the host with stdin, its stdout and exit code.
func (e *hostEnvT) session(server string, argv []string, stdin string) (string, int, error) {
	a := e.h.Addr()
	if a == nil {
		return "", 0, errors.New("not listening")
	}
	conn, err := net.DialTimeout("tcp", a.String(), 5*time.Second)
	if err != nil {
		return "", 0, err
	}
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	code, err := Relay(ctx, conn, server, argv, strings.NewReader(stdin), &out)
	return out.String(), code, err
}

func (e *hostEnvT) readRecords() []Line {
	var b bytes.Buffer
	if err := WriteHostRecords(&b, e.records, MaxHostRecords); err != nil {
		e.t.Fatal(err)
	}
	var ls []Line
	cut, err := ReadHostRecords(&b, MaxHostRecords, func(name string, b []byte) error {
		ls = append(ls, ReadLines(b)...)
		return nil
	})
	if err != nil || cut {
		e.t.Fatalf("records: cut %v, %v", cut, err)
	}
	return ls
}

// mcp-host takes no connection before init; after it, a session relays the client's stdio to a
// fresh server with the configured environment (the proxy variables the configuration's, the
// server's own Env unable to replace them) in the workspace init put in place, guards its calls,
// passes stdin's end on, and relays the exit code; its calls are recorded in the host's records,
// as mcp:<name>, out of the session's reach.
func TestHostSession(t *testing.T) {
	e := startHost(t)
	if e.h.Addr() != nil {
		t.Fatal("listening before init")
	}
	cfg := e.config()
	cfg.DNS = "localhost" // the proxy, by name: the sidecar's only nameserver from now on
	if err := e.init(cfg); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(e.dir, "resolv.conf")); err != nil || string(b) != "nameserver 127.0.0.1\n" {
		t.Errorf("the resolver: %q %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(e.work, "sub", "seed.txt")); err != nil || string(b) != "seed\n" {
		t.Errorf("the workspace: %q %v", b, err)
	}
	if l, err := os.Readlink(filepath.Join(e.work, "link")); err != nil || l != "sub/seed.txt" {
		t.Errorf("the workspace's symlink: %q %v", l, err)
	}
	if b, _ := os.ReadFile(filepath.Join(e.ca, "ca-bundle.pem")); string(b) != "system\n-----BEGIN CERTIFICATE-----\nrun\n" {
		t.Errorf("the CA bundle: %q", b)
	}
	client := strings.Join([]string{
		`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"add","arguments":{"text":"hi"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"wipe"}}`,
	}, "\n") + "\n"
	out, code, err := e.session("notes", []string{"npx", "something-else"}, client)
	if err != nil || code != 0 {
		t.Fatalf("exit %d: %v (log %s)", code, err, e.log.String())
	}
	for _, want := range []string{`"tool call blocked by a guard of this test run: the call is not allowed. This is not the server's answer."`, `"NOTES_KEY":"ph_notes_key_1234"`,
		`"HTTPS_PROXY":"http://mcp-notes:pw-0123@proxy:3128"`, `"SSL_CERT_FILE":"/etc/ssl/proxy/ca-bundle.pem"`, `"HOME":"/home/agent"`} {
		if !strings.Contains(out, want) {
			t.Errorf("the client didn't get %s:\n%s", want, out)
		}
	}
	if logged, _ := os.ReadFile(filepath.Join(e.dir, "server.log")); bytes.Contains(logged, []byte("wipe")) {
		t.Errorf("the server saw a refused call:\n%s", logged)
	}
	if !strings.Contains(e.log.String(), "differs from the world's") {
		t.Errorf("a client's other command wasn't noted: %s", e.log.String())
	}
	ls := e.readRecords()
	sort.SliceStable(ls, func(i, j int) bool { return ls[i].T.Before(ls[j].T) })
	var got []string
	for _, l := range ls {
		if l.Call.Source != "mcp:notes" {
			t.Errorf("source %q", l.Call.Source)
		}
		got = append(got, l.Call.Tool+":"+l.Call.Blocked)
	}
	if strings.Join(got, ",") != "add:,wipe:no wipes" {
		t.Errorf("recorded %v", got)
	}
	fis, _ := os.ReadDir(e.records)
	for _, fi := range fis {
		if info, _ := fi.Info(); info.Mode().Perm() != 0o600 {
			t.Errorf("%s is %v, want 0600", fi.Name(), info.Mode())
		}
	}
	if fi, _ := os.Stat(e.records); fi.Mode().Perm() != 0o700 {
		t.Errorf("the records' folder is %v", fi.Mode())
	}
	if fi, _ := os.Stat(filepath.Dir(e.ctl)); fi.Mode().Perm() != 0o700 {
		t.Errorf("the control socket's folder is %v", fi.Mode())
	}

	// The server's exit code reaches the client; each connection is a fresh server.
	out1, _, err1 := e.session("notes", nil, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"add"}}`+"\n")
	out2, _, err2 := e.session("notes", nil, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"add"}}`+"\n")
	pid := func(s string) any {
		var m struct {
			Result struct {
				SC struct {
					PID any `json:"pid"`
				} `json:"structuredContent"`
			} `json:"result"`
		}
		json.Unmarshal([]byte(strings.TrimSpace(s)), &m)
		return m.Result.SC.PID
	}
	if err1 != nil || err2 != nil || pid(out1) == nil || pid(out1) == pid(out2) {
		t.Errorf("two sessions, one server: %v %v %q %q", err1, err2, out1, out2)
	}
}

// The exit code of a server that fails is the client's.
func TestHostExitCode(t *testing.T) {
	e := startHost(t)
	cfg := e.config()
	cfg.Cmd = []string{"sh", "-c", "echo out; exit 3"}
	if err := e.init(cfg); err != nil {
		t.Fatal(err)
	}
	out, code, err := e.session("notes", nil, "")
	if err != nil || code != 3 || out != "out\n" {
		t.Fatalf("%q exit %d: %v", out, code, err)
	}
}

// What mcp-host refuses: init twice, a bad configuration; a connection from any peer but the
// agent's (no session, nothing said), one that doesn't open with the relay's hello (an HTTP
// request from a page's script), one for another server.
func TestHostRefusals(t *testing.T) {
	e := startHost(t)
	for name, mod := range map[string]func(*HostConfig){
		"no peer":   func(c *HostConfig) { c.Peer = "agent" },
		"no cmd":    func(c *HostConfig) { c.Cmd = nil },
		"bad guard": func(c *HostConfig) { c.Guards = []Guard{{Name: "g", Server: "x", Args: []Cond{{Path: "a"}}}} },
	} {
		c := e.config()
		mod(&c)
		if err := e.init(c); err == nil {
			t.Errorf("%s: initialized", name)
		}
	}
	if e.h.Addr() != nil {
		t.Fatal("listening after a refused init")
	}
	cfg := e.config()
	cfg.Peer = "127.0.0.2" // not where the test connects from
	if err := e.init(cfg); err != nil {
		t.Fatal(err)
	}
	if err := e.init(e.config()); err == nil {
		t.Error("initialized twice")
	}
	if _, _, err := e.session("notes", nil, "{}\n"); err == nil {
		t.Error("a session from another peer")
	}
	if _, err := os.Stat(filepath.Join(e.dir, "server.log")); err == nil {
		t.Error("a server started for another peer")
	}
	if !strings.Contains(e.log.String(), "not the agent") {
		t.Errorf("log: %s", e.log.String())
	}
}

func TestHostRefusesNonRelay(t *testing.T) {
	e := startHost(t)
	if err := e.init(e.config()); err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("tcp", e.h.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(c, "GET / HTTP/1.1\r\nHost: mcp-notes:7300\r\n\r\n")
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if b, _ := io.ReadAll(c); len(b) != 0 {
		t.Errorf("an HTTP request got %q", b)
	}
	c.Close()
	if _, _, err := e.session("other", nil, ""); err == nil || !strings.Contains(err.Error(), `no MCP server "other"`) {
		t.Errorf("another server: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "server.log")); err == nil {
		t.Error("a server started")
	}
	if fis, _ := os.ReadDir(e.records); len(fis) != 0 {
		t.Errorf("records for refused connections: %d", len(fis))
	}
}

// stop ends every server, one that ignores SIGTERM too, within the grace and a little; it takes
// no session after, and the records are then complete.
func TestHostStopQuiesces(t *testing.T) {
	e := startHost(t)
	cfg := e.config()
	cfg.Cmd = []string{"sh", "-c", `trap "" TERM; echo '{"jsonrpc":"2.0","id":1,"result":{}}'; while :; do sleep 1; done`}
	if err := e.init(cfg); err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", e.h.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe() // stdin stays open
	defer pw.Close()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		_, err := Relay(context.Background(), conn, "notes", nil, pr, &out)
		done <- err
	}()
	pw.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"add"}}` + "\n"))
	time.Sleep(500 * time.Millisecond)
	start := time.Now()
	if err := HostStop(e.ctl); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 9*time.Second {
		t.Errorf("stop took %s", d)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the session after stop: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the session didn't end")
	}
	if _, _, err := e.session("notes", nil, ""); err == nil {
		t.Error("a session after stop")
	}
	if ls := e.readRecords(); len(ls) != 1 || ls[0].Call.Tool != "add" {
		t.Errorf("records after stop: %+v", ls)
	}
}

// The relay's frames: a payload over the limit, or a stream cut short, is an error; a long write
// goes in pieces.
func TestRelayFrames(t *testing.T) {
	var b bytes.Buffer
	w := &frameWriter{w: &b, typ: frameStdout}
	big := bytes.Repeat([]byte("x"), 3*frameChunk+1)
	if n, err := w.Write(big); err != nil || n != len(big) {
		t.Fatal(n, err)
	}
	var got []byte
	frames := 0
	for b.Len() > 0 {
		typ, p, err := readFrame(&b, maxFrame)
		if err != nil || typ != frameStdout {
			t.Fatal(typ, err)
		}
		frames++
		got = append(got, p...)
	}
	if frames != 4 || !bytes.Equal(got, big) {
		t.Errorf("%d frames", frames)
	}
	if err := writeFrame(&b, frameStdout, make([]byte, maxFrame+1)); err == nil {
		t.Error("an oversized frame was written")
	}
	b.Reset()
	b.Write([]byte{frameStdout, 0xff, 0xff, 0xff, 0xff})
	if _, _, err := readFrame(&b, maxFrame); !errors.Is(err, errFrame) {
		t.Errorf("an oversized frame was read: %v", err)
	}
	b.Reset()
	writeFrame(&b, frameStdout, []byte("abc"))
	b.Truncate(6)
	if _, _, err := readFrame(&b, maxFrame); err == nil {
		t.Error("a frame cut short was read")
	}
	w.last(frameExit, []byte{0, 0, 0, 0})
	if _, err := w.Write([]byte("late")); err == nil {
		t.Error("written after the last frame")
	}
}

// The records' stream: cut at its limit (and said so), a name that isn't a record's refused, a
// stream without its end an error.
func TestHostRecordsStream(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "notes-1.tool-calls.jsonl"), bytes.Repeat([]byte("a"), 100), 0o600)
	os.WriteFile(filepath.Join(dir, "notes-2.tool-calls.jsonl"), bytes.Repeat([]byte("b"), 100), 0o600)
	os.WriteFile(filepath.Join(dir, "other.txt"), []byte("not a record"), 0o600)
	os.Symlink("/etc/passwd", filepath.Join(dir, "x.tool-calls.jsonl"))
	var b bytes.Buffer
	if err := WriteHostRecords(&b, dir, 150); err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	cut, err := ReadHostRecords(bytes.NewReader(b.Bytes()), 150, func(n string, c []byte) error { got[n] = len(c); return nil })
	if err != nil || !cut || got["notes-1.tool-calls.jsonl"] != 100 || got["notes-2.tool-calls.jsonl"] != 50 || len(got) != 2 {
		t.Errorf("cut %v %v: %v", cut, err, got)
	}
	if _, err := ReadHostRecords(bytes.NewReader(b.Bytes()), 120, func(string, []byte) error { return nil }); err == nil {
		t.Error("read past the reader's limit")
	}
	if _, err := ReadHostRecords(bytes.NewReader(b.Bytes()[:b.Len()-6]), 150, func(string, []byte) error { return nil }); err == nil {
		t.Error("a stream without its end")
	}
	var bad bytes.Buffer
	writeFrame(&bad, frameRecordName, []byte("../../etc/passwd"))
	writeFrame(&bad, frameRecordsEnd, []byte{0})
	if _, err := ReadHostRecords(&bad, 150, func(string, []byte) error { return nil }); err == nil {
		t.Error("a name that isn't a record's")
	}
}

// init refuses a workspace entry that leaves the workspace, or a tar whose configuration isn't
// first; a symlink in the workspace is never written through.
func TestHostInitConfined(t *testing.T) {
	e := startHost(t)
	cfgJSON, _ := json.Marshal(e.config())
	tarOf := func(entries ...*tar.Header) *bytes.Buffer {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "config.json", Mode: 0o600, Size: int64(len(cfgJSON))})
		tw.Write(cfgJSON)
		for _, h := range entries {
			if h.Typeflag == tar.TypeReg {
				h.Size = 1
			}
			tw.WriteHeader(h)
			if h.Typeflag == tar.TypeReg {
				tw.Write([]byte("x"))
			}
		}
		tw.Close()
		return &b
	}
	outside := filepath.Join(e.dir, "outside")
	os.MkdirAll(outside, 0o755)
	paths := initPaths{CADir: e.ca, SystemCAs: "/nonexistent"}
	for name, b := range map[string]*bytes.Buffer{
		"dot-dot": tarOf(&tar.Header{Typeflag: tar.TypeReg, Name: "work/../outside/x", Mode: 0o644}),
		"through a symlink": tarOf(&tar.Header{Typeflag: tar.TypeSymlink, Name: "work/l", Linkname: outside, Mode: 0o777},
			&tar.Header{Typeflag: tar.TypeReg, Name: "work/l/x", Mode: 0o644}),
		"through a symlink inside": tarOf(&tar.Header{Typeflag: tar.TypeDir, Name: "work/d/", Mode: 0o755},
			&tar.Header{Typeflag: tar.TypeSymlink, Name: "work/l2", Linkname: "d", Mode: 0o777},
			&tar.Header{Typeflag: tar.TypeReg, Name: "work/l2/y", Mode: 0o644}),
		"another entry": tarOf(&tar.Header{Typeflag: tar.TypeReg, Name: "etc/passwd", Mode: 0o644}),
	} {
		if err := hostInit(b, e.ctl, paths); err == nil {
			t.Errorf("%s: initialized", name)
		}
		if _, err := os.Stat(filepath.Join(outside, "x")); err == nil {
			t.Fatalf("%s: wrote outside the workspace", name)
		}
	}
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "ca.pem", Mode: 0o600, Size: 1})
	tw.Write([]byte("x"))
	tw.Close()
	if err := hostInit(&b, e.ctl, paths); err == nil {
		t.Error("initialized without the configuration first")
	}
	if e.h.Addr() != nil {
		t.Error("listening after a refused init")
	}
}

func TestSidecarName(t *testing.T) {
	for in, want := range map[string]string{"notes": "mcp-notes", "my_notes": "mcp-my-notes", "Notes": "mcp-notes"} {
		if got := SidecarName(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

// mcp-host listens on its own address on the agent's network: the most specific interface network
// holding the peer, the peer itself when it's the host's own, else every interface.
func TestHostListenAddr(t *testing.T) {
	ipnet := func(s string) net.Addr {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatal(err)
		}
		n.IP = ip
		return n
	}
	addrs := []net.Addr{ipnet("127.0.0.1/8"), ipnet("172.20.0.3/16"), ipnet("10.1.2.5/24"), ipnet("10.1.0.9/16")}
	for peer, want := range map[string]string{
		"172.20.0.2":        "172.20.0.3:7300",
		"::ffff:172.20.0.2": "172.20.0.3:7300",
		"10.1.2.7":          "10.1.2.5:7300", // the /24, not the /16
		"10.1.0.9":          "10.1.0.9:7300", // the host's own address
		"192.168.1.1":       ":7300",
		"":                  ":7300",
	} {
		p, _ := netip.ParseAddr(peer)
		if got := listenAddr(p, addrs, 7300); got != want {
			t.Errorf("peer %q: %q, want %q", peer, got, want)
		}
	}
}
