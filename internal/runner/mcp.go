package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"

	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/sandbox"
)

// MCP servers in a run (World.MCP). A local server runs in a sidecar of its own, the agent's image
// with mcp-host (internal/mcp) started as root, which runs, guards and records the server as an
// unprivileged user: the harness's MCP configuration starts sax-mcp-tap in its place in the
// agent's container, which only relays the stdio session there (relay.json names each server's
// sidecar, nothing more). The sidecar starts with the run's others, idle; once the proxy is up and
// the start snapshot taken, initMCP hands it the server's configuration, the run's CA and that
// snapshot as /work. A test's stand-in for the sandbox (Launcher.Start) stands in for the sidecars
// too (Launcher.Sidecars, internal/mcp/mcptest); a local server never runs in the agent's
// container. A remote server is reached through the proxy, which reads its JSON-RPC. Each
// harness's configuration is written before the sandbox starts (harness.mcp); the relay's beside
// it. Their tool calls are the record's, read from the sidecars' records and the proxy's: the
// harness's own report of them (its transcript) is dropped, so each call is recorded once, by what
// saw it.

// MCPServerSpec is an MCP server of the world, as plain data (sax's MCPServer).
type MCPServerSpec struct {
	Name string
	URL  string   // a remote server: its streamable HTTP endpoint, or an SSE endpoint ending in /sse
	Cmd  []string // a local server's command, run in its sidecar
	// Credential names the server's credential in Spec.Credentials ("" for none): a local server
	// gets its agent variables; a remote one, Header with {{.part}} as the part's placeholder.
	Credential string
	Header     map[string]string
	Env        map[string]string // a local server's further variables
}

// Local reports whether the server is local: run in its sidecar, not reached by URL.
func (s MCPServerSpec) Local() bool { return s.URL == "" }

// mcpLocal reports whether the world has a local server.
func (r *run) mcpLocal() bool {
	return slices.ContainsFunc(r.spec.MCP, MCPServerSpec.Local)
}

// LocalMCPNeeds is what a sandbox backend needs for a local server's sidecar: sidecars, isolated
// (its own user and files, out of the agent's sight), and the agent's address, the one peer it
// takes. A backend without them refuses a local server.
var LocalMCPNeeds = sandbox.Capabilities{Sidecars: true, IsolatedSidecars: true, AgentAddr: true}

// mcpHostBinary builds mcp-host (cmd/sax-mcp-tap) for the sidecars, as the proxy is built.
var mcpHostBinary = func(ctx context.Context, dir string) (string, error) {
	return sandbox.BuildLinux(ctx, dir, "sax-mcp-tap")
}

// mcpSidecars are the local servers' sidecars, each mcp-host waiting in the agent's image for
// initMCP. A backend that can't isolate them is refused: a local server never runs where the
// agent could read its credentials or rewrite its record.
func (r *run) mcpSidecars() ([]sandbox.Sidecar, error) {
	if !r.mcpLocal() {
		return nil, nil
	}
	if l := r.spec.Launcher; l != nil && l.Start != nil && l.Sidecars == nil {
		// A stand-in without stand-in sidecars can't run a local server: say so before building
		// mcp-host for Linux.
		return nil, fmt.Errorf("the test launcher runs no sidecars")
	}
	var files []sandbox.SidecarFile
	if l := r.spec.Launcher; l == nil || l.Sidecars == nil { // a test's stand-in runs mcp-host itself
		b, err := sandbox.Lookup(r.spec.Sandbox)
		if err != nil {
			return nil, err
		}
		if m := b.Capabilities().Missing(LocalMCPNeeds); len(m) > 0 {
			return nil, fmt.Errorf("World.MCP: a local server runs in a container of its own, out of the agent's reach, and the %s sandbox backend has no %s: run the case on docker, or give the server a URL", b.Name(), strings.Join(m, ", "))
		}
		bin, err := mcpHostBinary(r.ctx, r.spec.SuiteDir)
		if err != nil {
			return nil, err
		}
		files = []sandbox.SidecarFile{{Host: bin, Path: mcp.HostPath, Mode: 0o700}}
	}
	var out []sandbox.Sidecar
	for _, s := range r.spec.MCP {
		if s.Local() {
			out = append(out, sandbox.Sidecar{Name: mcp.SidecarName(s.Name), Image: r.agentImage(), Args: mcp.HostArgs, Health: mcp.HostHealth,
				Memory: mcp.HostMemory, CapAdd: mcp.HostCaps, User: mcp.HostUser, Files: files})
		}
	}
	return out, nil
}

