package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/harness/lineio"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseMultiTool(t *testing.T) {
	res, err := parse(fixture(t, "multi_tool.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Reply != "Done: print job 4242 is created." || res.sessionID != "6f1c2a3e-1111-4c1d-9a2b-000000000001" ||
		res.Version != "2.1.336" || res.Model != "claude-sonnet-4-5-20250929" || res.totalCost != 0.1834 {
		t.Fatalf("result fields: %+v", res)
	}

	cmds := res.Events.Commands
	if len(cmds) != 2 {
		t.Fatalf("commands: %+v", cmds)
	}
	if c := cmds[0]; c.Line != `ls -la && cat package.json | jq '.dependencies'` || c.ExitCode != 0 || !c.TopLevel || c.ID != 1 ||
		!strings.HasPrefix(c.Output, "total 8\n") ||
		!reflect.DeepEqual(c.Argv, []string{"ls", "-la", "&&", "cat", "package.json", "|", "jq", ".dependencies"}) {
		t.Fatalf("command 0: %+v", c)
	}
	if c := cmds[1]; c.ExitCode != 2 || c.Output != "npm ERR! missing script: test" || c.ID != 2 ||
		!reflect.DeepEqual(c.Argv, []string{"node", "-e", "require('./acme')", "&&", "npm", "test"}) {
		t.Fatalf("command 1: %+v", c)
	}

	type edit struct{ Path, Op string }
	var edits []edit
	for _, e := range res.Events.Edits {
		edits = append(edits, edit{e.Path, e.Op})
	}
	want := []edit{
		{"/work/acme.js", "create"},
		{"/work/README.md", "modify"},
		{"/work/acme.js", "modify"},
		{"/work/.env.example", "create"}, // missing.js failed: no write
	}
	if !reflect.DeepEqual(edits, want) {
		t.Fatalf("edits:\n got %v\nwant %v", edits, want)
	}

	if f := res.Events.Fetches; len(f) != 1 || f[0].URL != "https://developers.acmeprint.example/docs" || f[0].Status != 200 {
		t.Fatalf("fetches: %+v", f)
	}
	if s := res.Events.Searches; len(s) != 1 || s[0].Query != "acme print api sandbox client credentials" ||
		!reflect.DeepEqual(s[0].Results, []string{"https://api.acmeprint.example/docs/", "https://developers.sandbox.acmeprint.example/"}) {
		t.Fatalf("searches: %+v", s)
	}
	tc := res.Events.ToolCalls
	if len(tc) != 1 || tc[0].Server != "acme" || tc[0].Tool != "create_print_job" || tc[0].IsError ||
		string(tc[0].Args) != `{"title":"Demo","quantity":1}` || string(tc[0].Result) != `{"id":4242,"status":"CREATED"}` {
		t.Fatalf("tool calls: %+v", tc)
	}
}

func TestParseSearchURLsFromText(t *testing.T) {
	// Without tool_use_result, the URLs come from the text the model saw.
	in := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"WebSearch","input":{"query":"q"}}]},"parent_tool_use_id":null}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"Links: [{\"title\":\"A\",\"url\":\"https://a.example/\"}]"}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t2","name":"mcp__my_server__do_it","input":{}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2","content":"bad args","is_error":true}]}}
{"type":"result","subtype":"success","result":"ok","session_id":"s"}`
	res, err := Parse([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Events.Searches[0].Results, []string{"https://a.example/"}) {
		t.Fatalf("results %v", res.Events.Searches[0].Results)
	}
	tc := res.Events.ToolCalls[0]
	if tc.Server != "my_server" || tc.Tool != "do_it" || !tc.IsError || string(tc.Result) != `{"text":"bad args"}` {
		t.Fatalf("tool call %+v", tc)
	}
}

func TestParseMissingResult(t *testing.T) {
	res, err := parse(fixture(t, "missing_result.jsonl"))
	if !errors.Is(err, ErrNoResult) {
		t.Fatalf("err %v", err)
	}
	if res.Reply != "Starting the build." || res.sessionID != "9e9e9e9e-2222-4c1d-9a2b-000000000002" {
		t.Fatalf("partial result: %+v", res)
	}
	if c := res.Events.Commands; len(c) != 2 || c[0].Output != "added 12 packages" || c[1].Line != "npm run build" || c[1].Output != "" {
		t.Fatalf("commands %+v", c)
	}
	// The command whose result never came didn't succeed as far as the record knows; the one
	// that finished keeps its code.
	if c := res.Events.Commands; c[0].ExitCode != 0 || c[1].ExitCode != -1 {
		t.Errorf("exit codes %d %d", c[0].ExitCode, c[1].ExitCode)
	}
	if e := res.Events.Edits; len(e) != 1 || e[0].Path != "/work/index.js" || e[0].Op != "modify" {
		t.Fatalf("edits %+v", e)
	}
}

func TestParseErrorResult(t *testing.T) {
	res, err := Parse(fixture(t, "error_result.jsonl"))
	var te *common.TurnError
	if !errors.As(err, &te) || !strings.Contains(te.Detail, "error_max_turns") || !strings.Contains(te.Detail, "maximum number of turns") {
		t.Fatalf("err %v", err)
	}
	if c := res.Events.Commands; len(c) != 1 || c[0].ExitCode != 1 || c[0].Output != "Command timed out after 2m 0s" {
		t.Fatalf("commands %+v", c)
	}
	if res.CostUSD != 0.05 {
		t.Fatalf("cost %v", res.CostUSD)
	}
}

func TestParseSubagent(t *testing.T) {
	res, err := Parse(fixture(t, "subagent.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// The subagent's commands count; its text doesn't make the reply.
	if c := res.Events.Commands; len(c) != 1 || c[0].Line != "grep -r acme src" || !strings.Contains(c[0].Output, "sandbox.acmeprint.example") {
		t.Fatalf("commands %+v", c)
	}
	if res.Reply != "The client lives in src/acme.js." || res.CostUSD != 0.02 || res.Version != "" {
		t.Fatalf("result %+v", res)
	}
}

// fakeSandbox plays fixtures, one per call to claude -p, writing each in uneven chunks.
type fakeSandbox struct {
	t        *testing.T
	turns    [][]byte
	calls    [][]string
	stdins   []string
	versions int
	dir      string // the expected working directory; "" means /work
	chunk    int    // the size of each write (0: 37)
}

func (f *fakeSandbox) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if reflect.DeepEqual(argv, []string{"claude", "--version"}) {
		if ctx.Err() != nil {
			return sandbox.ExecResult{}, ctx.Err() // as docker exec would
		}
		f.versions++
		return sandbox.ExecResult{Stdout: []byte("2.1.336 (Claude Code)\n")}, nil
	}
	f.calls = append(f.calls, argv)
	f.stdins = append(f.stdins, string(opt.Stdin))
	want := f.dir
	if want == "" {
		want = "/work"
	}
	if opt.Dir != want || opt.Stdout == nil {
		f.t.Fatalf("options %+v", opt)
	}
	out := f.turns[0]
	f.turns = f.turns[1:]
	size := f.chunk
	if size == 0 {
		size = 37
	}
	for len(out) > 0 {
		n := min(size, len(out))
		opt.Stdout.Write(out[:n])
		out = out[n:]
		time.Sleep(50 * time.Microsecond)
	}
	return sandbox.ExecResult{}, nil
}

func TestSessionTurns(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "multi_tool.jsonl"), fixture(t, "resume.jsonl"), fixture(t, "subagent.jsonl")}}
	s := &Session{sb: f, model: "sonnet"}
	ctx := context.Background()

	r1, err := s.Turn(ctx, "1", "Print a book with Acme.")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := s.Turn(ctx, "1", "Now another.")
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"claude", "-p", "--output-format", "stream-json", "--verbose", "--dangerously-skip-permissions", "--model", "sonnet"}
	if !reflect.DeepEqual(f.calls[0], base) ||
		!reflect.DeepEqual(f.calls[1], append(append([]string{}, base...), "--resume", "6f1c2a3e-1111-4c1d-9a2b-000000000001")) {
		t.Fatalf("argv %q", f.calls)
	}
	if f.stdins[0] != "Print a book with Acme." || f.stdins[1] != "Now another." {
		t.Fatalf("stdin %q", f.stdins)
	}
	if r1.CostUSD != 0.1834 || abs(r2.CostUSD-0.0666) > 1e-9 || s.totalCost != 0.25 {
		t.Fatalf("costs %v %v", r1.CostUSD, r2.CostUSD)
	}
	if r2.Events.Commands[0].ID != 3 {
		t.Fatalf("command IDs don't continue across turns: %d", r2.Events.Commands[0].ID)
	}
	if string(r1.Raw) != string(fixture(t, "multi_tool.jsonl")) {
		t.Fatal("Raw isn't the stream as received")
	}
	// Arrival times: increasing through the turn.
	c := r1.Events.Commands
	if c[0].At <= 0 || c[1].At <= c[0].At || r1.Events.ToolCalls[0].At <= c[1].At {
		t.Fatalf("At offsets %v %v %v", c[0].At, c[1].At, r1.Events.ToolCalls[0].At)
	}

	// The third fixture has no claude_code_version: the session asks claude --version once.
	r3, err := s.Turn(ctx, "1", "Where is it?")
	if err != nil {
		t.Fatal(err)
	}
	if r3.Version != "2.1.336" || f.versions != 0 {
		// The session already knows the version from the earlier turns' init.
		t.Fatalf("version %q, asked %d times", r3.Version, f.versions)
	}
	if s.SessionID() != "5b5b5b5b-4444-4c1d-9a2b-000000000004" {
		t.Fatalf("session id %q", s.SessionID())
	}
}

func TestSessionVersionFallbackAndNoResult(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "subagent.jsonl"), fixture(t, "missing_result.jsonl")}}
	s := &Session{sb: f, model: "opus"}
	r, err := s.Turn(context.Background(), "1", "hi")
	if err != nil || r.Version != "2.1.336" || f.versions != 1 {
		t.Fatalf("version %q asked %d, err %v", r.Version, f.versions, err)
	}
	r, err = s.Turn(context.Background(), "1", "again")
	if !errors.Is(err, ErrNoResult) || r.Reply != "Starting the build." {
		t.Fatalf("err %v reply %q", err, r.Reply)
	}
}

func TestRawFieldsAreJSON(t *testing.T) {
	res, _ := Parse(fixture(t, "multi_tool.jsonl"))
	for _, tc := range res.Events.ToolCalls {
		if !json.Valid(tc.Args) || !json.Valid(tc.Result) {
			t.Fatalf("invalid JSON in %+v", tc)
		}
	}
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

func TestSessionWorkDir(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "multi_tool.jsonl")}, dir: "/work/app"}
	s := New(nil, "sonnet", WorkDir("/work/app"))
	s.sb = f
	if _, err := s.Turn(context.Background(), "1", "hi"); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("calls %v", f.calls)
	}
}

// The main conversation's text blocks are narrations, the reply's included; a subagent's aren't.
func TestParseNarrations(t *testing.T) {
	res, err := Parse(fixture(t, "multi_tool.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range res.Events.Narrations {
		got = append(got, n.Text)
	}
	want := []string{"I'll look at the project first.", "Writing the client.", "Done: print job 4242 is created."}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("narrations:\n got %q\nwant %q", got, want)
	}
	sub, err := Parse(fixture(t, "subagent.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if n := sub.Events.Narrations; len(n) != 1 || n[0].Text != sub.Reply {
		t.Errorf("a subagent's text is a narration: %+v", n)
	}
	// Arrival times are kept while a turn runs.
	p := newParser(nil)
	p.line(3*time.Second, []byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"Checking."}]},"parent_tool_use_id":null}`))
	p.line(4*time.Second, []byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"  "}]},"parent_tool_use_id":null}`))
	if n := p.res.Events.Narrations; len(n) != 1 || n[0].At != 3*time.Second || n[0].Text != "Checking." {
		t.Fatalf("narrations %+v", n)
	}
}

// Lines in Claude Code's shape (a Skill call, a Read, a WebSearch with its links and answer, the
// result): the skill is its own event, a Read is a read, WebSearch keeps its answer's text and
// domains, and the result's modelUsage is the turn's tokens.
func TestParseSkillReadSearchUsage(t *testing.T) {
	res, err := Parse(fixture(t, "skill_read_search.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Events.Skills) != 1 || res.Events.Skills[0].Name != "claude-api" {
		t.Fatalf("skills %+v", res.Events.Skills)
	}
	if len(res.Events.Reads) != 1 || res.Events.Reads[0].Path != "/work/node_modules/@acme/extract/README.md" {
		t.Fatalf("reads %+v", res.Events.Reads)
	}
	if len(res.Events.Searches) != 1 {
		t.Fatalf("searches %+v", res.Events.Searches)
	}
	s := res.Events.Searches[0]
	if len(s.Results) == 0 || !strings.Contains(s.Text, "Spinestack") || strings.Contains(s.Text, "Links: [") ||
		strings.HasPrefix(s.Text, "Web search results") {
		t.Fatalf("search text %q, results %v", s.Text, s.Results)
	}
	if len(s.Domains) == 0 || s.Domains[0] != "printguide.example" {
		t.Fatalf("domains %v", s.Domains)
	}
	// modelUsage: claude-sonnet-5-5's and claude-haiku-5-5's (the search's) tokens together.
	u := res.Usage
	if u == nil || u.Cached != 49137 || u.CacheWrite != 9485 || u.Input != 8+49137+9485+43089 || u.Output != 1867+2789 || u.Reasoning != 602 {
		t.Fatalf("usage %+v", u)
	}
}

func TestSearchTextIsCapped(t *testing.T) {
	long := strings.Repeat("é", 10000)
	got := searchText("Web search results for query: \"x\"\n\nLinks: [{\"url\":\"https://a.test\"}]\n\n" + long)
	if got != long {
		t.Fatal("header and links not dropped")
	}
	if c := rec.CapText(got); len(c) > rec.TextCap || !strings.HasSuffix(c, "…") || !utf8.ValidString(c) {
		t.Fatalf("cap: %d bytes", len(c))
	}
}

// modelUsage is a resumed conversation's running total (two turns of one conversation): a turn's
// Usage is its own share.
func TestSessionUsageIsTheTurns(t *testing.T) {
	result := func(cost float64, in, read, out int64) []byte {
		return []byte(fmt.Sprintf(`{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"s1","total_cost_usd":%v,`+
			`"usage":{"input_tokens":1,"cache_read_input_tokens":1,"output_tokens":1},`+
			`"modelUsage":{"claude-sonnet-5-5":{"inputTokens":%d,"outputTokens":%d,"cacheReadInputTokens":%d,"cacheCreationInputTokens":0,"costUSD":%v}}}`+"\n",
			cost, in, out, read, cost))
	}
	f := &fakeSandbox{t: t, turns: [][]byte{result(0.037384, 6, 47270, 1509), result(0.0533632, 10, 86032, 2284)}}
	s := &Session{sb: f}
	r1, err := s.Turn(context.Background(), "1", "a")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := s.Turn(context.Background(), "1", "b")
	if err != nil {
		t.Fatal(err)
	}
	if *r1.Usage != (rec.Usage{Input: 47276, Cached: 47270, Output: 1509}) {
		t.Fatalf("turn 1 %+v", *r1.Usage)
	}
	if *r2.Usage != (rec.Usage{Input: 86042 - 47276, Cached: 86032 - 47270, Output: 2284 - 1509}) {
		t.Fatalf("turn 2 %+v", *r2.Usage)
	}
}

// A call Claude Code refused (a "bash" for "Bash", in Claude Code's line shape, the
// command trimmed) is a rejected call, not a command; a tool that makes no event and succeeds
// (Grep) is nothing.
func TestParseRejectedToolCall(t *testing.T) {
	p := newParser(nil)
	p.line(2*time.Second, []byte(`{"type":"assistant","message":{"model":"claude-sonnet-5-5","id":"msg_011ChhLcNcRGmcfLMLfjV4da","type":"message","role":"assistant","content":[{"type":"tool_use","id":"toolu_01KFLfLeYRg7ixchFduKojwC","name":"bash","input":{"command":"cd /work && python3 - <<'E'\ns=open('server.js').read()\nE"}}]},"parent_tool_use_id":null}`))
	p.line(3*time.Second, []byte(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"<tool_use_error>Error: No such tool available: bash. Tool names are case-sensitive: call Bash instead.</tool_use_error>","is_error":true,"tool_use_id":"toolu_01KFLfLeYRg7ixchFduKojwC"}]},"parent_tool_use_id":null,"tool_use_result":"Error: No such tool available: bash. Tool names are case-sensitive: call Bash instead."}`))
	p.line(4*time.Second, []byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_2","name":"Grep","input":{"pattern":"x"}}]},"parent_tool_use_id":null}`))
	p.line(5*time.Second, []byte(`{"type":"user","message":{"content":[{"type":"tool_result","content":"No files found","tool_use_id":"toolu_2"}]},"parent_tool_use_id":null}`))
	rj := p.res.Events.Rejected
	if len(rj) != 1 || rj[0].Tool != "bash" || rj[0].At != 2*time.Second || !strings.Contains(string(rj[0].Args), "server.js") ||
		rj[0].Error != "No such tool available: bash. Tool names are case-sensitive: call Bash instead." {
		t.Fatalf("rejected %+v", rj)
	}
	if len(p.res.Events.Commands) != 0 {
		t.Fatalf("commands %+v", p.res.Events.Commands)
	}
}

