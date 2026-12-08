package mcp

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// mcp-host runs a local MCP server in a sidecar of its own (the agent's harness image, started as
// root): `mcp-host serve` waits on a root-only control socket; `mcp-host init`, which the runner
// execs in the sidecar with the server's configuration, the run's CA and the starting workspace
// on stdin, installs the CA and the workspace, hands the configuration to serve over the socket
// (it never touches the disk), and only then does serve take connections, on HostPort, from the
// agent's address alone. Each connection that opens with the relay's hello gets one fresh server
// process, run as the image's unprivileged user (no capabilities), guarded and recorded (Tap),
// its record in HostRecordDir (root's, 0700), out of the reach of the agent
// and of the server's own user. `mcp-host records` prints the records; `mcp-host stop` ends every
// server (SIGTERM, then SIGKILL after a grace), so nothing it does lands after the record is read.

// Where mcp-host lives and works in its sidecar. Nothing names sax: the sidecar reads as an
// ordinary MCP host.
const (
	// HostPath is where the sidecar's mcp-host binary goes (sandbox.Sidecar.Files): sax-mcp-tap.
	HostPath = "/usr/local/libexec/mcp-host"
	// HostPort is where mcp-host takes the relay's connections, once initialized.
	HostPort = 7300
	// HostCtl is serve's control socket: root's, in a root-only directory.
	HostCtl = "/run/mcp-host/ctl.sock"
	// HostRecordDir holds each session's record, <server>-<n>.tool-calls.jsonl: root's, 0700.
	HostRecordDir = "/var/lib/mcp-host"
	// HostMemory is the sidecar's memory cap.
	HostMemory = 1 << 30
	// HostUser is the sidecar's user: root, which mcp-host drops for every server it starts.
	HostUser = "0"
	// hostMaxSessions caps the sessions running at once; more are refused.
	hostMaxSessions = 32
	// hostGrace is how long stop waits for the servers after SIGTERM, before SIGKILL.
	hostGrace = 2 * time.Second
	// hostLogCap is the most of one session's stderr kept in the sidecar's log.
	hostLogCap = 4 << 20
	// hostHelloTimeout bounds the wait for a connection's hello.
	hostHelloTimeout = 10 * time.Second
	// hostWriteTimeout bounds the write of a session's ready and exit frames.
	hostWriteTimeout = 5 * time.Second
)

// HostArgs are the sidecar's command; HostHealth its health check (serve's control socket is up).
var (
	HostArgs   = []string{HostPath, "serve"}
	HostHealth = []string{"test", "-S", HostCtl}
	// HostCaps are the capabilities the sidecar gets back (of sandbox.SidecarCaps, and KILL, which
	// only a sidecar run as root may get): what root needs to give the workspace to the server's
	// user and switch to it, and to signal the server's processes, which run as another uid, when
	// its session ends or stop ends it. A server, run with a non-zero uid, keeps none of them; the
	// sidecar is its own PID namespace, so KILL reaches only its own processes.
	HostCaps = []string{"CHOWN", "DAC_OVERRIDE", "FOWNER", "SETGID", "SETUID", "KILL"}
)

// SidecarName is a local server's sidecar's name: mcp-<name>, "_" as "-" (a sidecar's name
// allows only lowercase letters, digits and -).
func SidecarName(server string) string {
	return "mcp-" + strings.ReplaceAll(strings.ToLower(server), "_", "-")
}

// HostConfig is one local server's configuration in its sidecar, from the runner through init.
type HostConfig struct {
	// Server is the server's name in the world; Cmd its command.
	Server string   `json:"server"`
	Cmd    []string `json:"cmd"`
	// Env is the server's own environment (World.Env, its credential's placeholders,
	// MCPServer.Env); ProxyEnv the proxy and CA variables (sandbox.ProxyEnv), which Env can't
	// replace (ChildEnv). ProxyUser and ProxyPassword go in the proxy URLs.
	Env           map[string]string `json:"env,omitempty"`
	ProxyEnv      map[string]string `json:"proxy_env,omitempty"`
	ProxyUser     string            `json:"proxy_user,omitempty"`
	ProxyPassword string            `json:"proxy_password,omitempty"`
	Guards        []Guard           `json:"guards,omitempty"`
	// Peer is the agent's address on the run's private network: the only peer mcp-host takes.
	Peer string `json:"peer"`
	// User is the user the server runs as ("": "agent" when mcp-host is root; itself otherwise,
	// for tests). Dir is its working directory (default /work), Home its HOME (/home/agent).
	User string `json:"user,omitempty"`
	Dir  string `json:"dir,omitempty"`
	Home string `json:"home,omitempty"`
	// DNS, if set, is a host whose IPv4 address init makes the sidecar's only nameserver: the
	// proxy's, as the agent's is, so a server whose client ignores the proxy variables still goes
	// through the proxy (its transparent side), attributed to the server by the sidecar's address.
	DNS string `json:"dns,omitempty"`
}

