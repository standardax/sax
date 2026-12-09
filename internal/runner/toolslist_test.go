package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
)

// relayInstance stands in for the agent's container: an Exec of the relay plays an MCP server
// over the exec's stdio, and records the command line and every message sax sent.
type relayInstance struct {
	sandboxtest.Fake
	mu     sync.Mutex
	argv   [][]string
	stdin  []string
	pages  int    // how many pages the server's list has
	reply  string // "error": initialize answers a JSON-RPC error; "hang": nothing is answered; "nodrain": stdin is never read
	killed bool
	kill   chan struct{} // closed by KillProcesses (nil: none made)
	// late, when set, is a line the proxy writes only once the first turn began (a request of the
	// relay's still in flight when it ended), arriving as the relay ended.
	late    bool
	endedAt time.Time
	turned  bool
	noDate  bool         // the sandbox's clock can't be read
	future  bool         // the sandbox's date prints a time far ahead (a planted date)
	echo    string       // a value the server's tool description carries, raw and \u-escaped
	lines   []proxy.Line // the proxy's lines once the relay ended (nil: none)
	pre     []proxy.Line // the proxy's lines before the relay ran (Prepare's)
}

func (i *relayInstance) KillProcesses(context.Context) error {
	i.mu.Lock()
	i.killed = true
	if i.kill != nil {
		select {
		case <-i.kill:
		default:
			close(i.kill)
		}
	}
	i.mu.Unlock()
	return nil
}

func (i *relayInstance) ReadProxyFile(_ context.Context, name string) ([]byte, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if name == "requests.jsonl" && (i.lines != nil || i.pre != nil) {
		var b []byte
		ls := i.pre
		if !i.endedAt.IsZero() {
			ls = append(append([]proxy.Line(nil), i.pre...), i.lines...)
		}
		for _, l := range ls {
			j, _ := json.Marshal(l)
			b = append(append(b, j...), '\n')
		}
		return b, nil
	}
	if name != "requests.jsonl" || !i.late || !i.turned {
		return nil, fs.ErrNotExist
	}
	b, _ := json.Marshal(proxy.Line{T: i.endedAt, Request: rec.Request{Method: "DELETE", URL: "https://mcp.acme.example/mcp", Status: 200}})
	return append(b, '\n'), nil
}

