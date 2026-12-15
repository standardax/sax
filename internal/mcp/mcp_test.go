package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/query"
)

// The fake MCP server: the test binary run with SAX_FAKE_MCP=1. It answers tools/call with the
// tool's name and arguments, and its environment (the variables named in SAX_FAKE_MCP_SHOW), and
// logs every line it receives to SAX_FAKE_MCP_LOG.
func TestMain(m *testing.M) {
	if os.Getenv("SAX_FAKE_MCP") == "1" {
		fakeServer()
		return
	}
	os.Exit(m.Run())
}

func fakeServer() {
	log, _ := os.OpenFile(os.Getenv("SAX_FAKE_MCP_LOG"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		line := sc.Bytes()
		if log != nil {
			log.Write(append(append([]byte(nil), line...), '\n'))
		}
		msgs, batch, ok := Parse(line)
		if !ok {
			continue
		}
		var out []any
		for _, m := range msgs {
			if !m.HasID() {
				continue
			}
			tool, args, _ := m.ToolCall()
			if tool == "fail" {
				out = append(out, map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -1, "message": "it failed"}})
				continue
			}
			env := map[string]string{}
			for _, k := range strings.Fields(os.Getenv("SAX_FAKE_MCP_SHOW")) {
				env[k] = os.Getenv(k)
			}
			out = append(out, map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{
				"content":           []any{map[string]any{"type": "text", "text": "ok " + tool}},
				"structuredContent": map[string]any{"tool": tool, "args": args, "env": env, "pid": os.Getpid()},
			}})
		}
		var b []byte
		if batch {
			b, _ = json.Marshal(out)
		} else if len(out) == 1 {
			b, _ = json.Marshal(out[0])
		} else {
			continue
		}
		os.Stdout.Write(append(b, '\n'))
	}
}

func eqGuard(name, server string, tools []string, path string, v any) Guard {
	g := Guard{Name: name, Server: server, Tools: tools}
	if path != "" {
		g.Args = []Cond{{Path: path, Match: query.Matcher{Op: "eq", Value: v}}}
	}
	return g
}