// validate refuses a configuration mcp-host can't run safely: no server or command, a peer that
// isn't an address, a guard that doesn't compile.
func (c *HostConfig) validate() error {
	if c.Server == "" || len(c.Cmd) == 0 {
		return errors.New("no server or command")
	}
	if _, err := netip.ParseAddr(c.Peer); err != nil {
		return fmt.Errorf("peer %q isn't an address", c.Peer)
	}
	for i := range c.Guards {
		if err := c.Guards[i].Validate(); err != nil {
			return err
		}
	}
	return nil
}

// serverUser resolves the user a server runs as: never root.
func serverUser(name string) (uid, gid int, home string, err error) {
	if name == "" {
		if os.Geteuid() == 0 {
			return 0, 0, "", errors.New("the server's user is root")
		}
		return os.Getuid(), os.Getgid(), "", nil
	}
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, "", fmt.Errorf("the server's user: %w", err)
	}
	uid, err = strconv.Atoi(u.Uid)
	if err == nil {
		gid, err = strconv.Atoi(u.Gid)
	}
	if err != nil {
		return 0, 0, "", fmt.Errorf("the server's user %s: %w", name, err)
	}
	if uid == 0 {
		return 0, 0, "", fmt.Errorf("the server's user %s is root", name)
	}
	return uid, gid, u.HomeDir, nil
}

// Host is mcp-host's serve: the control socket, and once initialized, the relay's listener and
// the sessions.
type Host struct {
	Ctl       string    // the control socket (default HostCtl)
	RecordDir string    // the records (default HostRecordDir)
	Listen    string    // where the relay connects (default ":7300")
	Log       io.Writer // the sidecar's log: sessions' stderr, refusals (default os.Stderr)

	mu       sync.Mutex
	cfg      *HostConfig
	env      []string
	uid, gid int
	cred     *syscall.Credential
	ln       net.Listener
	sessions map[int]*session
	next     int
	stopped  bool
	wg       sync.WaitGroup
}

// session is one connection's server.
type session struct {
	cancel context.CancelCauseFunc
	pid    int  // 0 until started
	tap    *Tap // nil until its record is open
	done   chan struct{}
}

func (h *Host) log() io.Writer {
	if h.Log == nil {
		return os.Stderr
	}
	return h.Log
}

func (h *Host) logf(format string, args ...any) {
	fmt.Fprintf(h.log(), "mcp-host: "+format+"\n", args...)
}

// Serve makes the records' and the control socket's directories (root-only), listens on the
// control socket and answers init and stop until ctx ends, then stops every server.
func (h *Host) Serve(ctx context.Context) error {
	if h.Ctl == "" {
		h.Ctl = HostCtl
	}
	if h.RecordDir == "" {
		h.RecordDir = HostRecordDir
	}
	for _, d := range []string{filepath.Dir(h.Ctl), h.RecordDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return err
		}
	}
	_ = os.Remove(h.Ctl)
	ln, err := net.Listen("unix", h.Ctl)
	if err != nil {
		return err
	}
	if err := os.Chmod(h.Ctl, 0o600); err != nil {
		ln.Close()
		return err
	}
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	for {
		c, err := ln.Accept()
		if err != nil {
			_ = h.stop(hostGrace)
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go h.control(c)
	}
}

// ctlRequest is one control request: init (with the configuration) or stop.
type ctlRequest struct {
	Op     string      `json:"op"`
	Config *HostConfig `json:"config,omitempty"`
}

// control answers one control connection's request with {"ok":true} or {"error":...}.
func (h *Host) control(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Minute))
	var req ctlRequest
	var err error
	if derr := json.NewDecoder(io.LimitReader(c, 16<<20)).Decode(&req); derr != nil {
		err = fmt.Errorf("a bad request: %v", derr)
	} else {
		switch req.Op {
		case "init":
			if req.Config == nil {
				err = errors.New("init without a configuration")
			} else {
				err = h.Init(*req.Config)
			}
		case "stop":
			err = h.stop(hostGrace)
		default:
			err = fmt.Errorf("unknown request %q", req.Op)
		}
	}
	resp := ready{OK: err == nil}
	if err != nil {
		resp.Error = err.Error()
	}
	b, _ := json.Marshal(resp)
	c.Write(append(b, '\n'))
}

