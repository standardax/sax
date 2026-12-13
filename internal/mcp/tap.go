package mcp

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// TapConfigPath is the relay's configuration in the agent's container (TapConfig), read-only,
// named as a plain MCP relay's would be: nothing the agent sees names sax. The runner copies it in;
// sax-mcp-tap reads it.
const TapConfigPath = "/etc/mcp-relay/relay.json"

// TapConfig is sax-mcp-tap's configuration in the agent's container: where each local server's
// sidecar is. It holds nothing else: a server's environment, its proxy identity and its guards go
// only to its sidecar (HostConfig), out of the agent's reach.
type TapConfig struct {
	Servers map[string]TapServer `json:"servers"`
}

// TapServer is one local server's part of the relay's configuration: its sidecar
// (mcp-<name>:7300), where the relay takes the stdio session to mcp-host (Relay), which runs,
// guards and records the server.
type TapServer struct {
	Addr string `json:"addr"`
}

// ServerEnv is what a local server's environment adds to its sidecar's (ChildEnv): its own
// variables, and its proxy user and password, which go in its proxy variables so its HTTP traffic
// carries Proxy-Authorization (user mcp-<name>) and the proxy records it as Source mcp:<name>.
type ServerEnv struct {
	Env                      map[string]string
	ProxyUser, ProxyPassword string
}

// ProxyVars are the variables that route a process through the proxy and trust its CA (sandbox.ProxyEnv's; NODE_OPTIONS
// loads the images' preload that gives every Node http agent the proxy settings): mcp-host sets
// them for its server from HostConfig.ProxyEnv, over any the sidecar's own environment has.
var ProxyVars = []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy", "NO_PROXY", "no_proxy",
	"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO", "AWS_CA_BUNDLE", "PIP_CERT",
	"CARGO_HTTP_CAINFO", "GRPC_DEFAULT_SSL_ROOTS_FILE_PATH", "DENO_CERT", "HEX_CACERTS_PATH", "NIX_SSL_CERT_FILE",
	"HTTPLIB2_CA_CERTS", "BUNDLE_SSL_CA_CERT", "NPM_CONFIG_CAFILE",
	"NODE_USE_ENV_PROXY", "NODE_OPTIONS"}

// ChildEnv is a server's environment: base (its sidecar's, the proxy variables set), the proxy
// URLs given the server's proxy user, then the server's own Env. The server's Env can't replace a
// proxy variable, which would send its traffic past its proxy user (recorded as the agent's, its
// credential not swapped): those are ignored, but for NODE_OPTIONS, whose value is added after the
// proxy's preload.
func ChildEnv(base []string, s ServerEnv) []string {
	env := map[string]string{}
	var order []string
	set := func(k, v string) {
		if _, ok := env[k]; !ok {
			order = append(order, k)
		}
		env[k] = v
	}
	for _, kv := range base {
		if k, v, ok := strings.Cut(kv, "="); ok {
			set(k, v)
		}
	}
	if s.ProxyUser != "" {
		for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"} {
			u, err := url.Parse(env[k])
			if env[k] == "" || err != nil || u.Host == "" {
				continue
			}
			u.User = url.UserPassword(s.ProxyUser, s.ProxyPassword)
			set(k, u.String())
		}
	}
	for k, v := range s.Env {
		switch {
		case k == "NODE_OPTIONS":
			set(k, strings.TrimSpace(env[k]+" "+v))
		case !slices.Contains(ProxyVars, k):
			set(k, v)
		}
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+env[k])
	}
	return out
}

// Tap runs one local MCP server behind a recording, guarding relay (mcp-host's, in the server's
// sidecar, for each relayed session): the client's stdin goes to the server, the server's stdout back to the client, and every JSON-RPC line is read on the way.
// A tools/call a guard refuses never reaches the server: the client gets a JSON-RPC error and the
// call is recorded as blocked.
type Tap struct {
	Server         string
	Guards         []Guard   // the server's tool guards
	Env            []string  // the server's environment (ChildEnv)
	Record         io.Writer // where Lines go (nil: nowhere)
	Stdin          io.Reader
	Stdout, Stderr io.Writer

	// Dir is the server's working directory ("": the tap's).
	Dir string
	// SysProcAttr, if set, is the server's (mcp-host's: its own process group, run as the
	// sidecar's unprivileged user).
	SysProcAttr *syscall.SysProcAttr
	// Started, if set, is told the server's pid once it runs.
	Started func(pid int)
	// Grace is how long a canceled session's server has after SIGTERM before SIGKILL (0: 2s).
	Grace time.Duration

	// The record's state, shared by Run and Abandon under recMu.
	recMu           sync.Mutex
	ended, started  bool
	asked           bool
	lost            int
	lostErr         string
	unread          int // lines forwarded unread for tool calls (SessionEnd.Unread)
	began, canceled time.Time
}