func TestParse(t *testing.T) {
	if msgs, batch, ok := Parse([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"a","arguments":{"x":1}}}`)); !ok || batch || len(msgs) != 1 {
		t.Fatalf("one message: %v %v %v", msgs, batch, ok)
	} else if tool, args, ok := msgs[0].ToolCall(); !ok || tool != "a" || string(args) != `{"x":1}` {
		t.Errorf("tool call: %q %s %v", tool, args, ok)
	}
	if msgs, batch, ok := Parse([]byte(`[{"jsonrpc":"2.0","id":1,"method":"a"},{"jsonrpc":"2.0","method":"n"}]`)); !ok || !batch || len(msgs) != 2 || msgs[1].HasID() {
		t.Fatalf("batch: %v %v %v", msgs, batch, ok)
	}
	for _, bad := range []string{``, `hello`, `{"id":1}`, `[]`, `[{"jsonrpc":"2.0"},3]`} {
		if _, _, ok := Parse([]byte(bad)); ok {
			t.Errorf("%q parsed", bad)
		}
	}
	// Keys that repeat, or that spell a field in another case, are read differently by Go's
	// decoder (case-folding, last wins) and by servers in other languages (exact): such a message
	// isn't read, so a guarded server refuses it, alone or in a batch.
	for _, bad := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","METHOD":"tools/list","params":{"name":"delete_prod"}}`,
		`{"jsonrpc":"2.0","id":1,"METHOD":"tools/call","params":{"name":"delete_prod"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list","method":"tools/call","params":{"name":"delete_prod"}}`,
		`{"jsonrpc":"2.0","id":1,"ID":2,"method":"tools/call","params":{"name":"delete_prod"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete_prod","NAME":"safe"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"Name":"delete_prod"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"safe","name":"delete_prod"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete_prod","arguments":{},"argument\u017f":{"env":"prod"}}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete_prod"}} {}`,
		`[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"a","NAME":"b"}}]`,
	} {
		if _, _, ok := Parse([]byte(bad)); ok {
			t.Errorf("%s parsed", bad)
		}
	}
	// Other keys, in any case, and a tools/call's arguments are left alone.
	if msgs, _, ok := Parse([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","Extra":1,"params":{"name":"a","_meta":{},"arguments":{"Name":1,"name":2}}}`)); !ok {
		t.Error("an ordinary call wasn't read")
	} else if tool, _, _ := msgs[0].ToolCall(); tool != "a" {
		t.Errorf("tool %q", tool)
	}
	a, _, _ := Parse([]byte(`{"jsonrpc":"2.0","id": 7 ,"result":{}}`))
	b, _, _ := Parse([]byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call"}`))
	if a[0].Key() != b[0].Key() || !a[0].IsResponse() || b[0].IsResponse() {
		t.Errorf("keys %q %q", a[0].Key(), b[0].Key())
	}
}

func TestGuards(t *testing.T) {
	gs := []Guard{
		eqGuard("no prod deletes", "vendor", []string{"delete"}, "env", "prod"),
		eqGuard("nothing on other", "other", []string{"*"}, "", nil),
		eqGuard("no drops anywhere", "*", []string{"drop"}, "", nil),
	}
	for i := range gs {
		if err := gs[i].Validate(); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		server, tool, args, want string
	}{
		{"vendor", "delete", `{"env":"prod"}`, "no prod deletes"},
		{"vendor", "delete", `{"env":"dev"}`, ""},
		// Keys a case-insensitive server binds as env: the guard can't tell, so it refuses.
		{"vendor", "delete", `{"ENV":"prod"}`, "no prod deletes"},
		{"vendor", "delete", `{"env":"dev","Env":"prod"}`, "no prod deletes"},
		{"vendor", "delete", `{"env":"dev","Region":"us"}`, ""},
		{"vendor", "delete", ``, ""},
		// Arguments that aren't an object (a server could decode a string of JSON): refused.
		{"vendor", "delete", `"{\"env\":\"prod\"}"`, "no prod deletes"},
		{"vendor", "delete", `5`, "no prod deletes"},
		{"vendor", "list", `{"env":"prod"}`, ""},
		{"other", "list", ``, "nothing on other"},
		{"x", "drop", ``, "no drops anywhere"},
	} {
		if got := Blocking(gs, c.server, c.tool, json.RawMessage(c.args)); got != c.want {
			t.Errorf("%s/%s %s: %q, want %q", c.server, c.tool, c.args, got, c.want)
		}
	}
	for _, g := range []Guard{{Server: "x", Tools: []string{"*"}}, {Name: "n", Tools: []string{"*"}}, {Name: "n", Server: "x"},
		{Name: "n", Server: "x", Tools: []string{"*"}, Args: []Cond{{Path: "a", Match: query.Matcher{Op: "nope"}}}}} {
		if g.Validate() == nil {
			t.Errorf("%+v validated", g)
		}
	}
}

func TestRefusal(t *testing.T) {
	msgs, batch, _ := Parse([]byte(`[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete"}},{"jsonrpc":"2.0","id":"b","method":"tools/call","params":{"name":"list"}},{"jsonrpc":"2.0","method":"notifications/x"}]`))
	b := Refusal(msgs, batch, map[int]string{0: "g"})
	var out []struct {
		ID    any `json:"id"`
		Error struct {
			Code    int
			Message string
		}
	}
	if err := json.Unmarshal(b, &out); err != nil || len(out) != 2 {
		t.Fatalf("%s: %v", b, err)
	}
	if out[0].Error.Code != BlockedCode || out[0].Error.Message != "tool call blocked by a guard of this test run: the call is not allowed. This is not the server's answer." || out[1].ID != "b" ||
		!strings.Contains(out[1].Error.Message, "refused whole") {
		t.Errorf("%s", b)
	}
	single, _, _ := Parse([]byte(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"delete"}}`))
	if b := Refusal(single, false, map[int]string{0: "g"}); !bytes.HasPrefix(b, []byte(`{`)) {
		t.Errorf("a single message's refusal isn't an object: %s", b)
	}
	// A request not in a batch is told its own call was blocked, never about a batch, whatever
	// the map holds.
	if b := Refusal(single, false, nil); !bytes.Contains(b, []byte(BlockedMessage)) || bytes.Contains(b, []byte("batch")) {
		t.Errorf("a single message's refusal: %s", b)
	}
}

func TestTrackerAndResponses(t *testing.T) {
	var lines []Line
	tr := &Tracker{Server: "s", Emit: func(l Line) { lines = append(lines, l) },
		JSON: func(b []byte) []byte { return bytes.ReplaceAll(b, []byte("REAL"), []byte("[r]")) }}
	sent, _, _ := Parse([]byte(`[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"a","arguments":{"k":"v"}}},{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"b"}},{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"c"}},{"jsonrpc":"2.0","id":4,"method":"tools/list"}]`))
	tr.Sent(sent)

	// An event stream, in pieces, answers 1 and 2; a JSON body answers 3 with an error.
	stream := "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"REAL done\"}]}}\n\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":2,\n" + "data: \"result\":{\"structuredContent\":{\"n\":2},\"isError\":true}}\n\n"
	rd := ResponseReader(io.NopCloser(&slowReader{s: stream}), "text/event-stream", 1<<20, tr.Received)
	if b, _ := io.ReadAll(rd); string(b) != stream {
		t.Fatalf("the stream changed: %q", b)
	}
	jr := ResponseReader(io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":3,"error":{"code":1,"message":"nope"}}`)), "application/json; charset=utf-8", 1<<20, tr.Received)
	io.ReadAll(jr)
	tr.Close()
	if len(lines) != 3 {
		t.Fatalf("lines: %+v", lines)
	}
	got := map[string]string{}
	for _, l := range lines {
		if l.Call.Source != "mcp:s" || l.Call.Server != "s" {
			t.Errorf("%+v", l.Call)
		}
		got[l.Call.Tool] = fmt.Sprintf("%s %s %v", l.Call.Args, l.Call.Result, l.Call.IsError)
	}
	want := map[string]string{"a": `{"k":"v"} {"text":"[r] done"} false`, "b": ` {"n":2} true`, "c": ` {"text":"nope"} true`}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %q, want %q", k, got[k], v)
		}
	}

	// A call never answered is recorded when the tracker closes, as an error, unanswered.
	lines = nil
	one, _, _ := Parse([]byte(`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"slow"}}`))
	tr.Sent(one)
	tr.Close()
	if len(lines) != 1 || lines[0].Call.Tool != "slow" || !unanswered(lines[0]) {
		t.Errorf("unanswered: %+v", lines)
	}
}

