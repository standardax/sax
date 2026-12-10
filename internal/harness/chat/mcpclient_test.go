package chat

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/harness/lineio"
	"github.com/standardax/sax/internal/sandbox"
)

// rawExec runs serve as the server's session: its requests in, its lines out.
type rawExec struct {
	serve func(in *bufio.Scanner, out io.Writer)
}

func (r rawExec) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	sc := bufio.NewScanner(opt.StdinStream)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	r.serve(sc, opt.Stdout)
	return sandbox.ExecResult{}, nil
}

type rawMsg struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Cursor string `json:"cursor"`
	} `json:"params"`
	Result json.RawMessage `json:"result"`
}

// answer writes a response.
func answer(out io.Writer, id json.RawMessage, result any) {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	out.Write(append(b, '\n'))
}

// serveWith answers initialize and passes every other request to f.
func serveWith(f func(m rawMsg, sc *bufio.Scanner, out io.Writer)) rawExec {
	return rawExec{serve: func(sc *bufio.Scanner, out io.Writer) {
		for sc.Scan() {
			var m rawMsg
			if json.Unmarshal(sc.Bytes(), &m) != nil || len(m.ID) == 0 {
				continue
			}
			if m.Method == "initialize" {
				answer(out, m.ID, map[string]any{"protocolVersion": protocolVersion})
				continue
			}
			f(m, sc, out)
		}
	}}
}