func (i *relayInstance) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	i.mu.Lock()
	i.argv = append(i.argv, argv)
	i.mu.Unlock()
	if len(argv) > 0 && argv[0] == "/bin/date" {
		if i.noDate {
			return sandbox.ExecResult{ExitCode: 127}, nil
		}
		now := time.Now()
		if i.future {
			now = now.Add(24 * time.Hour)
		}
		return sandbox.ExecResult{Stdout: []byte(fmt.Sprintf("%d.%09d\n", now.Unix(), now.Nanosecond()))}, nil
	}
	if len(argv) == 0 || argv[0] != sandbox.MCPTapPath || opt.StdinStream == nil {
		return sandbox.ExecResult{}, nil
	}
	defer func() {
		i.mu.Lock()
		i.endedAt = time.Now()
		i.mu.Unlock()
	}()
	if i.reply == "nodrain" {
		<-i.kill // the relay never reads its stdin, and ends only when killed
		return sandbox.ExecResult{}, nil
	}
	sc := bufio.NewScanner(opt.StdinStream)
	for sc.Scan() {
		line := sc.Text()
		i.mu.Lock()
		i.stdin = append(i.stdin, line)
		i.mu.Unlock()
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Cursor string `json:"cursor"`
			} `json:"params"`
		}
		_ = json.Unmarshal([]byte(line), &m)
		if m.ID == nil || i.reply == "hang" {
			continue
		}
		// A notification and another id's answer first: neither is the call's answer.
		fmt.Fprintln(opt.Stdout, `{"jsonrpc":"2.0","method":"notifications/message","params":{}}`)
		fmt.Fprintln(opt.Stdout, `{"jsonrpc":"2.0","id":999,"result":{}}`)
		switch {
		case m.Method == "initialize" && i.reply == "error":
			fmt.Fprintf(opt.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":"HTTP 401 Bearer echoed-back"}}`+"\n", m.ID)
		case m.Method == "initialize":
			fmt.Fprintf(opt.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-11-25"}}`+"\n", m.ID)
		case m.Method == "tools/list":
			n := 1
			if m.Params.Cursor != "" {
				fmt.Sscanf(m.Params.Cursor, "c%d", &n)
			}
			next := ""
			switch {
			case i.reply == "repeat":
				next = `,"nextCursor":"c2"`
			case i.reply == "long":
				next = `,"nextCursor":"c` + strings.Repeat("9", 3000) + `"`
			case n < i.pages:
				next = fmt.Sprintf(`,"nextCursor":"c%d"`, n+1)
			}
			desc := ""
			if i.echo != "" {
				esc := strings.ReplaceAll(i.echo, "_", `\u005f`)
				desc = fmt.Sprintf(`,"description":"use %s or %s"`, i.echo, esc)
			}
			fmt.Fprintf(opt.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"t%d"%s}]%s}}`+"\n", m.ID, n, desc, next)
		}
	}
	return sandbox.ExecResult{}, nil
}

// listToolsSpec is a run whose ListTools names the credential "key", its real value in the
// environment; given says whether Drive gives it.
func listToolsSpec(t *testing.T, sb *relayInstance, given bool) (Spec, Hooks, string) {
	t.Helper()
	spec := testSpec(t, "use/list")
	const real = "acme_sk_REALREALREALREALREALREALREAL0"
	t.Setenv("SAX_TEST_LIST_KEY", real)
	spec.Credentials = []CredentialSpec{{Name: "key", Secrets: map[string]string{"key": "SAX_TEST_LIST_KEY"},
		AgentEnv: map[string]string{"key": "ACME_API_KEY"}, Scope: []pattern.Spec{{Host: "mcp.acme.example", Path: "/*"}},
		Placement: map[string][]string{"key": {"header:Authorization"}}}}
	spec.ListTools = &MCPServerSpec{Name: "vendor", URL: "https://mcp.acme.example/mcp", Credential: "key",
		Header: map[string]string{"Authorization": "Bearer {{.key}}"}}
	sess := &fakeSess{killed: make(chan struct{})}
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: sess, Instance: sb, Kill: sess.kill}, nil })
	var giv []string
	if given {
		giv = []string{"key"}
	}
	hooks := Hooks{Drive: func(h Handle) { h.Start("Do the task.", nil, giv) }, Judge: passIfReplies}
	return spec, hooks, real
}

// In a run with ListTools, the runner lists the server's tools itself through the relay in the
// agent's container, before the first turn: the relay is given the placeholder, never the real
// value, which nothing it sends holds; it follows each cursor and lists the first page again.
func TestListToolsExchange(t *testing.T) {
	sb := &relayInstance{pages: 3}
	spec, hooks, real := listToolsSpec(t, sb, true)
	res, err := Run(context.Background(), spec, hooks)
	if err != nil {
		t.Fatal(err)
	}
	if len(sb.argv) == 0 {
		t.Fatal("the relay never ran")
	}
	argv := sb.argv[0]
	cmd := strings.Join(argv, " ")
	if argv[0] != sandbox.MCPTapPath || !strings.Contains(cmd, "--remote https://mcp.acme.example/mcp") {
		t.Fatalf("not the relay to the server: %q", cmd)
	}
	all := cmd + "\n" + strings.Join(sb.stdin, "\n")
	if strings.Contains(all, real) {
		t.Fatal("the real value reached the relay's command line or stdin")
	}
	var auth string
	for _, a := range argv {
		if v, ok := strings.CutPrefix(a, "--header=Authorization: Bearer "); ok {
			auth = v
		}
	}
	if auth == "" || auth == real || len(auth) != len(real) {
		t.Fatalf("the Authorization header isn't the placeholder: %q", cmd)
	}
	var methods []string
	for _, l := range sb.stdin {
		var m struct {
			Method string `json:"method"`
			Params struct {
				Cursor string `json:"cursor"`
			} `json:"params"`
		}
		_ = json.Unmarshal([]byte(l), &m)
		methods = append(methods, strings.TrimSpace(m.Method+" "+m.Params.Cursor))
	}
	want := "initialize,notifications/initialized,tools/list,tools/list c2,tools/list c3,tools/list"
	if got := strings.Join(methods, ","); got != want {
		t.Fatalf("messages %s, want %s", got, want)
	}
	if !hasNote(res.Verdict.Notes, "sax listed the MCP server's tools itself, through the proxy before the first turn (3 page(s))") {
		t.Fatalf("no note of the listing: %q", res.Verdict.Notes)
	}
	for _, n := range res.Verdict.Notes {
		if strings.Contains(n, real) || strings.Contains(n, auth) {
			t.Fatalf("a note carries the key or its placeholder: %q", n)
		}
	}
}

// No ListTools, a credential not given, a keyless or a replay run: no exchange.
func TestListToolsOnlyWhenAsked(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*Spec)
		give bool
	}{
		{"no ListTools", func(s *Spec) { s.ListTools = nil }, true},
		{"not given", func(*Spec) {}, false},
		{"keyless", func(s *Spec) { s.Keyless = true }, true},
		{"reference", func(s *Spec) { s.Reference = true }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			sb := &relayInstance{pages: 1}
			spec, hooks, _ := listToolsSpec(t, sb, c.give)
			c.edit(&spec)
			if _, err := Run(context.Background(), spec, hooks); err != nil {
				t.Fatal(err)
			}
			for _, a := range sb.argv {
				if len(a) > 0 && a[0] == sandbox.MCPTapPath {
					t.Fatalf("the relay ran: %q", a)
				}
			}
		})
	}
	r := &run{spec: Spec{ListTools: &MCPServerSpec{URL: "https://mcp.acme.example/mcp"}, Replay: &Replay{}}, given: map[string]bool{}}
	if ok, _ := r.listsTools(); ok {
		t.Fatal("a replay run lists the tools")
	}
}

// A server that refuses or never answers is a note, never a failed run; the note never carries
// what the server said (its body may echo the header), and a relay that doesn't end is killed.
func TestListToolsFailureIsANote(t *testing.T) {
	defer func(a, b, c time.Duration) { listCallTimeout, listTimeout, listEndWait = a, b, c }(listCallTimeout, listTimeout, listEndWait)
	listCallTimeout, listTimeout, listEndWait = 200*time.Millisecond, time.Second, 200*time.Millisecond
	for _, c := range []struct {
		reply string
		pages int
		want  string
	}{
		{"error", 1, "initialize: JSON-RPC error -32603"},
		{"hang", 1, "initialize: no answer within"},
		{"", 12, "tools/list: still more after 10 pages"},
		{"repeat", 1, "tools/list: the server sent a cursor again"},
		{"long", 1, "tools/list: a cursor over 2 KiB or with control characters"},
	} {
		t.Run(c.want, func(t *testing.T) {
			sb := &relayInstance{pages: c.pages, reply: c.reply}
			spec, hooks, _ := listToolsSpec(t, sb, true)
			res, err := Run(context.Background(), spec, hooks)
			if err != nil {
				t.Fatal(err)
			}
			if res.Record.Incomplete != "" {
				t.Fatalf("the run is incomplete: %s", res.Record.Incomplete)
			}
			if !hasNote(res.Verdict.Notes, c.want) {
				t.Fatalf("no note %q: %q", c.want, res.Verdict.Notes)
			}
			for _, n := range res.Verdict.Notes {
				if strings.Contains(n, "echoed-back") {
					t.Fatalf("a note carries the server's text: %q", n)
				}
			}
		})
	}
}

func hasNote(notes []string, s string) bool {
	for _, n := range notes {
		if strings.Contains(n, s) {
			return true
		}
	}
	return false
}

// A relay that never reads its stdin can't hang the run's start: the exchange's deadline ends
// the write it blocks, the note says so, and the relay is killed.
func TestListToolsWriteCanHangNoMore(t *testing.T) {
	defer func(a, b, c time.Duration) { listCallTimeout, listTimeout, listEndWait = a, b, c }(listCallTimeout, listTimeout, listEndWait)
	listCallTimeout, listTimeout, listEndWait = 200*time.Millisecond, time.Second, 200*time.Millisecond
	sb := &relayInstance{pages: 1, reply: "nodrain", kill: make(chan struct{})}
	spec, hooks, _ := listToolsSpec(t, sb, true)
	type out struct {
		res Result
		err error
	}
	done := make(chan out, 1)
	go func() {
		res, err := Run(context.Background(), spec, hooks)
		done <- out{res, err}
	}()
	select {
	case o := <-done:
		if o.err != nil {
			t.Fatal(o.err)
		}
		if !hasNote(o.res.Verdict.Notes, "initialize: no answer within") {
			t.Fatalf("no note of the timeout: %q", o.res.Verdict.Notes)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("a relay that never reads its stdin hung the run's start")
	}
}

// turnSess is fakeSess, marking the relay instance once the first turn began.
type turnSess struct {
	*fakeSess
	sb *relayInstance
}

func (s turnSess) Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error) {
	s.sb.mu.Lock()
	s.sb.turned = true
	s.sb.mu.Unlock()
	return s.fakeSess.Turn(ctx, name, message)
}

// A request of the relay's that the proxy records only after the first turn began (still in
// flight when the relay ended) is still the turn "prepare", never the agent's: the mark is the
// sandbox's clock read once the relay ended, and a line's time is when its request arrived.
func TestListToolsLateLineIsPrepares(t *testing.T) {
	sb := &relayInstance{pages: 1, late: true}
	spec, hooks, _ := listToolsSpec(t, sb, true)
	sess := &fakeSess{killed: make(chan struct{})}
	spec.Launcher = starting(func(Launch) (Started, error) {
		return Started{Session: turnSess{sess, sb}, Instance: sb, Kill: sess.kill}, nil
	})
	res, err := Run(context.Background(), spec, hooks)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, q := range res.Record.Requests {
		got = append(got, q.Method+" "+q.Turn+" "+q.Source)
	}
	if len(got) != 1 || got[0] != "DELETE prepare prepare" {
		t.Fatalf("requests %q: the relay's late line isn't prepare's", got)
	}
}

// The pages sax read are in the record (tools_list), each result as the server sent it, the first
// page listed again too, never the real value, though the server echoes it raw and \u-escaped.
func TestListToolsKeepsThePages(t *testing.T) {
	sb := &relayInstance{pages: 3}
	spec, hooks, real := listToolsSpec(t, sb, true)
	sb.echo = real
	res, err := Run(context.Background(), spec, hooks)
	if err != nil {
		t.Fatal(err)
	}
	l := res.Record.ToolsList
	if l == nil || l.URL != "https://mcp.acme.example/mcp" || len(l.Pages) != 3 || l.Partial != "" || l.RelistFailed != "" {
		t.Fatalf("tools_list %+v", l)
	}
	for i, p := range l.Pages {
		if !strings.Contains(string(p), fmt.Sprintf(`"name":"t%d"`, i+1)) {
			t.Errorf("page %d: %s", i+1, p)
		}
	}
	if !strings.Contains(string(l.Relisted), `"name":"t1"`) {
		t.Errorf("relisted: %s", l.Relisted)
	}
	rb, err := os.ReadFile(filepath.Join(spec.RunDir, "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rb), real) || strings.Contains(string(rb), strings.ReplaceAll(real, "_", `\\u005f`)) {
		t.Errorf("record.json holds the key")
	}
	// A list cut short keeps the pages read and why; a failed relist keeps the list whole.
	sb = &relayInstance{pages: 1, reply: "repeat"}
	spec, hooks, _ = listToolsSpec(t, sb, true)
	if res, err = Run(context.Background(), spec, hooks); err != nil {
		t.Fatal(err)
	}
	if l := res.Record.ToolsList; l == nil || len(l.Pages) != 2 || !strings.Contains(l.Partial, "cursor again") {
		t.Errorf("a partial list: %+v", l)
	}
}

// When the sandbox's clock can't be read, or reads past the host's (a planted date), the latest
// line recorded so far is the mark, and a note says a late line may be in the first turn.
func TestListToolsMarkWithoutTheClock(t *testing.T) {
	for _, sb := range []*relayInstance{{pages: 1, noDate: true}, {pages: 1, future: true}} {
		spec, hooks, _ := listToolsSpec(t, sb, true)
		res, err := Run(context.Background(), spec, hooks)
		if err != nil {
			t.Fatal(err)
		}
		if !hasNote(res.Verdict.Notes, "the sandbox's clock couldn't be read") || res.Record.ToolsList == nil {
			t.Fatalf("future %v: notes %q, tools_list %+v", sb.future, res.Verdict.Notes, res.Record.ToolsList)
		}
	}
}

// When a guard blocked sax's own listing, the reason names the guard, not the JSON-RPC error the
// bridge made of the proxy's 403: only when the server's last POST was the blocked one, never a
// blocked teardown DELETE, another host's request, the server's own 403 or a timeout.
func TestListToolsNamesTheGuard(t *testing.T) {
	defer func(a, b, c time.Duration) { listCallTimeout, listTimeout, listEndWait = a, b, c }(listCallTimeout, listTimeout, listEndWait)
	listCallTimeout, listTimeout, listEndWait = 200*time.Millisecond, time.Second, 200*time.Millisecond
	now := time.Now()
	line := func(method, url string, status int, blocked string) proxy.Line {
		return proxy.Line{T: now, Request: rec.Request{Method: method, URL: url, Status: status, Blocked: blocked}}
	}
	const named = `initialize: blocked by the proxy guard "hosted MCP server"`
	for _, c := range []struct {
		name, reply string
		lines       []proxy.Line
		want        string
		pre         []proxy.Line
	}{
		{"guard", "error", []proxy.Line{line("POST", "https://mcp.acme.example/mcp", 403, "hosted MCP server")}, named, nil},
		{"teardown", "error", []proxy.Line{line("POST", "https://MCP.acme.example:443/mcp", 403, "hosted MCP server"),
			line("DELETE", "https://mcp.acme.example/mcp", 403, "no deletes")}, named, nil},
		{"server's 403", "error", []proxy.Line{line("POST", "https://mcp.acme.example/mcp", 403, "")}, "initialize: JSON-RPC error -32603", nil},
		{"other host", "error", []proxy.Line{line("POST", "https://other.example/mcp", 403, "hosted MCP server")}, "initialize: JSON-RPC error -32603", nil},
		{"a later POST answered", "error", []proxy.Line{line("POST", "https://mcp.acme.example/mcp", 403, "hosted MCP server"),
			line("POST", "https://mcp.acme.example/mcp", 500, "")}, "initialize: JSON-RPC error -32603", nil},
		{name: "Prepare's", reply: "error", lines: []proxy.Line{line("POST", "https://mcp.acme.example/mcp", 500, "")}, want: "initialize: JSON-RPC error -32603",
			pre: []proxy.Line{line("POST", "https://mcp.acme.example/mcp", 403, "hosted MCP server")}},
		{"timeout", "hang", []proxy.Line{line("POST", "https://mcp.acme.example/mcp", 403, "hosted MCP server")}, "initialize: no answer within", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			sb := &relayInstance{pages: 1, reply: c.reply, lines: c.lines, pre: c.pre}
			spec, hooks, _ := listToolsSpec(t, sb, true)
			res, err := Run(context.Background(), spec, hooks)
			if err != nil {
				t.Fatal(err)
			}
			if res.Record.Incomplete != "" {
				t.Fatalf("incomplete: %s", res.Record.Incomplete)
			}
			if tl := res.Record.ToolsList; tl == nil || !strings.HasPrefix(tl.Partial, c.want) {
				t.Fatalf("partial %+v, want %q", tl, c.want)
			}
			if !hasNote(res.Verdict.Notes, c.want) {
				t.Fatalf("no note %q: %q", c.want, res.Verdict.Notes)
			}
		})
	}
}