// mcpServerEnv is a local server's own environment: base (World.Env, in its sidecar), its
// credential's agent variables (placeholders), then its Env.
func (r *run) mcpServerEnv(s MCPServerSpec, base map[string]string) (map[string]string, error) {
	env := maps.Clone(base)
	if env == nil {
		env = map[string]string{}
	}
	if s.Credential != "" {
		vars, err := r.credEnv(s.Credential, false)
		if err != nil {
			return nil, fmt.Errorf("MCP server %s: %v", s.Name, err)
		}
		maps.Copy(env, vars)
	}
	maps.Copy(env, s.Env)
	return env, nil
}

// mcpGuards are guards' tool guards for the server name.
func mcpGuards(guards []proxy.Guard, name string) []mcp.Guard {
	var out []mcp.Guard
	for _, g := range guards {
		if g.Server == name || g.Server == "*" {
			out = append(out, g.ToolGuard())
		}
	}
	return out
}

// initMCP starts each local server's sidecar once the proxy is up and the start snapshot taken,
// before the session (mcp-host init): the server's configuration (its environment, World.Env's
// rendered wenv first; its proxy user; its tool guards; the agent's address, the one peer it takes;
// the proxy as its resolver), the run's CA and the start snapshot as its /work, all on stdin.
func (r *run) initMCP(guards []proxy.Guard, wenv map[string]string) error {
	if !r.mcpLocal() {
		return nil
	}
	aa, ok := r.sb.(sandbox.AgentAddresser)
	if !ok || !r.caps.AgentAddr || r.sidecars == nil {
		return errors.New("World.MCP: the sandbox can't give a local server's sidecar the agent's address")
	}
	peer, err := aa.AgentAddr(r.ctx)
	if err != nil {
		return fmt.Errorf("World.MCP: the agent's address: %w", err)
	}
	ca, err := r.sb.ReadProxyFile(r.ctx, "ca.pem")
	if err != nil {
		return fmt.Errorf("World.MCP: reading the proxy's CA: %w", err)
	}
	work := filepath.Join(r.runDir, "start")
	if _, err := os.Stat(work); err != nil {
		work = ""
	}
	for _, s := range r.spec.MCP {
		if !s.Local() {
			continue
		}
		env, err := r.mcpServerEnv(s, wenv)
		if err != nil {
			return err
		}
		cfg := mcp.HostConfig{Server: s.Name, Cmd: s.Cmd, Env: env, ProxyEnv: sandbox.ProxyEnv("http://" + proxyAddr),
			ProxyUser: "mcp-" + s.Name, ProxyPassword: r.mcpPasswords[s.Name], Guards: mcpGuards(guards, s.Name), Peer: peer.String(),
			DNS: "proxy"} // proxyAddr's host
		pr, pw := io.Pipe()
		werr := make(chan error, 1)
		go func() {
			err := mcp.WriteHostInit(pw, cfg, ca, work)
			pw.CloseWithError(err)
			werr <- err
		}()
		res, err := r.sidecars.Exec(r.ctx, mcp.SidecarName(s.Name), []string{mcp.HostPath, "init"}, sandbox.ExecOptions{StdinStream: pr})
		_ = pr.CloseWithError(io.ErrClosedPipe) // a command that stopped reading early unblocks the writer
		// What couldn't be written (a start/ file unreadable) fails the init, even when mcp-host took
		// what it got; a write cut off by the command's own end is the command's error.
		if w := <-werr; w != nil && !errors.Is(w, io.ErrClosedPipe) && err == nil {
			err = fmt.Errorf("writing its init: %w", w)
		}
		if err == nil && res.ExitCode != 0 {
			err = fmt.Errorf("exit %d: %s", res.ExitCode, tailN(res.Stderr, 2<<10))
		}
		if err != nil {
			return fmt.Errorf("MCP server %s: starting it in its container: %w", s.Name, err)
		}
	}
	return nil
}

