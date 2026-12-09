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
	"strings"
	"time"
	"unicode"

	"github.com/standardax/sax/internal/sandbox"
)

// The bounds of sax's own tools/list, the static probe's (internal/probe): pages, bytes a line and
// in all, and a cursor's length.
const (
	listMaxPages  = 10
	listMaxLine   = 4 << 20
	listMaxBytes  = 8 << 20
	listMaxCursor = 2 << 10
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

// listTools makes sax's own tools/list exchange in sb, then marks every request the proxy has
// recorded so far as made before the first turn (prepareMark). It never fails the run.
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
	argv := listToolsArgv(s.URL, header)
	sent, pages, err := r.runToolsList(sb, argv)
	switch {
	case err != nil:
		r.notes = append(r.notes, "sax's own tools/list of the MCP server, through the proxy before the first turn, didn't finish: "+cleanNote(string(r.redact([]byte(err.Error())))))
	default:
		r.notes = append(r.notes, fmt.Sprintf("sax listed the MCP server's tools itself, through the proxy before the first turn (%d page(s)): its requests are in the turn %q", pages, prepareTurn))
	}
	r.markPrepared(sent)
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
// page (each cursor the one before named, within the bounds), then the first page once more (the
// order check reads two listings). It returns how many messages it sent and the pages read.
func (r *run) runToolsList(sb sandbox.Instance, argv []string) (sent, pages int, err error) {
	ctx, cancel := context.WithTimeout(r.ctx, listTimeout)
	defer cancel()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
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
	defer close(stop) // a reader waiting to hand over a line no call takes ends
	go func() { readErr <- readListLines(outR, msgs, stop) }()
	c := &listClient{ctx: ctx, in: inW, msgs: msgs, readErr: readErr, done: done, exitErr: &exitErr}
	pages, err = c.list()
	sent = c.sent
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
	return sent, pages, err
}

// readListLines sends each line of r to msgs, a line over listMaxLine dropped whole, until r ends.
func readListLines(r io.Reader, msgs chan<- []byte, stop <-chan struct{}) error {
	defer close(msgs)
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		var line []byte
		over := false
		for {
			chunk, isPrefix, err := br.ReadLine()
			if !over {
				if len(line)+len(chunk) > listMaxLine {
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
				return errors.New("listing done")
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
	sent    int
	bytes   int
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
	c.sent++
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
			c.bytes += len(line)
			if c.bytes > listMaxBytes {
				return nil, fmt.Errorf("%s: the answers passed %d MiB", method, listMaxBytes>>20)
			}
			if m.Error != nil {
				// The code only: the bridge's message for an HTTP failure carries the server's body.
				return nil, fmt.Errorf("%s: JSON-RPC error %d", method, m.Error.Code)
			}
			if len(m.Result) == 0 || string(m.Result) == "null" {
				return nil, fmt.Errorf("%s: an answer with no result", method)
			}
			return m.Result, nil
		}
	}
}

// list runs the exchange and returns how many pages it read.
func (c *listClient) list() (int, error) {
	if _, err := c.call("initialize", map[string]any{"protocolVersion": listProtocol, "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "sax", "version": "1"}}); err != nil {
		return 0, err
	}
	if err := c.send(map[string]any{"method": "notifications/initialized"}); err != nil {
		return 0, fmt.Errorf("notifications/initialized: %w", err)
	}
	seen := map[string]bool{}
	cursor, pages := "", 0
	for {
		res, err := c.call("tools/list", listParams{Cursor: cursor})
		if err != nil {
			return pages, err
		}
		var page struct {
			Tools      []json.RawMessage `json:"tools"`
			NextCursor json.RawMessage   `json:"nextCursor"`
		}
		if json.Unmarshal(res, &page) != nil || page.Tools == nil {
			return pages, errors.New("tools/list: a result without a tools array")
		}
		pages++
		next := ""
		if n := bytes.TrimSpace(page.NextCursor); len(n) > 0 && string(n) != "null" {
			if json.Unmarshal(n, &next) != nil {
				return pages, errors.New("tools/list: a nextCursor that isn't a string")
			}
		}
		switch {
		case next == "":
			// The whole list: the first page once more, for the order check.
			if _, err := c.call("tools/list", listParams{}); err != nil {
				return pages, err
			}
			return pages, nil
		case len(next) > listMaxCursor || strings.IndexFunc(next, unicode.IsControl) >= 0:
			return pages, fmt.Errorf("tools/list: a cursor over %d KiB or with control characters", listMaxCursor>>10)
		case seen[next]:
			return pages, errors.New("tools/list: the server sent a cursor again")
		case pages >= listMaxPages:
			return pages, fmt.Errorf("tools/list: still more after %d pages", listMaxPages)
		}
		seen[next], cursor = true, next
	}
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

// markPrepared marks the requests the proxy recorded up to now, sax's own tools/list's among
// them, as made before the first turn: the latest one's time, on the sandbox's clock the proxy
// stamps them with (never the host's, which may be off it by less than the skew corrected), is
// prepareMark. The lines are read until the exchange's are in (a line is written as its request
// ends), or for up to 3s.
func (r *run) markPrepared(sent int) {
	if r.sb == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.detached(), 30*time.Second)
	defer cancel()
	deadline := time.Now().Add(3 * time.Second)
	last := -1
	for {
		lines, err := r.proxyLines(ctx)
		if err != nil {
			return
		}
		n := 0
		var mark time.Time
		for _, l := range lines {
			if l.T.After(mark) {
				mark = l.T
			}
			if l.Request.URL != "" && sameEndpoint(l.Request.URL, r.spec.ListTools.URL) {
				n++
			}
		}
		late := time.Now().After(deadline)
		if (n >= sent && len(lines) == last) || late {
			if n < sent {
				r.notes = append(r.notes, fmt.Sprintf("sax's own tools/list: %d of its %d requests were in the proxy's record when the first turn began; any later one is in the first turn", n, sent))
			}
			if !mark.IsZero() {
				r.prepareMark = mark
			}
			return
		}
		last = len(lines)
		time.Sleep(100 * time.Millisecond)
	}
}

// sameEndpoint reports whether a recorded request's URL is the server's endpoint (its query and
// fragment aside).
func sameEndpoint(got, want string) bool {
	cut := func(s string) string {
		s, _, _ = strings.Cut(s, "#")
		s, _, _ = strings.Cut(s, "?")
		return strings.TrimSuffix(s, "/")
	}
	return strings.EqualFold(cut(got), cut(want))
}