// Causes a session's context is canceled with (context.WithCancelCause), which its end line
// records as SessionEnd.How: the client's relay went, or mcp-host stop ended it.
var (
	errClientClosed = errors.New("the client closed the session")
	errStopped      = errors.New("the session was stopped")
)

// tapGrace is how long a canceled session's server has after SIGTERM to its process group before
// SIGKILL to it (Tap.Grace when 0).
const tapGrace = 2 * time.Second

// maxInitIDs caps the initialize request ids a session remembers while it waits for an answer.
const maxInitIDs = 64

// writeLine writes l to the record unless the session's end is written; a line that can't be
// written is counted lost. The caller holds recMu.
func (t *Tap) writeLine(l Line) {
	if t.Record == nil || t.ended {
		return // after the session's end nothing reads it: the runner reads once sessions stop
	}
	b, err := json.Marshal(l)
	if err == nil {
		_, err = t.Record.Write(append(b, '\n'))
	}
	if err != nil {
		t.lost++
		if t.lostErr == "" {
			t.lostErr = err.Error()
		}
	}
}

// endRecord writes the session's end line, once: lines after it are dropped.
func (t *Tap) endRecord(how string, code *int, cause string) {
	t.recMu.Lock()
	defer t.recMu.Unlock()
	if t.ended {
		return
	}
	end := &SessionEnd{Lost: t.lost, Unread: t.unread, Error: t.lostErr, How: how, Code: code, Began: t.began, Canceled: t.canceled, Asked: t.asked}
	if t.lost == 0 {
		end.Error = cause
	}
	if t.Record != nil {
		// A failed write leaves no end line: ParseSession reads that as incomplete too.
		b, _ := json.Marshal(Line{T: time.Now().UTC(), End: end})
		_, _ = t.Record.Write(append(b, '\n'))
	}
	t.ended = true
}

// Abandon ends the session's record now, its end saying how (EndKillFailed: stop couldn't end the
// server) and why, when the session itself can't: nothing it does after is recorded. It does
// nothing once the record has ended.
func (t *Tap) Abandon(how string, why error) {
	cause := ""
	if why != nil {
		cause = why.Error()
	}
	t.endRecord(how, nil, cause)
}

// markStarted writes the session's started line, once, before the line that started it.
func (t *Tap) markStarted(by string) {
	t.recMu.Lock()
	defer t.recMu.Unlock()
	if t.started {
		return
	}
	t.started = true
	t.writeLine(Line{T: time.Now().UTC(), Started: by})
}

// endHow is how a session whose server didn't run, or has ended, ended: its context's cause when
// canceled (a plain cancel is a stop), else the server's own exit.
func endHow(ctx context.Context) string {
	switch cause := context.Cause(ctx); {
	case cause == nil:
		return EndExited
	case errors.Is(cause, errClientClosed):
		return EndClientClosed
	}
	return EndStopped
}