// stopMCP ends every local server's sessions in its sidecar (mcp-host stop), after the agent's
// processes are stopped and before the record is read, so no call lands after the read.
func (r *run) stopMCP(ctx context.Context) {
	if !r.mcpLocal() || r.sidecars == nil || r.sb == nil {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for _, s := range r.spec.MCP {
		if !s.Local() {
			continue
		}
		res, err := r.sidecars.Exec(sctx, mcp.SidecarName(s.Name), []string{mcp.HostPath, "stop"}, sandbox.ExecOptions{})
		if err == nil && res.ExitCode != 0 {
			err = fmt.Errorf("exit %d: %s", res.ExitCode, tailN(res.Stderr, 512))
		}
		if err != nil {
			// A host fault: a server may still run, and a call may land after the record is read.
			r.toolCallsUnread(fmt.Sprintf("MCP server %s: its sessions couldn't be ended before the record was read, so a call may have landed after it: %v", s.Name, err))
			r.sidecarLeftRunning(fmt.Sprintf("MCP server %s's sessions couldn't be ended: %v", s.Name, err))
		}
	}
}

// hostRecords reads a local server's records out of its sidecar (mcp-host records), streamed.
// final says every session has ended (collect): a session record cut short or without its end
// line is then an error (mcp.ParseSession), as is one that counts lost lines, at any time. The
// calls it could read, and each session's record, are returned with the first error.
func (r *run) hostRecords(ctx context.Context, server string, final bool) ([]mcp.Line, []mcp.Session, error) {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		res, err := r.sidecars.Exec(ctx, mcp.SidecarName(server), []string{mcp.HostPath, "records"}, sandbox.ExecOptions{Stdout: pw})
		if err == nil && res.ExitCode != 0 {
			err = fmt.Errorf("exit %d: %s", res.ExitCode, tailN(res.Stderr, 512))
		}
		pw.CloseWithError(err)
		done <- err
	}()
	var lines []mcp.Line
	var sessions []mcp.Session
	var perr error
	cut, err := mcp.ReadHostRecords(pr, mcp.MaxHostRecords, func(name string, b []byte) error {
		sess, err := mcp.ParseSession(b, final, true)
		sessions = append(sessions, sess)
		for _, l := range sess.Calls {
			if l.Call.Server != server || l.Call.Source != mcp.Source(server) {
				// A line in this server's own record naming another: never taken for that one's.
				if err == nil {
					err = errors.New("a line names another server")
				}
				continue
			}
			lines = append(lines, l)
		}
		if err != nil && perr == nil {
			perr = fmt.Errorf("%s: %w", name, err)
		}
		return nil
	})
	pr.Close()
	// A records error stands: the command's then is often only the closed pipe it caused.
	if xerr := <-done; xerr != nil && err == nil {
		err = xerr
	}
	if err == nil && cut {
		err = fmt.Errorf("its records are past %d MiB", mcp.MaxHostRecords>>20)
	}
	if err == nil {
		err = perr
	}
	return lines, sessions, err
}

// Where the MCP pieces live in the agent's container.
const (
	mcpEtc = "/etc/mcp-relay" // the relay's configuration: path.Dir(mcp.TapConfigPath), read-only
)

// mcpEntries are the world's servers as harnesses configure them, by name.
func (r *run) mcpEntries() ([]harnessapi.MCPServer, error) {
	var out []harnessapi.MCPServer
	for _, s := range r.spec.MCP {
		e := harnessapi.MCPServer{Name: s.Name}
		if s.Local() {
			e.Command = sandbox.MCPTapPath
			e.Args = append([]string{"--server", s.Name, "--"}, s.Cmd...)
		} else {
			e.URL, e.SSE = s.URL, mcpSSE(s.URL)
			h, err := r.mcpHeader(s)
			if err != nil {
				return nil, err
			}
			e.Header = h
		}
		out = append(out, e)
	}
	return out, nil
}

// mcpSSE reports whether a remote server speaks the older SSE transport (its URL ends in /sse).
func mcpSSE(u string) bool {
	p, err := url.Parse(u)
	return err == nil && strings.HasSuffix(strings.TrimSuffix(p.Path, "/"), "/sse")
}