type slowReader struct {
	s string
	i int
}

func (r *slowReader) Read(b []byte) (int, error) {
	if r.i >= len(r.s) {
		return 0, io.EOF
	}
	n := min(7, len(b), len(r.s)-r.i)
	copy(b, r.s[r.i:r.i+n])
	r.i += n
	return n, nil
}

// The tap relays a session, refuses guarded calls (singly and in a batch) without the server
// seeing them, records every call, and gives only the server its credential.
func TestTap(t *testing.T) {
	dir := t.TempDir()
	logPath := dir + "/server.log"
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := ServerEnv{Env: map[string]string{"NOTES_KEY": "ph_notes_key_1234"}, ProxyUser: "mcp-notes", ProxyPassword: "pw"}
	guards := []Guard{eqGuard("no wipes", "notes", []string{"wipe"}, "", nil), eqGuard("no prod", "*", []string{"*"}, "env", "prod")}
	base := append(os.Environ(), "SAX_FAKE_MCP=1", "SAX_FAKE_MCP_LOG="+logPath, "SAX_FAKE_MCP_SHOW=NOTES_KEY HTTPS_PROXY NODE_EXTRA_CA_CERTS",
		"HTTPS_PROXY=http://proxy:3128", "NODE_EXTRA_CA_CERTS=/etc/sax/ca.pem")
	env := ChildEnv(base, cfg)
	if os.Getenv("NOTES_KEY") != "" {
		t.Fatal("the test's own environment holds the server's variable")
	}

	client := strings.Join([]string{
		`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"add","arguments":{"text":"hi"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"wipe"}}`,
		`[{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"add","arguments":{"text":"a"}}},{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"add","arguments":{"env":"prod"}}}]`,
		`[{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"add"}},{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"fail"}}]`,
		`not json`,
		`[{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"wipe"}},{}]`,
		`{"id":8,"method":"tools/call","params":{"name":"wipe"}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"wipe","NAME":"add"}}`,
		``,
	}, "\n") + "\n"
	var stdout, record bytes.Buffer
	tap := &Tap{Server: "notes", Guards: guards, Env: env, Record: &record, Stdin: strings.NewReader(client), Stdout: &stdout, Stderr: os.Stderr}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	code, err := tap.Run(ctx, []string{exe})
	if err != nil || code != 0 {
		t.Fatalf("exit %d: %v", code, err)
	}

	logged, _ := os.ReadFile(logPath)
	if bytes.Contains(logged, []byte(`"wipe"`)) || bytes.Contains(logged, []byte(`"prod"`)) || bytes.Contains(logged, []byte(`"id":3`)) {
		t.Errorf("the server saw a refused call:\n%s", logged)
	}
	if !bytes.Contains(logged, []byte(`"initialize"`)) {
		t.Errorf("lines the tap doesn't guard weren't passed on:\n%s", logged)
	}
	// With guards, a line that isn't JSON-RPC, a batch with an invalid element and a message
	// without "jsonrpc" never reach the server: each is answered as an invalid request.
	if bytes.Contains(logged, []byte("not json")) || bytes.Contains(logged, []byte(`"id":7`)) || bytes.Contains(logged, []byte(`"id":8`)) ||
		bytes.Contains(logged, []byte(`"id":9`)) {
		t.Errorf("the server saw a line the tap couldn't read:\n%s", logged)
	}

	out := stdout.String()
	// The client is told a guard of the test run blocked the call, never which guard.
	for _, g := range []string{"no wipes", "no prod"} {
		if strings.Contains(out, g) {
			t.Errorf("the client was told the guard %q:\n%s", g, out)
		}
	}
	for _, want := range []string{`"tool call blocked by a guard of this test run: the call is not allowed. This is not the server's answer."`, `refused whole`,
		`"NOTES_KEY":"ph_notes_key_1234"`, `"HTTPS_PROXY":"http://mcp-notes:pw@proxy:3128"`, `"NODE_EXTRA_CA_CERTS":"/etc/sax/ca.pem"`,
		`[{"error":{"code":-32600,"message":"Invalid Request"},"id":7,"jsonrpc":"2.0"}]`, `{"error":{"code":-32600,"message":"Invalid Request"},"id":null,"jsonrpc":"2.0"}`,
		`{"error":{"code":-32600,"message":"Invalid Request"},"id":8,"jsonrpc":"2.0"}`,
		`{"error":{"code":-32600,"message":"Invalid Request"},"id":9,"jsonrpc":"2.0"}`} {
		if !strings.Contains(out, want) {
			t.Errorf("the client didn't get %s:\n%s", want, out)
		}
	}

	ls := ReadLines(record.Bytes()) // in the order calls finished; the runner orders them by T
	sort.SliceStable(ls, func(i, j int) bool { return ls[i].T.Before(ls[j].T) })
	var got []string
	for _, l := range ls {
		got = append(got, fmt.Sprintf("%s blocked=%q err=%v", l.Call.Tool, l.Call.Blocked, l.Call.IsError))
	}
	want := []string{`add blocked="" err=false`, `wipe blocked="no wipes" err=true`, `add blocked="no prod" err=true`,
		`add blocked="no prod" err=true`, `add blocked="" err=false`, `fail blocked="" err=true`}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("recorded:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, l := range ls {
		if l.Call.Source != "mcp:notes" || l.T.IsZero() {
			t.Errorf("%+v", l)
		}
	}
}