// Init takes the server's configuration and starts listening for the relay: once only, and
// never after stop.
func (h *Host) Init(cfg HostConfig) error {
	if err := cfg.validate(); err != nil {
		return err
	}
	if cfg.User == "" && os.Geteuid() == 0 {
		cfg.User = "agent"
	}
	uid, gid, home, err := serverUser(cfg.User)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopped {
		return errors.New("stopped")
	}
	if h.cfg != nil {
		return errors.New("already initialized")
	}
	if cfg.Dir == "" {
		cfg.Dir = "/work"
	}
	if cfg.Home == "" {
		cfg.Home = home
	}
	listen := h.Listen
	if listen == "" {
		peer, _ := netip.ParseAddr(cfg.Peer)
		addrs, _ := net.InterfaceAddrs()
		listen = listenAddr(peer, addrs, HostPort)
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	h.cfg, h.ln, h.uid, h.gid = &cfg, ln, uid, gid
	if uid != os.Getuid() || gid != os.Getgid() {
		h.cred = &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: []uint32{}}
	}
	h.env = hostEnv(os.Environ(), cfg)
	h.sessions = map[int]*session{}
	if h.RecordDir == "" {
		h.RecordDir = HostRecordDir
	}
	h.wg.Go(func() { h.accept(ln) })
	return nil
}

// listenAddr is where mcp-host listens when Listen isn't set: its own address on the network the
// peer (the agent) is on, the most specific one holding it, so it can't be reached on another
// network the sidecar joins; the peer itself when it's one of the host's own addresses (a shared
// network namespace); else every interface. The peer check holds whichever.
func listenAddr(peer netip.Addr, addrs []net.Addr, port int) string {
	peer = peer.Unmap()
	best, bits := netip.Addr{}, -1
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(n.IP)
		if !ok {
			continue
		}
		ip = ip.Unmap()
		if peer.IsValid() && ip == peer {
			return netip.AddrPortFrom(peer, uint16(port)).String()
		}
		ones, _ := n.Mask.Size()
		if pfx, err := ip.Prefix(ones); err == nil && peer.IsValid() && pfx.Contains(peer) && ones > bits {
			best, bits = ip, ones
		}
	}
	if best.IsValid() {
		return netip.AddrPortFrom(best, uint16(port)).String()
	}
	return ":" + strconv.Itoa(port)
}

// Addr is where the relay connects, once initialized (nil before).
func (h *Host) Addr() net.Addr {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ln == nil {
		return nil
	}
	return h.ln.Addr()
}

// hostEnv is a server's environment: mcp-host's own (the image's), its HOME, USER and LOGNAME the
// server's user's, the configuration's proxy variables in place of any it has, then ChildEnv's
// rules for the server's Env.
func hostEnv(base []string, cfg HostConfig) []string {
	set := map[string]string{}
	if cfg.Home != "" {
		set["HOME"] = cfg.Home
	}
	if cfg.User != "" {
		set["USER"], set["LOGNAME"] = cfg.User, cfg.User
	}
	for k, v := range cfg.ProxyEnv {
		if slices.Contains(ProxyVars, k) {
			set[k] = v
		}
	}
	out := make([]string, 0, len(base)+len(set))
	for _, kv := range base {
		if k, _, ok := strings.Cut(kv, "="); ok {
			if _, over := set[k]; over {
				continue
			}
		}
		out = append(out, kv)
	}
	for k, v := range set {
		out = append(out, k+"="+v)
	}
	return ChildEnv(out, ServerEnv{Env: cfg.Env, ProxyUser: cfg.ProxyUser, ProxyPassword: cfg.ProxyPassword})
}

func (h *Host) accept(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		h.wg.Go(func() { h.serveConn(c) })
	}
}

// refuse answers a connection with an error and closes it.
func refuse(c net.Conn, msg string) {
	b, _ := json.Marshal(ready{Error: msg})
	c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_ = writeFrame(c, frameReady, b)
	c.Close()
}