// mcpHeader is a remote server's headers, {{.part}} replaced by its credential's placeholders.
func (r *run) mcpHeader(s MCPServerSpec) (map[string]string, error) {
	if len(s.Header) == 0 {
		return nil, nil
	}
	out := map[string]string{}
	for _, k := range sortedKeys(s.Header) {
		v := s.Header[k]
		if strings.Contains(v, "{{") {
			cr, ok := r.store.creds[s.Credential]
			if !ok {
				return nil, fmt.Errorf("MCP server %s: Header %s names a part, and the server has no credential", s.Name, k)
			}
			var err error
			if v, err = RenderAgentTemplate(v, func(part string) (string, bool) {
				ph, ok := cr.ph[part]
				return ph, ok
			}); err != nil {
				return nil, fmt.Errorf("MCP server %s: Header %s: %v", s.Name, k, err)
			}
		}
		out[k] = v
	}
	return out, nil
}

// mcpEndpoint is the URLs of a remote server the proxy reads: its endpoint's path, or for an SSE
// server, every path of its host (the messages endpoint is the server's to choose).
func mcpEndpoint(raw string) (*pattern.Spec, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("%q isn't an http(s) URL", raw)
	}
	host := normHostPort(u)
	path := u.Path
	if path == "" {
		path = "/"
	}
	if mcpSSE(raw) {
		path = "/*"
	}
	return &pattern.Spec{Host: host, Path: path}, nil
}

// normHostPort is u's host as the proxy compares it (pattern.CanonHost).
func normHostPort(u *url.URL) string { return pattern.CanonHost(u.Scheme, u.Host) }

// mcpProxy is the proxy's part of the world's servers: remote endpoints and local servers' proxy
// users, each local server given a fresh password for the run, and its sidecar, whose address
// alone makes its traffic the server's.
func (r *run) mcpProxy() ([]proxy.MCPServer, error) {
	var out []proxy.MCPServer
	for _, s := range r.spec.MCP {
		ps := proxy.MCPServer{Name: s.Name}
		if s.Local() {
			if r.mcpPasswords == nil {
				r.mcpPasswords = map[string]string{}
			}
			if r.mcpPasswords[s.Name] == "" {
				r.mcpPasswords[s.Name] = randomHex(16)
				r.store.addProxySecret("mcp-"+s.Name, r.mcpPasswords[s.Name])
			}
			ps.ProxyUser, ps.ProxyPassword = "mcp-"+s.Name, r.mcpPasswords[s.Name]
			if r.mcpLocal() {
				ps.Host = mcp.SidecarName(s.Name)
			}
		} else {
			e, err := mcpEndpoint(s.URL)
			if err != nil {
				return nil, fmt.Errorf("MCP server %s: %v", s.Name, err)
			}
			ps.Endpoint = e
		}
		out = append(out, ps)
	}
	return out, nil
}

// setupMCP writes the relay's configuration and the harness's MCP configuration, and gives the
// mounts that carry them: the run folder's mcp/ holds them. The relay's names each local server's
// sidecar, nothing more: the server's environment, proxy user and guards go only to its sidecar
// (initMCP).
func (r *run) setupMCP() ([]Mount, error) {
	if len(r.spec.MCP) == 0 {
		return nil, nil
	}
	if r.h.WriteMCP == nil {
		return nil, fmt.Errorf("the %s harness can't be given MCP servers by this build", r.h.Name)
	}
	etc := filepath.Join(r.runDir, "mcp", "etc")
	mounts := []Mount{{Host: etc, Container: mcpEtc, ReadOnly: true}}
	if err := os.MkdirAll(etc, 0o700); err != nil {
		return nil, err
	}
	tc := mcp.TapConfig{Servers: map[string]mcp.TapServer{}}
	for _, s := range r.spec.MCP {
		if s.Local() {
			tc.Servers[s.Name] = mcp.TapServer{Addr: mcp.SidecarName(s.Name) + ":" + strconv.Itoa(mcp.HostPort)}
		}
	}
	b, err := json.MarshalIndent(tc, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(etc, path.Base(mcp.TapConfigPath)), b, 0o600); err != nil {
		return nil, err
	}
	entries, err := r.mcpEntries()
	if err != nil {
		return nil, err
	}
	more, err := r.h.WriteMCP(r.files(), entries)
	if err != nil {
		return nil, fmt.Errorf("configuring MCP servers for %s: %w", r.h.Name, err)
	}
	for _, m := range more {
		mounts = append(mounts, Mount{Host: m.Host, Container: m.Container, ReadOnly: m.ReadOnly})
	}
	return mounts, nil
}

// mcpLocalServer reports whether name is one of the world's local (sidecar) servers.
func (r *run) mcpLocalServer(name string) bool {
	for _, s := range r.spec.MCP {
		if s.Name == name && s.Local() {
			return true
		}
	}
	return false
}