// tools/list's pages are all read, in order; a server still paging at maxToolPages is refused.
func TestToolsListPagination(t *testing.T) {
	paged := serveWith(func(m rawMsg, _ *bufio.Scanner, out io.Writer) {
		n := 0
		fmt.Sscan(strings.TrimPrefix(m.Params.Cursor, "p"), &n)
		res := map[string]any{"tools": []mcpTool{{Name: fmt.Sprintf("t%d", n)}}}
		if n < 2 {
			res["nextCursor"] = fmt.Sprintf("p%d", n+1)
		}
		answer(out, m.ID, res)
	})
	c, err := dial(context.Background(), paged, Server{Name: "s", Argv: []string{"s"}}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	var names []string
	for _, tl := range c.tools {
		names = append(names, tl.Name)
	}
	if strings.Join(names, ",") != "t0,t1,t2" {
		t.Errorf("tools %v", names)
	}
	endless := serveWith(func(m rawMsg, _ *bufio.Scanner, out io.Writer) {
		answer(out, m.ID, map[string]any{"tools": []mcpTool{}, "nextCursor": "again"})
	})
	if _, err := dial(context.Background(), endless, Server{Name: "s", Argv: []string{"s"}}, 5*time.Second); err == nil || !strings.Contains(err.Error(), "still more after 100 pages") {
		t.Errorf("endless paging: %v", err)
	}
}

// The server's ping is answered while it waits for the answer, before it answers initialize.
func TestPingAnswered(t *testing.T) {
	ex := rawExec{serve: func(sc *bufio.Scanner, out io.Writer) {
		for sc.Scan() {
			var m rawMsg
			if json.Unmarshal(sc.Bytes(), &m) != nil {
				continue
			}
			switch m.Method {
			case "initialize":
				out.Write([]byte(`{"jsonrpc":"2.0","id":"p1","method":"ping"}` + "\n"))
				if !sc.Scan() || !strings.Contains(sc.Text(), `"id":"p1"`) || !strings.Contains(sc.Text(), `"result":{}`) {
					return // no answer to the ping: initialize goes unanswered
				}
				answer(out, m.ID, map[string]any{"protocolVersion": protocolVersion})
			case "tools/list":
				answer(out, m.ID, map[string]any{"tools": []mcpTool{}})
			}
		}
	}}
	c, err := dial(context.Background(), ex, Server{Name: "s", Argv: []string{"s"}}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.close()
}

// A response past lineio.MaxLine fails its call at once, not at the call's timeout; a
// call nobody answers fails at its timeout.
func TestOversizedResponseAndTimeout(t *testing.T) {
	ex := serveWith(func(m rawMsg, _ *bufio.Scanner, out io.Writer) {
		switch m.Method {
		case "tools/list":
			answer(out, m.ID, map[string]any{"tools": []mcpTool{{Name: "big"}}})
		case "tools/call":
			if string(m.ID) == "3" { // the first call: initialize is 1, tools/list 2
				w := bufio.NewWriter(out)
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"`, m.ID)
				w.WriteString(strings.Repeat("x", lineio.MaxLine+10))
				w.WriteString(`"}]}}` + "\n")
				w.Flush()
			}
			// id 4 and later: never answered
		}
	})
	c, err := dial(context.Background(), ex, Server{Name: "s", Argv: []string{"s"}}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	start := time.Now()
	if _, err := c.call(context.Background(), "tools/call", map[string]any{"name": "big"}, time.Minute); err == nil || !strings.Contains(err.Error(), "exceeded 32 MiB") {
		t.Errorf("oversized: %v", err)
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("oversized response took %s", d)
	}
	if _, err := c.call(context.Background(), "tools/call", map[string]any{"name": "big"}, 200*time.Millisecond); err == nil || !strings.Contains(err.Error(), "no answer within 200ms") {
		t.Errorf("unanswered: %v", err)
	}
}

// A server flooding requests whose answers it never reads doesn't start a goroutine for each.
func TestServerRequestFloodBounded(t *testing.T) {
	flooded, stop := make(chan struct{}), make(chan struct{})
	defer close(stop)
	ex := serveWith(func(m rawMsg, sc *bufio.Scanner, out io.Writer) {
		if m.Method != "tools/list" {
			return
		}
		answer(out, m.ID, map[string]any{"tools": []mcpTool{}})
		var b strings.Builder
		for i := 0; i < 2000; i++ {
			fmt.Fprintf(&b, `{"jsonrpc":"2.0","id":"p%d","method":"ping","params":{"pad":"%s"}}`+"\n", i, strings.Repeat("x", 100))
		}
		out.Write([]byte(b.String()))
		close(flooded)
		<-stop // never reads again
	})
	before := runtime.NumGoroutine()
	c, err := dial(context.Background(), ex, Server{Name: "s", Argv: []string{"s"}}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	<-flooded
	time.Sleep(200 * time.Millisecond)
	if n := runtime.NumGoroutine() - before; n > 100 {
		t.Errorf("%d more goroutines after 2,000 unanswered pings", n)
	}
	c.cancel()
}

// A server that stops reading its stdin can't hold a call past its timeout: the write itself is
// bounded, and the session is closed (a half-written line can't be taken back).
func TestBlockedWriteBoundedByTheCallsTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("-short: waits out the call's real timeout; the full job runs it")
	}
	stop := make(chan struct{})
	defer close(stop)
	ex := serveWith(func(m rawMsg, _ *bufio.Scanner, out io.Writer) {
		switch m.Method {
		case "tools/list":
			answer(out, m.ID, map[string]any{"tools": []mcpTool{{Name: "t"}}})
		case "tools/call":
			<-stop // stops reading its stdin
		}
	})
	c, err := dial(context.Background(), ex, Server{Name: "s", Argv: []string{"s"}}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	go c.call(context.Background(), "tools/call", map[string]any{"name": "t"}, time.Minute) // read, never answered
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	_, err = c.call(context.Background(), "tools/call", map[string]any{"name": "t"}, 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "didn't read its input within 300ms") {
		t.Errorf("blocked write: %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the blocked write held the call %s", d)
	}
	if _, err := c.call(context.Background(), "tools/list", nil, time.Second); err == nil {
		t.Error("the session wasn't closed after a write was given up on")
	}
}

// failingExec is a session whose command can't run at all.
type failingExec struct{}

func (failingExec) Exec(context.Context, []string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, errors.New("boom")
}

// A server whose command can't run fails initialize with one message, however the call learns of
// it (the session already over, or its write refused): it used to depend on timing (item 70).
func TestMCPStartErrorIsOneMessage(t *testing.T) {
	const want = "initialize: the MCP server s isn't running: its session couldn't run: boom"
	for range 500 {
		if _, err := dial(context.Background(), failingExec{}, Server{Name: "s", Argv: []string{"s"}}, 5*time.Second); err == nil || err.Error() != want {
			t.Fatalf("dial: %v, want %q", err, want)
		}
	}
}

// A call to a server whose session has ended gets one message whichever way it finds out: the
// session already over, its write refused by the closed stdin, or its answer never coming.
func TestEndedSessionIsOneMessage(t *testing.T) {
	const want = "tools/call: the MCP server s isn't running: its session ended"
	// served is a session that answers initialize and tools/list, reads `reads` more lines, and ends.
	served := func(reads int) *conn {
		t.Helper()
		ex := rawExec{serve: func(sc *bufio.Scanner, out io.Writer) {
			for sc.Scan() {
				var m rawMsg
				if json.Unmarshal(sc.Bytes(), &m) != nil || len(m.ID) == 0 {
					continue
				}
				switch m.Method {
				case "initialize":
					answer(out, m.ID, map[string]any{"protocolVersion": protocolVersion})
				case "tools/list":
					answer(out, m.ID, map[string]any{"tools": []mcpTool{{Name: "t"}}})
					for range reads {
						sc.Scan()
					}
					return
				}
			}
		}}
		c, err := dial(context.Background(), ex, Server{Name: "s", Argv: []string{"s"}}, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.close)
		return c
	}
	call := func(c *conn) string {
		_, err := c.call(context.Background(), "tools/call", map[string]any{"name": "t"}, 5*time.Second)
		if err == nil {
			return "<nil>"
		}
		return err.Error()
	}

	// Over before the call: the session ends right after tools/list, and the call waits for it.
	c := served(0)
	<-c.done
	if got := call(c); got != want {
		t.Errorf("already over: %q", got)
	}

	// No answer: the server reads tools/call (the write succeeds), then its session ends.
	c = served(1)
	if got := call(c); got != want {
		t.Errorf("never answered: %q", got)
	}

	// Write refused: stdin is closed with the session's end, which the reader hasn't seen yet
	// (the window between the two pipes closing, held open here).
	inR, inW := io.Pipe()
	end := errors.New("its session ended")
	c = &conn{server: "s", in: inW, pending: map[int64]chan rpcResponse{}, done: make(chan struct{}), exitErr: end,
		cancel: func() {}, replies: make(chan any, 1)}
	_ = inR.CloseWithError(end)
	if got := call(c); got != want {
		t.Errorf("write refused: %q", got)
	}
}