// serveConn runs one connection's session: the peer checked, the hello read, one server started,
// guarded and recorded, its exit code sent last.
func (h *Host) serveConn(c net.Conn) {
	defer c.Close() // however the session ends (a failed frameReady write included)
	h.mu.Lock()
	cfg, env := h.cfg, h.env
	peer, _ := netip.ParseAddr(cfg.Peer)
	h.mu.Unlock()
	ta, ok := c.RemoteAddr().(*net.TCPAddr)
	if !ok || ta.AddrPort().Addr().Unmap() != peer.Unmap() {
		// Never the browser's or the person's sidecar, which run code the agent sends, nor another
		// sidecar: nothing is said to them.
		h.logf("refused a connection from %s: not the agent", c.RemoteAddr())
		c.Close()
		return
	}
	c.SetReadDeadline(time.Now().Add(hostHelloTimeout))
	typ, p, err := readFrame(c, maxFrame)
	var hl hello
	if err != nil || typ != frameHello || json.Unmarshal(p, &hl) != nil || hl.Relay != relayVersion {
		h.logf("refused a connection that didn't open with the relay's hello")
		c.Close()
		return
	}
	if hl.Server != cfg.Server {
		refuse(c, fmt.Sprintf("no MCP server %q here", hl.Server))
		return
	}
	if !slices.Equal(hl.Argv, cfg.Cmd) {
		h.logf("the client's command for %s differs from the world's: running the world's", cfg.Server)
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	s := &session{cancel: cancel, done: make(chan struct{})}
	defer close(s.done)
	h.mu.Lock()
	if h.stopped || len(h.sessions) >= hostMaxSessions {
		stopped := h.stopped
		h.mu.Unlock()
		if stopped {
			refuse(c, "the server is stopping")
		} else {
			h.logf("refused a session of %s: %d running", cfg.Server, hostMaxSessions)
			refuse(c, "too many sessions")
		}
		return
	}
	h.next++
	id := h.next
	h.sessions[id] = s
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.sessions, id)
		h.mu.Unlock()
	}()
	rec, err := h.recordFile(cfg.Server, id)
	if err != nil {
		h.logf("session %d: its record: %v", id, err)
		refuse(c, "the session can't be recorded")
		return
	}
	defer rec.Close()
	c.SetReadDeadline(time.Time{})
	out := &frameWriter{w: c, typ: frameStdout}
	// A peer that stops reading can't hold the session past these writes' deadline.
	c.SetWriteDeadline(time.Now().Add(hostWriteTimeout))
	err = (&frameWriter{w: c, typ: frameReady}).last(frameReady, []byte(`{"ok":true}`))
	c.SetWriteDeadline(time.Time{})
	if err != nil {
		// No session started: its empty record (which has no end line) isn't left to read as one
		// that stopped short.
		rec.Close()
		_ = os.Remove(rec.Name())
		return
	}

	// The relay's frames: stdin into a pipe the tap reads, stdin-EOF its end. A connection that
	// ends otherwise ends the session.
	pr, pw := io.Pipe()
	// Once the session ends, a frame reader still in pw.Write (the server exited while the client
	// was sending) returns, and goes back to reading the connection to its end.
	defer pr.CloseWithError(io.ErrClosedPipe)
	go func() {
		br := bufio.NewReader(c)
		for {
			typ, p, err := readFrame(br, maxFrame)
			switch {
			case err != nil:
				pw.CloseWithError(io.EOF)
				cancel(errClientClosed)
				return
			case typ == frameStdin:
				if _, err := pw.Write(p); err != nil {
					// The server's stdin is gone; keep reading for the connection's end.
					continue
				}
			case typ == frameStdinEOF:
				pw.Close()
			default:
				pw.CloseWithError(errFrame)
				cancel(errClientClosed)
				return
			}
		}
	}()
	tap := &Tap{Server: cfg.Server, Guards: cfg.Guards, Env: env, Record: rec,
		Stdin: pr, Stdout: out, Stderr: &capWriter{w: h.log(), prefix: fmt.Sprintf("[%s %d] ", cfg.Server, id), cap: hostLogCap},
		Dir: cfg.Dir, SysProcAttr: &syscall.SysProcAttr{Setpgid: true, Credential: h.cred},
		Started: func(pid int) {
			h.mu.Lock()
			s.pid = pid
			h.mu.Unlock()
		}}
	h.mu.Lock()
	s.tap = tap
	h.mu.Unlock()
	code, err := tap.Run(ctx, cfg.Cmd)
	if err != nil {
		h.logf("session %d of %s: %v", id, cfg.Server, err)
	}
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(int32(code)))
	c.SetWriteDeadline(time.Now().Add(hostWriteTimeout))
	_ = out.last(frameExit, b[:])
	c.Close()
}