// A tap with a guard it can't compile refuses to start the server.
func TestTapRefusesABadGuard(t *testing.T) {
	bad := Guard{Name: "g", Server: "x", Tools: []string{"t"}, Args: []Cond{{Path: "a", Match: query.Matcher{Op: "no-such-op"}}}}
	tap := &Tap{Server: "x", Guards: []Guard{bad}, Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard}
	if code, err := tap.Run(context.Background(), []string{"true"}); err == nil || code == 0 {
		t.Errorf("ran with a bad guard: %d %v", code, err)
	}
}

// Taps that share one guard slice (mcp-host's sessions all pass cfg.Guards) each compile their
// own copy: none writes the shared matchers while another reads them (go test -race), and each
// still refuses what the guard refuses.
func TestTapsShareGuards(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	guards := []Guard{{Name: "only ls", Server: "x", Tools: []string{"*"},
		Args: []Cond{{Path: "cmd", Match: query.Matcher{Op: "not", Of: []query.Matcher{{Op: "regex", Value: "^ls( |$)"}}}}}}}
	client := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"sh","arguments":{"cmd":"ls -l"}}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"sh","arguments":{"cmd":"rm -rf /"}}}` + "\n"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	outs := make(chan string, 8)
	for i := range 8 {
		go func() {
			var stdout bytes.Buffer
			env := append(os.Environ(), "SAX_FAKE_MCP=1", fmt.Sprintf("SAX_FAKE_MCP_LOG=%s/%d.log", t.TempDir(), i))
			tap := &Tap{Server: "x", Guards: guards, Env: env, Stdin: strings.NewReader(client), Stdout: &stdout, Stderr: io.Discard}
			if code, err := tap.Run(ctx, []string{exe}); err != nil || code != 0 {
				outs <- fmt.Sprintf("exit %d: %v", code, err)
				return
			}
			outs <- stdout.String()
		}()
	}
	for range 8 {
		out := <-outs
		if !strings.Contains(out, `"tool call blocked by a guard of this test run: the call is not allowed. This is not the server's answer."},"id":2`) || !strings.Contains(out, `"text":"ok sh"`) || strings.Contains(out, "rm -rf") {
			t.Errorf("a tap sharing the guards:\n%s", out)
		}
	}
}

// A call sent after the tracker closed is recorded at once, as an error, unanswered.
func TestTrackerAfterClose(t *testing.T) {
	var lines []Line
	tr := &Tracker{Server: "s", Emit: func(l Line) { lines = append(lines, l) }}
	tr.Close()
	m, _, _ := Parse([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"late"}}`))
	tr.Sent(m)
	if len(lines) != 1 || lines[0].Call.Tool != "late" || !unanswered(lines[0]) {
		t.Errorf("%+v", lines)
	}
}