// Run starts argv and relays until the server exits, returning its exit code. The session's
// record ends with an end line however the session ends (or Abandon's): it says how, and when
// the session began.
func (t *Tap) Run(ctx context.Context, argv []string) (int, error) {
	t.recMu.Lock()
	t.began = time.Now().UTC()
	t.recMu.Unlock()
	// The record's end, written however Run returns (ParseSession): a record with no end, or an
	// end counting lines it couldn't write, makes the run incomplete.
	how, cause := EndStartFailed, ""
	var code *int
	defer func() { t.endRecord(how, code, cause) }()
	fail := func(err error) (int, error) {
		if ctx.Err() != nil {
			// Canceled before the server ran (the client went, or a stop): never a start failure,
			// which the client could otherwise force by closing at once.
			how = endHow(ctx)
		} else {
			cause = err.Error()
		}
		return 1, err
	}
	if len(argv) == 0 {
		return fail(errors.New("no server command"))
	}
	write := func(l Line) {
		t.recMu.Lock()
		defer t.recMu.Unlock()
		t.writeLine(l)
	}
	// Compiled in a copy of its own: taps may share t.Guards (mcp-host's sessions all pass
	// one slice), and compiling writes the matchers.
	guards := cloneGuards(t.Guards)
	for i := range guards {
		if err := guards[i].Validate(); err != nil {
			return fail(err) // never run a server unguarded
		}
	}
	if err := ctx.Err(); err != nil {
		return fail(err) // stopped before it started
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = t.Env
	cmd.Stderr = t.Stderr
	cmd.Dir = t.Dir
	cmd.SysProcAttr = t.SysProcAttr
	in, err := cmd.StdinPipe()
	if err != nil {
		return fail(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return fail(err)
	}
	if err := cmd.Start(); err != nil {
		return fail(fmt.Errorf("starting %s: %w", argv[0], err))
	}
	if t.Started != nil {
		t.Started(cmd.Process.Pid)
	}
	group := t.SysProcAttr != nil && t.SysProcAttr.Setpgid
	signal := func(sig syscall.Signal) {
		var err error
		if group {
			err = syscall.Kill(-cmd.Process.Pid, sig)
		} else {
			err = cmd.Process.Signal(sig)
		}
		if err != nil && !groupGone(err) && !errors.Is(err, os.ErrProcessDone) && t.Stderr != nil {
			fmt.Fprintf(t.Stderr, "signaling the server: %v\n", err)
		}
	}
	exited := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		t.recMu.Lock()
		t.canceled = time.Now().UTC()
		t.recMu.Unlock()
		// SIGTERM, then SIGKILL after a grace, to the server's process group: a server that
		// ignores SIGTERM doesn't run on once its client has gone.
		signal(syscall.SIGTERM)
		grace := cmp.Or(t.Grace, tapGrace)
		select {
		case <-exited:
		case <-time.After(grace):
			signal(syscall.SIGKILL)
		}
	})
	defer stop()

	var outMu sync.Mutex
	tr := &Tracker{Server: t.Server, Emit: write}
	toClient := func(b []byte) {
		outMu.Lock()
		_, _ = t.Stdout.Write(b)
		outMu.Unlock()
	}
	sw := &startWatch{t: t, ids: map[string]bool{}}
	go t.relayClient(in, tr, sw, toClient, guards)

	// The server's side: forwarded line by line, responses completing their calls.
	received := func(msgs []Message) {
		sw.received(msgs)
		tr.Received(msgs)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		relayServer(bufio.NewReader(out), tapLineLimit, received, toClient)
	}()
	<-done
	// The server's output has ended. A request the client relay is still forwarding can't be
	// answered (its write fails once Wait closes the pipe); the tracker records it unanswered. The
	// relay isn't waited for: it may be blocked reading a client that keeps its end open.
	werr := cmd.Wait()
	close(exited)
	tr.Close()
	how = endHow(ctx)
	var ee *exec.ExitError
	switch {
	case werr == nil:
		if how == EndExited {
			code = new(int)
		}
		return 0, nil
	case errors.As(werr, &ee):
		if c := ee.ExitCode(); c >= 0 && how == EndExited {
			code = &c
		}
		return ee.ExitCode(), nil
	}
	return 1, werr
}

// startWatch writes a session's started line: when the tap forwards a tools/call, or the server
// answers one of the client's initialize requests (their ids held, at most maxInitIDs).
type startWatch struct {
	t   *Tap
	mu  sync.Mutex
	ids map[string]bool
}

// sent notes the client's messages the tap is about to forward to the server.
func (w *startWatch) sent(msgs []Message) {
	for _, m := range msgs {
		switch {
		case m.Method == "initialize" && m.HasID():
			w.t.recMu.Lock()
			w.t.asked = true
			w.t.recMu.Unlock()
			w.mu.Lock()
			if len(w.ids) < maxInitIDs {
				w.ids[m.Key()] = true
			}
			w.mu.Unlock()
		case m.Method == "tools/call":
			w.t.markStarted(StartedByCall) // before the call's own line
		}
	}
}