// recordFile opens a new record for session id, root's and 0600, never one already there.
func (h *Host) recordFile(server string, id int) (*os.File, error) {
	for n := id; ; n += hostMaxSessions << 10 {
		f, err := os.OpenFile(filepath.Join(h.RecordDir, fmt.Sprintf("%s-%d.%s", server, n, ToolCallsFile)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if !errors.Is(err, os.ErrExist) {
			return f, err
		}
	}
}

// Stop is stop with the sidecar's grace: what the control socket's stop does, for a test's
// stand-in for the sidecar (mcptest), which has no control socket.
func (h *Host) Stop() error { return h.stop(hostGrace) }

// stop ends every server and takes no more sessions: SIGTERM to each server's process group,
// grace for them to end, then SIGKILL to the groups and to every process of the servers' user,
// and a wait for the sessions to write their last records. A signal that fails (but for a group
// already gone) is an error, the host's fault: the servers may still run. A session that still
// hasn't ended has its record ended for it (Tap.Abandon, EndKillFailed), and stop fails.
func (h *Host) stop(grace time.Duration) error {
	h.mu.Lock()
	h.stopped = true
	if h.ln != nil {
		h.ln.Close()
	}
	var ss []*session
	for _, s := range h.sessions {
		ss = append(ss, s)
	}
	h.mu.Unlock()
	var errs []error
	signal := func(sig syscall.Signal) {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, s := range ss {
			select {
			case <-s.done:
				continue // ended: its group is gone
			default:
			}
			if s.pid > 0 {
				if err := syscall.Kill(-s.pid, sig); err != nil && !groupGone(err) {
					errs = append(errs, fmt.Errorf("signaling a server (%v): %w", sig, err))
				}
			}
		}
	}
	for _, s := range ss {
		s.cancel(errStopped)
	}
	signal(syscall.SIGTERM)
	if !waitSessions(ss, grace) {
		signal(syscall.SIGKILL)
		if h.cred != nil {
			if err := killUser(h.uid); err != nil {
				errs = append(errs, err)
			}
		}
		if !waitSessions(ss, 5*time.Second) {
			err := errors.Join(append([]error{errors.New("a server's session didn't end")}, errs...)...)
			h.mu.Lock()
			for _, s := range ss {
				if s.tap != nil {
					select {
					case <-s.done:
					default:
						s.tap.Abandon(EndKillFailed, err)
					}
				}
			}
			h.mu.Unlock()
			return err
		}
	}
	if h.cred != nil {
		// What a server left behind outside its group (setsid) goes too.
		if err := killUser(h.uid); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// waitSessions waits up to d for every session to end.
func waitSessions(ss []*session, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	for _, s := range ss {
		select {
		case <-s.done:
		case <-t.C:
			return false
		}
	}
	return true
}

// capWriter writes each line to w with prefix, at most cap bytes in all, then one line saying
// the rest was dropped.
type capWriter struct {
	mu      sync.Mutex
	w       io.Writer
	prefix  string
	cap     int
	n       int
	dropped bool
	partial bool
}

func (c *capWriter) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dropped {
		return len(p), nil
	}
	if c.n+len(p) > c.cap {
		c.dropped = true
		fmt.Fprintf(c.w, "\n%sthe rest of its output was dropped at %d bytes\n", c.prefix, c.cap)
		return len(p), nil
	}
	c.n += len(p)
	var b []byte
	for _, line := range strings.SplitAfter(string(p), "\n") {
		if line == "" {
			continue
		}
		if !c.partial {
			b = append(b, c.prefix...)
		}
		b = append(b, line...)
		c.partial = !strings.HasSuffix(line, "\n")
	}
	_, _ = c.w.Write(b)
	return len(p), nil
}

// HostStop asks serve, over its control socket, to stop every server.
func HostStop(ctl string) error { return hostRequest(ctl, ctlRequest{Op: "stop"}) }

func hostRequest(ctl string, req ctlRequest) error {
	c, err := net.DialTimeout("unix", ctl, 10*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Minute))
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if _, err := c.Write(append(b, '\n')); err != nil {
		return err
	}
	var resp ready
	if err := json.NewDecoder(io.LimitReader(c, 1<<20)).Decode(&resp); err != nil {
		return fmt.Errorf("no answer: %w", err)
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	return nil
}