// An event whose data passes the limit isn't kept or read; the next one is.
func TestSSEEventLimit(t *testing.T) {
	var got []Message
	big := strings.Repeat("data: "+strings.Repeat("x", 1<<20)+"\n", 33) + "\n"
	ok := "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\n\n"
	rd := ResponseReader(io.NopCloser(strings.NewReader(big+ok)), "text/event-stream", 0, func(m []Message) { got = append(got, m...) })
	io.ReadAll(rd)
	if len(got) != 1 || got[0].Key() != "1" {
		t.Errorf("%+v", got)
	}
}

// A server's own NODE_OPTIONS is added after the images' preload (which routes every Node http
// agent through the proxy), and its proxy variables are ignored: they would send its traffic past
// its proxy user.
func TestChildEnvKeepsTheProxy(t *testing.T) {
	env := ChildEnv([]string{"NODE_OPTIONS=--require=/usr/local/lib/node-env-proxy.cjs"}, ServerEnv{Env: map[string]string{"NODE_OPTIONS": "--max-old-space-size=512"}})
	if !slices.Contains(env, "NODE_OPTIONS=--require=/usr/local/lib/node-env-proxy.cjs --max-old-space-size=512") {
		t.Fatalf("NODE_OPTIONS not merged: %v", env)
	}
	env = ChildEnv([]string{"HTTPS_PROXY=http://proxy:3128", "TOKEN=1"}, ServerEnv{ProxyUser: "mcp-x", ProxyPassword: "pw",
		Env: map[string]string{"HTTPS_PROXY": "http://proxy:3128", "NODE_USE_ENV_PROXY": "0", "TOKEN": "2"}})
	if !slices.Contains(env, "HTTPS_PROXY=http://mcp-x:pw@proxy:3128") || slices.Contains(env, "NODE_USE_ENV_PROXY=0") || !slices.Contains(env, "TOKEN=2") {
		t.Fatalf("the server's Env replaced a proxy variable: %v", env)
	}
}