// received notes the server's messages: an answer to an initialize started the session.
func (w *startWatch) received(msgs []Message) {
	for _, m := range msgs {
		if !m.IsResponse() {
			continue
		}
		w.mu.Lock()
		answered := w.ids[m.Key()]
		w.mu.Unlock()
		if answered {
			w.t.markStarted(StartedByInitialize)
		}
	}
}

// relayClient forwards the client's side to the server's stdin line by line, answering refused
// calls itself (by guards, the tap's compiled copy), until the client's stdin ends or the server's
// can't be written.
func (t *Tap) relayClient(in io.WriteCloser, tr *Tracker, sw *startWatch, toClient func([]byte), guards []Guard) {
	defer in.Close()
	r := bufio.NewReader(t.Stdin)
	for {
		line, over, err := readLine(r, tapLineLimit)
		if over {
			// A line past the limit is never held whole: answered as invalid, never sent.
			toClient(append(InvalidRequest(nil), '\n'))
			if err != nil {
				return
			}
			continue
		}
		if len(line) > 0 {
			if msgs, batch, ok := parseLine(line); ok {
				if blocked := Check(guards, t.Server, msgs); len(blocked) > 0 {
					tr.Blocked(msgs, blocked)
					if resp := Refusal(msgs, batch, blocked); resp != nil {
						toClient(append(resp, '\n'))
					}
					continue
				}
				sw.sent(msgs)
				tr.Sent(msgs)
			} else if len(bytes.TrimSpace(line)) > 0 {
				// A line that isn't JSON-RPC, or a batch with an element that isn't, could still
				// carry a call the server would run: with guards, it never reaches the server;
				// without, it does, counted unread before it's written (a server that exits on it
				// can't end the record first), so the run is incomplete. Once the record has ended it
				// can't be counted, so it isn't sent.
				if len(guards) > 0 {
					toClient(append(InvalidRequest(line), '\n'))
					continue
				}
				t.recMu.Lock()
				ended := t.ended
				t.unread++
				t.recMu.Unlock()
				if ended {
					return
				}
			}
			if _, werr := in.Write(line); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// parseLine is Parse for one stdio line, refusing one holding a carriage return anywhere but just
// before its newline: JSON reads it as whitespace, while a server reading with universal newlines
// (Python's text streams) splits the line there and may run a message the tap never read.
func parseLine(line []byte) ([]Message, bool, bool) {
	if bytes.IndexByte(bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r")), '\r') >= 0 {
		return nil, false, false
	}
	return Parse(line)
}

// relayServer passes the server's lines to the client, each whole, and gives received the
// messages of each line of at most limit bytes. A longer line is never held whole: what was read
// of it is passed on, then the rest as it comes, unread for calls.
func relayServer(r *bufio.Reader, limit int, received func([]Message), toClient func([]byte)) {
	var line []byte
	over := false
	for {
		chunk, err := r.ReadSlice('\n')
		switch {
		case over:
			if len(chunk) > 0 {
				toClient(append([]byte(nil), chunk...))
			}
		case len(line)+len(chunk) > limit:
			over = true
			if len(line) > 0 {
				toClient(line)
			}
			toClient(append([]byte(nil), chunk...))
			line = nil
		default:
			line = append(line, chunk...)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if !over && len(line) > 0 {
			if msgs, _, ok := Parse(line); ok {
				received(msgs)
			}
			toClient(line)
		}
		line, over = nil, false
		if err != nil {
			return
		}
	}
}

// tapLineLimit is the longest line the tap holds to check: a longer client line is refused, a
// longer server line passed on in pieces, unread.
const tapLineLimit = 32 << 20

// readLine reads one line (its newline kept) of at most limit bytes; over reports a longer one,
// whose rest up to its newline is read and dropped, so the next line starts clean.
func readLine(r *bufio.Reader, limit int) (line []byte, over bool, err error) {
	for {
		chunk, err := r.ReadSlice('\n')
		if !over {
			if len(line)+len(chunk) > limit {
				over, line = true, nil
			} else {
				line = append(line, chunk...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return line, over, err
	}
}