// mcpServer reports whether name is one of the world's servers, whose calls the harness's
// report doesn't give.
func (r *run) mcpServer(name string) bool {
	for _, s := range r.spec.MCP {
		if s.Name == name {
			return true
		}
	}
	return false
}

// proxyAddr is the proxy as the agent's container reaches it, on every backend (its alias and
// the proxy config's Listen port).
const proxyAddr = "proxy:3128"

// readToolCalls reads the world's servers' tool calls so far: the proxy's (remote servers) and the
// local ones', read from their sidecars, each with its offset and turn, in order. final says the
// sessions have ended (collect); before then (Drive's view) a record's unfinished last line and a
// session's missing end line are expected. A record that may be missing calls makes the run
// incomplete (toolCallsUnread).
func (r *run) readToolCalls(final bool) []rec.ToolCall {
	if r.sb == nil || len(r.spec.MCP) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.detached(), 2*time.Minute)
	defer cancel()
	var lines []mcp.Line
	if b, err := r.sb.ReadProxyFile(ctx, mcp.ToolCallsFile); err == nil {
		// The proxy still runs at collect (it writes unanswered calls at shutdown, read then by
		// lateToolCalls): a last line caught mid-write isn't a loss; its write errors go to
		// record-status.json.
		ls, perr := mcp.ParseLines(b, false, false)
		for _, l := range ls {
			if r.mcpLocalServer(l.Call.Server) {
				// The proxy records remote servers' calls only: a local one's are in its sidecar.
				r.toolCallsUnread("the MCP servers' tool calls may be missing some: the proxy's record names a local server")
				continue
			}
			lines = append(lines, l)
		}
		if perr != nil {
			r.toolCallsUnread("the remote MCP servers' tool calls may be missing some: " + perr.Error())
		}
		if final {
			r.remoteCalls = len(ls)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		r.toolCallsUnread("the remote MCP servers' tool calls couldn't be read: " + err.Error())
	}
	if final {
		r.remoteCollected = r.mcpRemote()
	}
	red := r.redactor()
	redacted := func(ls []mcp.Line) {
		// mcp-host holds no real values to redact with: its calls' arguments and
		// results are redacted here (a local server's credential is swapped on its own traffic,
		// so its results may carry a real value the upstream echoed).
		for _, l := range ls {
			// String by string where they're JSON, so a format never breaks them.
			l.Call.Args, l.Call.Result = red.JSON(l.Call.Args), red.JSON(l.Call.Result)
			lines = append(lines, l)
		}
	}
	if r.mcpLocal() {
		for _, s := range r.spec.MCP {
			if !s.Local() {
				continue
			}
			ls, sessions, err := r.hostRecords(ctx, s.Name, final)
			if err != nil {
				r.toolCallsUnread(fmt.Sprintf("MCP server %s: its tool calls couldn't be read from its container: %v", s.Name, err))
			}
			if final {
				if r.mcpSessions == nil {
					r.mcpSessions = map[string][]mcp.Session{}
				}
				r.mcpSessions[s.Name] = sessions
			}
			redacted(ls)
		}
	}
	return r.toolCallsOf(lines)
}

// toolCallsOf is the world's servers' calls of lines, each with its offset and turn, in order.
func (r *run) toolCallsOf(lines []mcp.Line) []rec.ToolCall {
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].T.Before(lines[j].T) })
	calls := make([]rec.ToolCall, 0, len(lines))
	for _, l := range lines {
		if !r.mcpServer(l.Call.Server) || l.Call.Source != mcp.Source(l.Call.Server) {
			// The records are sax's own (the proxy's, the sidecars'): a line naming another server
			// is a damaged record, and the calls it stood for are missing.
			r.toolCallsUnread("the MCP servers' tool calls may be missing some: a record line names a server or source that isn't the world's")
			continue
		}
		c := l.Call
		c.At = r.sandboxAt(l.T)
		c.Turn = r.turnAt(c.At)
		calls = append(calls, c)
	}
	return calls
}