// A turn cut off with no result reports no total: the running total stays, so the next turn
// is charged only its own share, not the first turn's again.
func TestCostAfterATurnWithNoResult(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "multi_tool.jsonl"), fixture(t, "missing_result.jsonl"), fixture(t, "resume.jsonl")}}
	s := &Session{sb: f, model: "sonnet"}
	ctx := context.Background()
	r1, _ := s.Turn(ctx, "1", "one")
	r2, err := s.Turn(ctx, "1", "two")
	if !errors.Is(err, ErrNoResult) {
		t.Fatalf("second turn: %v", err)
	}
	r3, _ := s.Turn(ctx, "1", "three")
	if r1.CostUSD != 0.1834 || r2.CostUSD != 0 || abs(r3.CostUSD-0.0666) > 1e-9 {
		t.Errorf("costs %v %v %v", r1.CostUSD, r2.CostUSD, r3.CostUSD)
	}
}

// An error result with no total cost keeps the running total too: the next turn isn't charged
// the earlier turns' cost again.
func TestCostAfterAnErrorResultWithNoTotal(t *testing.T) {
	noTotal := []byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"s1"}` + "\n")
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "multi_tool.jsonl"), noTotal, fixture(t, "resume.jsonl")}}
	s := &Session{sb: f, model: "sonnet"}
	ctx := context.Background()
	r1, _ := s.Turn(ctx, "1", "one")
	r2, _ := s.Turn(ctx, "1", "two")
	r3, _ := s.Turn(ctx, "1", "three")
	if r1.CostUSD != 0.1834 || r2.CostUSD != 0 || abs(r3.CostUSD-0.0666) > 1e-9 {
		t.Errorf("costs %v %v %v", r1.CostUSD, r2.CostUSD, r3.CostUSD)
	}
}

// A turn whose context ran out (the run's timeout) still reads the version, with a context of
// its own.
func TestVersionAfterTurnTimeout(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "subagent.jsonl")}}
	s := &Session{sb: f, model: "sonnet"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, _ := s.Turn(ctx, "1", "one")
	if res.Version != "2.1.336" {
		t.Errorf("version %q", res.Version)
	}
}

// failingExec is a fakeSandbox whose turn's docker exec fails after the output.
type failingExec struct{ *fakeSandbox }

func (f failingExec) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	res, _ := f.fakeSandbox.Exec(ctx, argv, opt)
	if argv[0] == "claude" && len(argv) > 1 && argv[1] == "-p" {
		return res, errors.New("docker went away")
	}
	return res, nil
}

// A turn whose exec failed says so and what the parse found (no result).
func TestExecErrorKeepsParseError(t *testing.T) {
	f := failingExec{&fakeSandbox{t: t, turns: [][]byte{fixture(t, "missing_result.jsonl")}}}
	s := &Session{sb: f, model: "sonnet"}
	_, err := s.Turn(context.Background(), "1", "one")
	if err == nil || !strings.Contains(err.Error(), "docker went away") || !errors.Is(err, ErrNoResult) {
		t.Errorf("err %v", err)
	}
}

// A line past lineio.MaxLine is cut, ended so the next event isn't glued to it in the kept
// transcript, and the turn says so for the run's notes; the events around it still parse.
func TestSessionTurnCutLine(t *testing.T) {
	long := append(append([]byte(`{"type":"assistant","pad":"`), bytes.Repeat([]byte("x"), lineio.MaxLine)...), "\"}\n"...)
	turn := append(long, fixture(t, "multi_tool.jsonl")...)
	f := &fakeSandbox{t: t, turns: [][]byte{turn}, chunk: 1 << 20}
	s := &Session{sb: f, model: "sonnet"}
	r, err := s.Turn(context.Background(), "1", "go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Cut, "1 line(s) of its output passed 32 MiB") || r.Reply == "" {
		t.Fatalf("cut %q, reply %q", r.Cut, r.Reply)
	}
	if i := bytes.IndexByte(r.Raw, '\n'); i != lineio.MaxLine || !bytes.HasPrefix(r.Raw[i+1:], fixture(t, "multi_tool.jsonl")[:20]) {
		t.Errorf("the cut line's end at %d", i)
	}
}