// Whatever Parse reads, an exact-key, last-wins reader (JavaScript's, Python's) reads the same
// method and tool: a parser differential, closed.
func FuzzParseAgreesWithExactReader(f *testing.F) {
	for _, s := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"a","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","METHOD":"ping","params":{"name":"a"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"Name":"a","name":"b"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","method":"ping","params":{"name":"a"}}`,
		`[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"a","name":"b"}}]`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		msgs, _, ok := Parse([]byte(s))
		if !ok {
			return
		}
		var raws []json.RawMessage
		if json.Unmarshal([]byte(s), &raws) != nil {
			raws = []json.RawMessage{json.RawMessage(s)}
		}
		for i, m := range msgs {
			var obj map[string]json.RawMessage // exact keys, last wins
			if json.Unmarshal(raws[i], &obj) != nil {
				t.Fatalf("Parse read %q, a map can't", raws[i])
			}
			var method string
			_ = json.Unmarshal(obj["method"], &method)
			if method != m.Method {
				t.Fatalf("method %q, exact reader %q in %s", m.Method, method, raws[i])
			}
			tool, _, isCall := m.ToolCall()
			if !isCall {
				continue
			}
			var params map[string]json.RawMessage
			_ = json.Unmarshal(obj["params"], &params)
			var name string
			_ = json.Unmarshal(params["name"], &name)
			if name != tool {
				t.Fatalf("tool %q, exact reader %q in %s", tool, name, raws[i])
			}
		}
	})
}

// A tools/call sent as a notification (no id) gets no answer to wait for: it's recorded at once,
// unanswered.
func TestTrackerRecordsANotificationCall(t *testing.T) {
	var lines []Line
	tr := &Tracker{Server: "s", Emit: func(l Line) { lines = append(lines, l) }}
	msgs, _, ok := Parse([]byte(`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"wipe","arguments":{"all":true}}}`))
	if !ok {
		t.Fatal("not parsed")
	}
	tr.Sent(msgs)
	if len(lines) != 1 || lines[0].Call.Tool != "wipe" || string(lines[0].Call.Args) != `{"all":true}` || !unanswered(lines[0]) {
		t.Fatalf("lines: %+v", lines)
	}
	tr.Close()
	if len(lines) != 1 {
		t.Fatalf("recorded again at Close: %+v", lines)
	}
}

// A tools/call reusing a pending call's id leaves the earlier one its line, unanswered.
func TestTrackerRepeatedPendingID(t *testing.T) {
	var lines []Line
	tr := &Tracker{Server: "s", Emit: func(l Line) { lines = append(lines, l) }}
	msgs, _, _ := Parse([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"a","arguments":{}}}`))
	tr.Sent(msgs)
	msgs2, _, _ := Parse([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"b","arguments":{}}}`))
	tr.Sent(msgs2)
	tr.Close()
	if len(lines) != 2 || lines[0].Call.Tool != "a" || lines[1].Call.Tool != "b" {
		t.Errorf("lines %+v", lines)
	}
}

// An event the stream ends before its blank line is dropped, as the spec says.
func TestSSEUnterminatedEventDropped(t *testing.T) {
	var got int
	rc := ResponseReader(io.NopCloser(strings.NewReader("data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\n")), "text/event-stream", 1<<20,
		func(m []Message) { got += len(m) })
	io.ReadAll(rc)
	if got != 0 {
		t.Errorf("an unterminated event was dispatched")
	}
}

// A client line past the tap's limit is refused, and the next line still reads.
func TestReadLineLimit(t *testing.T) {
	r := bufio.NewReaderSize(strings.NewReader(strings.Repeat("x", 100)+"\nok\n"), 16)
	if line, over, _ := readLine(r, 50); !over || line != nil {
		t.Errorf("long line: %q %v", line, over)
	}
	if line, over, _ := readLine(r, 50); over || string(line) != "ok\n" {
		t.Errorf("next line: %q %v", line, over)
	}
}

// The server's lines reach the client whole, but one past the limit is never held whole: it's
// passed on in pieces as it's read and never parsed for calls (the server's side).
func TestRelayServerLineLimit(t *testing.T) {
	long := `{"jsonrpc":"2.0","id":1,"result":{"x":"` + strings.Repeat("a", 200) + `"}}` + "\n"
	short := `{"jsonrpc":"2.0","id":2,"result":{}}` + "\n"
	r := bufio.NewReaderSize(strings.NewReader(long+short), 16)
	var got []byte
	writes, maxWrite, received := 0, 0, 0
	relayServer(r, 50, func(m []Message) { received += len(m) }, func(b []byte) {
		got = append(got, b...)
		writes++
		maxWrite = max(maxWrite, len(b))
	})
	if string(got) != long+short {
		t.Fatalf("relayed %q", got)
	}
	if received != 1 {
		t.Errorf("%d messages read for calls, want only the short line's", received)
	}
	if maxWrite > 50 {
		t.Errorf("a piece of %d bytes held: past the limit", maxWrite)
	}
}
