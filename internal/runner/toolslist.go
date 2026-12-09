package runner

// sax's own tools/list (Spec.ListTools): before the first turn, the runner lists a remote MCP
// server's tools itself, from the agent's container through the run's proxy, so the exchange is
// recorded, guarded and capped as the agent's traffic is. It runs sax-mcp-tap's bridge
// (sandbox.MCPTapPath --remote) there and speaks JSON-RPC to it over the exec's stdin and stdout.
// The headers it gives the bridge carry the credential's placeholder (mcpHeader), never its real
// value: the proxy swaps the real value in where the credential's placement and scope allow, as
// it does for the agent. Nothing it does fails the run: what went wrong is one note.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/standardax/sax/internal/mcptool"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// listCallTimeout bounds each call's answer, listTimeout the whole exchange, and listEndWait how
// long the bridge has to end its session once its stdin closes (its DELETE has 5s) before the
// agent's container's processes are killed: nothing of the agent's runs yet.
var (
	listCallTimeout = 20 * time.Second
	listTimeout     = 60 * time.Second
	listEndWait     = 10 * time.Second
)

// listToolsName is the --server name the bridge is started with (it records nothing for a remote
// server; the name is only its label).
const listToolsName = "sax-tools-list"

// listsTools reports whether this run lists Spec.ListTools' tools itself: not a fix run's replay
// (its cassette answers), a reference run, or a keyless one (whose placeholders are never swapped,
// and whose requests are capped for the agent), and only when the server's credential, if it
// names one, was given at Start. That last check is the boundary: every declared credential is in
// the proxy's config (Handover gives it later), so the proxy would swap one the agent wasn't given.
func (r *run) listsTools() (bool, string) {
	s := r.spec.ListTools
	switch {
	case s == nil:
		return false, ""
	case r.spec.Replay != nil:
		return false, "a fix run's replay answers its requests"
	case r.spec.Reference:
		return false, "a reference run"
	case r.spec.Keyless:
		return false, "a keyless run"
	case s.Local() || len(s.Cmd) > 0:
		return false, "the server isn't remote"
	case s.Credential != "" && !r.given[s.Credential]:
		return false, "its credential " + s.Credential + " wasn't given"
	}
	if _, err := mcpEndpoint(s.URL); err != nil {
		return false, err.Error()
	}
	return true, ""
}

// listTools makes sax's own tools/list exchange in sb, keeps the pages it read in the record
// (Record.ToolsList), then marks the requests made until then as made before the first turn
// (markPrepared). It never fails the run.
func (r *run) listTools(sb sandbox.Instance) {
	ok, why := r.listsTools()
	if !ok {
		if why != "" {
			r.notes = append(r.notes, "sax didn't list the MCP server's tools itself: "+why)
		}
		return
	}
	s := r.spec.ListTools
	header, err := r.mcpHeader(*s)
	if err != nil {
		r.notes = append(r.notes, "sax didn't list the MCP server's tools itself: "+string(r.redact([]byte(err.Error()))))
		return
	}
	before := len(r.linesSoFar()) // Prepare's and the pre-flight's: never the listing's guard
	l, err := r.runToolsList(sb, listToolsArgv(s.URL, header))
	lines := r.markPrepared(sb)
	l.URL = s.URL
	host := ""
	if u, err := url.Parse(s.URL); err == nil {
		host = u.Hostname()
	}
	if err != nil {
		why := cleanNote(string(r.redact([]byte(err.Error()))))
		// The bridge makes a JSON-RPC error of the proxy's 403: a guard that blocked the call is named.
		if re := (*rpcError)(nil); errors.As(err, &re) {
			if g := blockedGuard(lines[min(before, len(lines)):], host); g != "" {
				why = cleanNote(fmt.Sprintf("%s: blocked by the proxy guard %q", re.method, string(r.redact([]byte(g)))))
			}
		}
		if l.relisting {
			l.RelistFailed = why
		} else {
			l.Partial = why
		}
		r.notes = append(r.notes, "sax's own tools/list of the MCP server, through the proxy before the first turn, didn't finish: "+why)
	} else {
		r.notes = append(r.notes, fmt.Sprintf("sax listed the MCP server's tools itself, through the proxy before the first turn (%d page(s)): its requests are in the turn %q", len(l.Pages), prepareTurn))
	}
	// Redacted as the proxy redacts a recorded answer, at the server's host, slots included (the
	// record's save pass then adds values only, as for the recorded requests).
	for i, p := range l.Pages {
		l.Pages[i] = r.redactor().JSONAt(p, host)
	}
	if l.Relisted != nil {
		l.Relisted = r.redactor().JSONAt(l.Relisted, host)
	}
	r.rec.ToolsList = &l.ToolsList
}

// listToolsArgv is the bridge's command line: the server's URL and each header, the placeholder
// in it. --header=… keeps a value starting with "-" a value.
func listToolsArgv(url string, header map[string]string) []string {
	argv := []string{sandbox.MCPTapPath, "--server", listToolsName, "--remote", url}
	for _, k := range sortedKeys(header) {
		argv = append(argv, "--header="+k+": "+header[k])
	}
	return argv
}