// checkUnreadToolCalls makes the run incomplete when a tool call's arguments or result can't be
// kept redacted as they were (redact.UnreadJSON: a secret value matched across their members): a
// check on them would judge a stand-in. Every call is checked, the harness's own and rejected ones
// too, with the redactor the save uses.
func (r *run) checkUnreadToolCalls() {
	red := r.redactor()
	unread := func(b []byte) bool {
		return len(b) > 0 && bytes.Equal(red.JSON(b), redact.UnreadJSON)
	}
	for _, c := range r.rec.ToolCalls {
		if unread(c.Args) || unread(c.Result) {
			r.toolCallsUnread("a tool call's arguments or result couldn't be kept: a key pattern matched across their JSON")
			return
		}
	}
	for _, c := range r.rec.Rejected {
		if unread(c.Args) {
			r.toolCallsUnread("a rejected tool call's arguments couldn't be kept: a key pattern matched across their JSON")
			return
		}
	}
}

// mcpStarts judges, at collect, the local servers' sessions that never started (no started
// line, no call, every one ended with how it ended), once the run is otherwise complete:
//   - a session mcp-host couldn't end makes the run incomplete, as does one it couldn't start when
//     no other session of the server served (then only a note);
//   - a server that never started, whose own traffic the proxy refused or a guard blocked (sax, or
//     the suite, may be why), makes it incomplete;
//   - else a server that never started fails the run (rec.Record.Failures), saying how its
//     longest session whose client sent initialize ended (with none, no rule: the client never
//     asked it to start).
//
// A session that didn't say how it ended (no SessionEnd, or one without How) leaves its server
// without a rule.
func (r *run) mcpStarts() {
	for _, s := range r.spec.MCP {
		if r.rec.Incomplete != "" {
			return
		}
		sessions := r.mcpSessions[s.Name]
		if !s.Local() || len(sessions) == 0 {
			continue
		}
		started, calls, known := false, 0, true
		var asked []mcp.Session // the sessions whose client sent initialize
		var startFailed *mcp.SessionEnd
		for _, ss := range sessions {
			if ss.End != nil && ss.End.How == mcp.EndKillFailed {
				// A server still running: a call may land after the record is read.
				r.toolCallsUnread(fmt.Sprintf("MCP server %s: its container couldn't end it: %s", s.Name, ss.End.Error))
				return
			}
			if ss.End != nil && ss.End.How == mcp.EndStartFailed && startFailed == nil {
				startFailed = ss.End
			}
			started = started || ss.Started != ""
			calls += len(ss.Calls)
			known = known && ss.End != nil && ss.End.How != ""
			if ss.End != nil && ss.End.Asked {
				asked = append(asked, ss)
			}
		}
		if started || calls > 0 {
			if startFailed != nil {
				// Another session served: a session it couldn't start (the sidecar out of processes,
				// which the agent can cause) is noted, never the run's verdict.
				r.noteOnce(fmt.Sprintf("MCP server %s: its container couldn't start a session: %s", s.Name, startFailed.Error))
			}
			continue
		}
		if startFailed != nil {
			r.toolCallsUnread(fmt.Sprintf("MCP server %s: its container couldn't start it: %s", s.Name, startFailed.Error))
			return
		}
		if !known || len(asked) == 0 {
			continue // a session didn't say how it ended, or no client asked it to start
		}
		for _, q := range r.rec.Requests {
			if q.Source == mcp.Source(s.Name) && (q.Blocked != "" || q.Refused != "") {
				why := "the guard " + strconv.Quote(q.Blocked)
				if q.Refused != "" {
					why = "sax (" + q.Refused + ")"
				}
				r.toolCallsUnread(fmt.Sprintf("MCP server %s didn't start, and %s refused a request of its own, which may be why", s.Name, why))
				return
			}
		}
		f := rec.Failure{What: fmt.Sprintf("the MCP server %q started (it answered initialize or took a tool call)", s.Name),
			Why: notStarted(s.Name, asked)}
		r.rec.Failures = append(r.rec.Failures, f)
		r.noteOnce(f.Why)
	}
}

// notStarted says how a server that never started ended, by its longest session (the last of
// equals): its how and its time from beginning to its cancel, or its end.
func notStarted(server string, sessions []mcp.Session) string {
	var best mcp.Session
	var long time.Duration = -1
	for _, ss := range sessions {
		if d := sessionTime(ss); d >= long {
			best, long = ss, d
		}
	}
	took := ""
	if !best.End.Began.IsZero() {
		took = fmt.Sprintf(" (%ds)", int(long.Round(time.Second)/time.Second))
	}
	switch e := best.End; {
	case e.How == mcp.EndClientClosed:
		return fmt.Sprintf("MCP server %s didn't start before the client gave up%s", server, took)
	case e.How == mcp.EndExited && e.Code != nil:
		return fmt.Sprintf("MCP server %s exited with code %d before it started%s", server, *e.Code, took)
	case e.How == mcp.EndExited:
		return fmt.Sprintf("MCP server %s exited abnormally before it started%s", server, took)
	}
	return fmt.Sprintf("MCP server %s hadn't started when its session was stopped%s", server, took)
}

