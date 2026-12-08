package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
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

// ProxyVars are the variables that route a process through the proxy and trust its CA (NODE_OPTIONS
// loads the images' preload that gives every Node http agent the proxy settings): mcp-host sets
// them for its server from HostConfig.ProxyEnv, over any the sidecar's own environment has.
var ProxyVars = []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy", "NO_PROXY", "no_proxy",
	"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO", "NODE_USE_ENV_PROXY", "NODE_OPTIONS"}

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
	Server string
	Guards []Guard   // the server's tool guards
	Env    []string  // the server's environment (ChildEnv)
	Record io.Writer // where Lines go (nil: nowhere)
	// Redact, if set, is applied to each call's arguments and result before it's recorded
	// (Tracker.Redact). The runner applies its redactor again when it reads the record.
	Redact func([]byte) []byte

	Stdin          io.Reader
	Stdout, Stderr io.Writer

	// Dir is the server's working directory ("": the tap's).
	Dir string
	// SysProcAttr, if set, is the server's (mcp-host's: its own process group, run as the
	// sidecar's unprivileged user).
	SysProcAttr *syscall.SysProcAttr
	// Started, if set, is told the server's pid once it runs.
	Started func(pid int)
}

// Run starts argv and relays until the server exits, returning its exit code.
func (t *Tap) Run(ctx context.Context, argv []string) (int, error) {
	if len(argv) == 0 {
		return 1, errors.New("no server command")
	}
	// The record's lines, and its end line, written however the session ends (ParseLines): a
	// record with no end, or an end counting lines it couldn't write, makes the run incomplete.
	var recMu sync.Mutex
	var lost int
	var lostErr string
	ended := false
	write := func(l Line) {
		if t.Record == nil {
			return
		}
		recMu.Lock()
		defer recMu.Unlock()
		if ended {
			return // after the session's end nothing reads it: the runner reads once sessions stop
		}
		b, err := json.Marshal(l)
		if err == nil {
			_, err = t.Record.Write(append(b, '\n'))
		}
		if err != nil {
			lost++
			if lostErr == "" {
				lostErr = err.Error()
			}
		}
	}
	defer func() {
		recMu.Lock()
		defer recMu.Unlock()
		if t.Record != nil && !ended {
			// A failed write leaves no end line: ParseLines reads that as incomplete too.
			b, _ := json.Marshal(Line{T: time.Now().UTC(), End: &SessionEnd{Lost: lost, Error: lostErr}})
			_, _ = t.Record.Write(append(b, '\n'))
		}
		ended = true
	}()
	for i := range t.Guards {
		if err := t.Guards[i].Validate(); err != nil {
			return 1, err // never run a server unguarded
		}
	}
	if err := ctx.Err(); err != nil {
		return 1, err // stopped before it started
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = t.Env
	cmd.Stderr = t.Stderr
	cmd.Dir = t.Dir
	cmd.SysProcAttr = t.SysProcAttr
	in, err := cmd.StdinPipe()
	if err != nil {
		return 1, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return 1, err
	}
	if err := cmd.Start(); err != nil {
		return 1, fmt.Errorf("starting %s: %w", argv[0], err)
	}
	if t.Started != nil {
		t.Started(cmd.Process.Pid)
	}
	stop := context.AfterFunc(ctx, func() { _ = cmd.Process.Signal(syscall.SIGTERM) })
	defer stop()

	var outMu sync.Mutex
	tr := &Tracker{Server: t.Server, Redact: t.Redact, Emit: write}
	toClient := func(b []byte) {
		outMu.Lock()
		_, _ = t.Stdout.Write(b)
		outMu.Unlock()
	}

	// The client's side: forwarded line by line, refused calls answered here.
	go func() {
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
				if msgs, batch, ok := Parse(line); ok {
					if blocked := Check(t.Guards, t.Server, msgs); len(blocked) > 0 {
						tr.Blocked(msgs, blocked)
						if resp := Refusal(msgs, batch, blocked); resp != nil {
							toClient(append(resp, '\n'))
						}
						continue
					}
					tr.Sent(msgs)
				} else if len(t.Guards) > 0 && len(bytes.TrimSpace(line)) > 0 {
					// A line that isn't JSON-RPC, or a batch with an element that isn't, could still
					// carry a call the server would run: with guards, it never reaches the server.
					toClient(append(InvalidRequest(line), '\n'))
					continue
				}
				if _, werr := in.Write(line); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	// The server's side: forwarded line by line, responses completing their calls.
	done := make(chan struct{})
	go func() {
		defer close(done)
		relayServer(bufio.NewReader(out), tapLineLimit, tr.Received, toClient)
	}()
	<-done
	// The server's output has ended. A request the client relay is still forwarding can't be
	// answered (its write fails once Wait closes the pipe); the tracker records it unanswered. The
	// relay isn't waited for: it may be blocked reading a client that keeps its end open.
	werr := cmd.Wait()
	tr.Close()
	var ee *exec.ExitError
	switch {
	case werr == nil:
		return 0, nil
	case errors.As(werr, &ee):
		return ee.ExitCode(), nil
	}
	return 1, werr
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