// runToolsList drives the bridge in sb: initialize, notifications/initialized, tools/list page by
// page (mcptool.Cursors), then the first page once more (the order check reads two listings). It
// returns what it read, and why it stopped short. The exchange's deadline closes the bridge's
// stdin, so a write the bridge never reads can't hang it; once the exchange ends, the bridge's
// stdout is drained until it exits, so it can't block writing it.
func (r *run) runToolsList(sb sandbox.Instance, argv []string) (*listed, error) {
	ctx, cancel := context.WithTimeout(r.ctx, listTimeout)
	defer cancel()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	stopWrites := context.AfterFunc(ctx, func() { _ = inR.CloseWithError(fmt.Errorf("no answer within %s", listTimeout)) })
	defer stopWrites()
	done := make(chan struct{})
	var exitErr error
	go func() {
		defer close(done)
		res, err := sb.Exec(context.WithoutCancel(r.ctx), argv, sandbox.ExecOptions{StdinStream: inR, Stdout: outW})
		switch {
		case err != nil:
			exitErr = fmt.Errorf("the relay couldn't run: %v", err)
		case res.ExitCode != 0:
			exitErr = fmt.Errorf("the relay exited %d", res.ExitCode)
		default:
			exitErr = errors.New("the relay ended")
		}
		_ = inR.CloseWithError(exitErr)
		_ = outW.CloseWithError(exitErr)
	}()
	msgs := make(chan []byte)
	readErr := make(chan error, 1)
	stop := make(chan struct{})
	go func() { readErr <- readListLines(outR, msgs, stop) }()
	c := &listClient{ctx: ctx, in: inW, msgs: msgs, readErr: readErr, done: done, exitErr: &exitErr}
	err := c.list()
	close(stop)     // the reader drains what the bridge still writes
	_ = inW.Close() // the bridge ends its session and exits
	select {
	case <-done:
	case <-time.After(listEndWait):
		kctx, kcancel := context.WithTimeout(r.detached(), 30*time.Second)
		_ = sb.KillProcesses(kctx)
		kcancel()
		select {
		case <-done:
		case <-time.After(listEndWait):
			r.notes = append(r.notes, "sax's own tools/list: the relay didn't end once killed")
		}
	}
	_ = outR.CloseWithError(errors.New("listing done")) // the reader's goroutine ends
	return &c.got, err
}

// readListLines sends each line of r to msgs, a line over mcptool.PageMaxBytes dropped whole,
// until r ends; once stop is closed it drops the rest of r.
func readListLines(r io.Reader, msgs chan<- []byte, stop <-chan struct{}) error {
	defer close(msgs)
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		var line []byte
		over := false
		for {
			chunk, isPrefix, err := br.ReadLine()
			if !over {
				if len(line)+len(chunk) > mcptool.PageMaxBytes {
					over, line = true, nil
				} else {
					line = append(line, chunk...)
				}
			}
			if err != nil {
				return err
			}
			if !isPrefix {
				break
			}
		}
		if !over && len(bytes.TrimSpace(line)) > 0 {
			select {
			case msgs <- line:
			case <-stop:
				_, err := io.Copy(io.Discard, br) // the bridge never blocks writing what no one reads
				return err
			}
		}
	}
}

// listClient is sax's side of the bridge's stdio session.
type listClient struct {
	ctx     context.Context
	in      io.Writer
	msgs    <-chan []byte
	readErr <-chan error
	done    <-chan struct{}
	exitErr *error
	next    int64
	bytes   int
	got     listed
}

// listed is what the exchange read: the pages, the first page listed again, and whether it was
// listing that again when it stopped.
type listed struct {
	rec.ToolsList
	relisting bool
}

// send writes one message, built by json.Marshal.
func (c *listClient) send(msg map[string]any) error {
	msg["jsonrpc"] = "2.0"
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if _, err := c.in.Write(append(b, '\n')); err != nil {
		return c.ended(err)
	}
	return nil
}

// ended is why the session ended: the relay's exit, once it's known.
func (c *listClient) ended(err error) error {
	select {
	case <-c.done:
		return *c.exitErr
	default:
		return err
	}
}