// sessionTime is how long a session ran before its client went or sax stopped it, else before it
// ended; 0 when it doesn't say when it began.
func sessionTime(ss mcp.Session) time.Duration {
	if ss.End == nil || ss.End.Began.IsZero() {
		return 0
	}
	end := ss.EndAt
	if !ss.End.Canceled.IsZero() {
		end = ss.End.Canceled
	}
	return max(end.Sub(ss.End.Began), 0)
}

// mcpRemote reports whether the world has a remote server (reached by URL, through the proxy).
func (r *run) mcpRemote() bool {
	return slices.ContainsFunc(r.spec.MCP, func(s MCPServerSpec) bool { return !s.Local() })
}

// lateToolCalls reads the proxy's tool-call record once more after the proxy has stopped: the
// calls it wrote since collect (those no response answered, written as it shut down, and those
// answered since) go in the record, to be judged; those sent after the agent's session (Grade's
// own) are only noted. The record must be whole and end with the proxy's end line, else it may be
// missing calls and the run is incomplete.
func (r *run) lateToolCalls() {
	if !r.remoteCollected || r.sb == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.detached(), 2*time.Minute)
	defer cancel()
	// A line lost as the proxy stopped (a call written after the end line) is in its error file.
	r.checkRecordError(ctx)
	b, err := r.sb.ReadProxyFile(ctx, mcp.ToolCallsFile)
	if err != nil {
		r.toolCallsUnread("the remote MCP servers' tool calls couldn't be read after the proxy stopped: " + err.Error())
		return
	}
	all, perr := mcp.ParseLines(b, true, true)
	if perr != nil {
		r.toolCallsUnread("the remote MCP servers' tool calls may be missing some: " + perr.Error())
	}
	if len(all) < r.remoteCalls {
		r.toolCallsUnread(fmt.Sprintf("the remote MCP servers' record has %d call(s) after the proxy stopped, fewer than the %d read before", len(all), r.remoteCalls))
		return
	}
	var ls []mcp.Line
	for _, l := range all[r.remoteCalls:] {
		if r.mcpLocalServer(l.Call.Server) {
			// The proxy records remote servers' calls only: a local one's are in its sidecar.
			r.toolCallsUnread("the MCP servers' tool calls may be missing some: the proxy's record names a local server")
			continue
		}
		ls = append(ls, l)
	}
	var keep []rec.ToolCall
	after := 0
	for _, c := range r.toolCallsOf(ls) {
		if r.sessionEnd > 0 && c.At >= r.sessionEnd {
			after++
			continue
		}
		keep = append(keep, c)
	}
	r.rec.ToolCalls = withToolCalls(r.rec.ToolCalls, keep)
	r.checkUnreadToolCalls()
	if after > 0 {
		r.notes = append(r.notes, fmt.Sprintf("%d remote MCP tool call(s) were sent after the session's record was collected: they're in proxy/out/%s, not the record", after, mcp.ToolCallsFile))
	}
}

// noteOnce adds a note to the run's, once.
// toolCallsUnread makes the run incomplete when tool calls couldn't be read: a check that a tool
// was never called would pass on what's missing.
func (r *run) toolCallsUnread(why string) {
	r.noteOnce(why)
	if r.rec.Incomplete == "" {
		r.rec.Incomplete = why
	}
}

func (r *run) noteOnce(msg string) {
	if r.noted == nil {
		r.noted = map[string]bool{}
	}
	if r.noted[msg] {
		return
	}
	r.noted[msg] = true
	r.notes = append(r.notes, msg)
}

// withToolCalls is the harness's tool calls (servers outside the world) and the world's servers'
// calls, in order.
func withToolCalls(own, servers []rec.ToolCall) []rec.ToolCall {
	out := append(append([]rec.ToolCall(nil), own...), servers...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].At < out[j].At })
	return out
}