// call sends a request and waits for its answer (matched by id; notifications and the server's
// own requests skipped): its result, or why there's none.
func (c *listClient) call(method string, params any) (json.RawMessage, error) {
	c.next++
	id := c.next
	if err := c.send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	t := time.NewTimer(listCallTimeout)
	defer t.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return nil, fmt.Errorf("%s: no answer within %s", method, listTimeout)
		case <-t.C:
			return nil, fmt.Errorf("%s: no answer within %s", method, listCallTimeout)
		case line, ok := <-c.msgs:
			if !ok {
				return nil, fmt.Errorf("%s: %w", method, c.ended(<-c.readErr))
			}
			c.bytes += len(line) // every line the bridge printed, the server's own messages too
			if c.bytes > mcptool.ListMaxBytes {
				return nil, fmt.Errorf("%s: the answers passed %d MiB", method, mcptool.ListMaxBytes>>20)
			}
			var m struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Code int `json:"code"`
				} `json:"error"`
			}
			if json.Unmarshal(line, &m) != nil || m.Method != "" {
				continue
			}
			var got int64
			if json.Unmarshal(m.ID, &got) != nil || got != id {
				continue
			}
			if m.Error != nil {
				// The code only: the bridge's message for an HTTP failure carries the server's body.
				return nil, &rpcError{method: method, code: m.Error.Code}
			}
			if len(m.Result) == 0 || string(m.Result) == "null" {
				return nil, fmt.Errorf("%s: an answer with no result", method)
			}
			return m.Result, nil
		}
	}
}

// rpcError is a JSON-RPC error answer to a call: its code only.
type rpcError struct {
	method string
	code   int
}

func (e *rpcError) Error() string { return fmt.Sprintf("%s: JSON-RPC error %d", e.method, e.code) }

// blockedGuard is the guard that blocked the last POST to host among the proxy's lines (the last
// GET when there's no POST: a legacy SSE server's), "" when that request wasn't blocked. A DELETE
// (the bridge ending its session) is never it.
func blockedGuard(lines []proxy.Line, host string) string {
	for _, method := range []string{"POST", "GET"} {
		for i := len(lines) - 1; i >= 0; i-- {
			q := lines[i].Request
			if u, err := url.Parse(q.URL); q.Method == method && err == nil && host != "" && strings.EqualFold(u.Hostname(), host) {
				return q.Blocked
			}
		}
	}
	return ""
}

// list runs the exchange, keeping each page's result and the first page's again in c.got.
func (c *listClient) list() error {
	if _, err := c.call("initialize", map[string]any{"protocolVersion": listProtocol, "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "sax", "version": "1"}}); err != nil {
		return err
	}
	if err := c.send(map[string]any{"method": "notifications/initialized"}); err != nil {
		return fmt.Errorf("notifications/initialized: %w", err)
	}
	var cursors mcptool.Cursors
	cursor := ""
	for {
		res, err := c.call("tools/list", listParams{Cursor: cursor})
		if err != nil {
			return err
		}
		p, ok := mcptool.ReadPage(res)
		if !ok {
			return errors.New("tools/list: a result without a tools array")
		}
		c.got.Pages = append(c.got.Pages, res)
		var stop string
		if cursor, stop = cursors.Next(p); stop != "" {
			return errors.New("tools/list: " + stop)
		}
		if cursor == "" {
			break
		}
	}
	// The whole list: the first page once more, for the order check.
	c.got.relisting = true
	res, err := c.call("tools/list", listParams{})
	if err != nil {
		return err
	}
	if _, ok := mcptool.ReadPage(res); !ok {
		return errors.New("tools/list: a result without a tools array")
	}
	c.got.Relisted = res
	return nil
}

// listParams are tools/list's params: a cursor after the first page.
type listParams struct {
	Cursor string `json:"cursor,omitempty"`
}

// listProtocol is the version sax's initialize offers: the newest handshake-era one (the probe's
// MCPFallback).
const listProtocol = "2025-11-25"

// cleanNote keeps a note one short line of printable text.
func cleanNote(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

// linesSoFar is the proxy's lines written so far (nil when they can't be read).
func (r *run) linesSoFar() []proxy.Line {
	if r.sb == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.detached(), 30*time.Second)
	defer cancel()
	lines, err := r.proxyLines(ctx)
	if err != nil {
		return nil
	}
	return lines
}

// markPrepared marks every request made until now as made before the first turn: the sandbox's
// clock, read once the relay ended, is prepareMark, and a request that arrived at the proxy before
// it (the proxy stamps each line with its arrival, on that clock) is prepare's, even one the proxy
// records later. Nothing of the agent's runs yet. When the clock can't be read, the latest time
// among the lines recorded so far stands in for it, and a note says a later one may be in the
// first turn. It returns the lines it read (nil when it read none).
func (r *run) markPrepared(sb sandbox.Instance) []proxy.Line {
	var latest time.Time
	lines := r.linesSoFar()
	for _, l := range lines {
		if l.T.After(latest) {
			latest = l.T
		}
	}
	// A reading is taken only when it's plausible: not before a line already recorded, nor past
	// the host's clock (the measured skew allowed, and a few seconds), so a planted date can't
	// make the agent's requests prepare's.
	skew := time.Duration(0)
	if r.skewRead {
		skew = r.skewStart
	}
	if at, ok := r.sandboxNow(sb); ok && !at.Before(latest) && !at.After(time.Now().Add(skew+5*time.Second)) {
		r.prepareMark = at
		return lines
	}
	r.notes = append(r.notes, "sax's own tools/list: the sandbox's clock couldn't be read, so a request of its the proxy recorded late may be in the first turn")
	r.prepareMark = latest
	return lines
}
