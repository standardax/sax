package cursor

import (
	"context"
	"errors"
	"math"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// These fixtures (tools, resume, error, truncated) are written by hand in the shape cursor-agent
// 2026.12.04-3564be9 prints with `-p --output-format stream-json`: its print loop's event objects,
// and each tool call as the protobuf JSON (agent.v1.ToolCall, defaults emitted) its bundle's
// message schemas give. They cover what the live captures (live_test.go) don't: failures,
// subagents, skills, deletes, X search, per-call usage lines and a cut-off stream.

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type edit struct{ Path, Op string }

func edits(r harness.TurnResult) []edit {
	var out []edit
	for _, e := range r.Events.Edits {
		out = append(out, edit{e.Path, e.Op})
	}
	return out
}

func lines(cs []rec.Command) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Line)
	}
	return out
}

func TestParseTools(t *testing.T) {
	res, err := Parse(fixture(t, "tools.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if tr, _ := parse(fixture(t, "tools.jsonl")); tr.sessionID != "5d1c7e2a-0000-4000-8000-00000000003b" || tr.displayName != "Sonnet 5.5" {
		t.Fatalf("session %q model %q", tr.sessionID, tr.displayName)
	}
	// The reply is the text after the last tool call, its segments joined.
	if res.Reply != "Done: I saved the note n_1 and read the docs." {
		t.Fatalf("reply %q", res.Reply)
	}
	var narr []string
	for _, n := range res.Events.Narrations {
		narr = append(narr, n.Text)
	}
	if !reflect.DeepEqual(narr, []string{"I'll read the skill first.", "Done: I saved the note n_1 and read the docs."}) {
		t.Fatalf("narrations %q", narr)
	}
	// The subagent's command is recorded with the turn's own.
	if got := lines(res.Events.Commands); !reflect.DeepEqual(got, []string{"ls -la /work", "cat missing.txt", "curl -s https://example.com/quickstart"}) {
		t.Fatalf("commands %q", got)
	}
	c := res.Events.Commands
	if c[0].ExitCode != 0 || c[0].Output != "total 0\n" || c[1].ExitCode != 1 ||
		c[1].Output != "cat: missing.txt: No such file or directory\n" || !reflect.DeepEqual(c[0].Argv, []string{"ls", "-la", "/work"}) ||
		c[0].ID != 1 || c[2].ID != 3 || !c[2].TopLevel {
		t.Fatalf("commands %+v", c)
	}
	// An edit of a file with no content before creates it; a failed edit records nothing.
	if got := edits(res); !reflect.DeepEqual(got, []edit{{"notes.md", "create"}, {"README.md", "modify"}, {"tmp.txt", "delete"}}) {
		t.Fatalf("edits %v", got)
	}
	var reads []string
	for _, r := range res.Events.Reads {
		reads = append(reads, r.Path)
	}
	if !reflect.DeepEqual(reads, []string{"/home/agent/.claude/skills/notes/SKILL.md", "/work/README.md"}) {
		t.Fatalf("reads %q", reads)
	}
	if len(res.Events.Skills) != 1 || res.Events.Skills[0].Name != "notes" {
		t.Fatalf("skills %+v", res.Events.Skills)
	}
	s := res.Events.Searches
	if len(s) != 1 || s[0].Query != "notes api docs" ||
		!reflect.DeepEqual(s[0].Results, []string{"https://docs.example.com/notes", "https://example.com/quickstart"}) ||
		!reflect.DeepEqual(s[0].Domains, []string{"docs.example.com", "example.com"}) || len(s[0].Hits) != 3 ||
		s[0].Hits[0].Title != "Notes API" || s[0].Hits[0].Excerpt != "The Notes API stores notes." {
		t.Fatalf("searches %+v", s)
	}
	f := res.Events.Fetches
	if len(f) != 2 || f[0].URL != "https://docs.example.com/notes" || f[0].Status != 200 ||
		f[1].Status != 0 || f[1].Note != "Cursor's fetch failed: HTTP 503" {
		t.Fatalf("fetches %+v", f)
	}
	tc := res.Events.ToolCalls
	if len(tc) != 4 {
		t.Fatalf("tool calls %+v", tc)
	}
	if tc[0].Server != "notes" || tc[0].Tool != "add_note" || string(tc[0].Args) != `{"title":"first","body":"hello"}` ||
		string(tc[0].Result) != `{"id":"n_1"}` || tc[0].IsError {
		t.Fatalf("add_note %+v", tc[0])
	}
	if tc[1].Tool != "list_notes" || string(tc[1].Result) != `{"text":"first"}` || string(tc[1].Args) != `{}` {
		t.Fatalf("list_notes %+v %s", tc[1], tc[1].Result)
	}
	if tc[2].Tool != "delete_note" || !tc[2].IsError || string(tc[2].Result) != `{"text":"note n_9 not found"}` {
		t.Fatalf("delete_note %+v", tc[2])
	}
	// A tool sax doesn't map is a ToolCall with no server; grep isn't an event.
	if tc[3].Server != "" || tc[3].Tool != "generateImage" || string(tc[3].Args) != `{"prompt":"a cat"}` {
		t.Fatalf("other tool %+v", tc[3])
	}
	// The result's usage is the turn's, over the model calls' sum; input counts the cache.
	if res.Usage == nil || *res.Usage != (rec.Usage{Input: 9500, Cached: 7000, CacheWrite: 500, Output: 200, Reasoning: 40}) {
		t.Fatalf("usage %+v", res.Usage)
	}
}

func TestParseResumeUsesModelCalls(t *testing.T) {
	res, err := Parse(fixture(t, "resume.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// No usage on the result: the model calls' reports are summed.
	if res.Reply != "The note n_1, titled first." || res.Usage == nil || *res.Usage != (rec.Usage{Input: 9300, Cached: 9000, Output: 20}) {
		t.Fatalf("resume %q %+v", res.Reply, res.Usage)
	}
}

func TestParseErrors(t *testing.T) {
	_, err := Parse(fixture(t, "error.jsonl"))
	var te *common.TurnError
	if !errors.As(err, &te) || te.Detail != "Usage limit reached for this model." {
		t.Fatalf("error: %v", err)
	}
	res, err := Parse(fixture(t, "truncated.jsonl"))
	if !errors.Is(err, ErrNoResult) {
		t.Fatalf("truncated: %v", err)
	}
	// A command still running when the stream ended is recorded as it was.
	if len(res.Events.Commands) != 1 || res.Events.Commands[0].ExitCode != 1 || res.Reply != "Running the tests." || res.Usage != nil {
		t.Fatalf("truncated result %+v %q", res.Events.Commands, res.Reply)
	}
	if _, err := Parse(nil); !errors.Is(err, ErrNoResult) {
		t.Fatalf("empty: %v", err)
	}
	// A completed shell call with no outcome isn't a success; a result whose usage is smaller than
	// the model calls' sum gives way to the sum.
	odd := `{"type":"tool_call","subtype":"completed","call_id":"s1","tool_call":{"shellToolCall":{"args":{"command":"true"}}}}
{"type":"usage","subtype":"model_call","usage":{"inputTokens":100,"outputTokens":10}}
{"type":"usage","subtype":"model_call","usage":{"inputTokens":200,"outputTokens":20}}
{"type":"result","subtype":"success","is_error":false,"result":"ok","usage":{"inputTokens":200,"outputTokens":20}}
`
	res, err = Parse([]byte(odd))
	if err != nil || len(res.Events.Commands) != 1 || res.Events.Commands[0].ExitCode != 1 || res.Usage == nil || res.Usage.Input != 300 || res.Usage.Output != 30 {
		t.Fatalf("no outcome %v %+v %+v", err, res.Events.Commands, res.Usage)
	}
	// A read of a skill that never finished is a read, not a skill load.
	res, _ = Parse([]byte(`{"type":"tool_call","subtype":"started","call_id":"r1","tool_call":{"readToolCall":{"args":{"path":"/home/agent/.claude/skills/notes/SKILL.md"}}}}` + "\n"))
	if len(res.Events.Reads) != 1 || len(res.Events.Skills) != 0 {
		t.Fatalf("unfinished skill read %+v", res.Events)
	}
	// An MCP call still running when the stream ended isn't a success.
	cut := `{"type":"tool_call","subtype":"started","call_id":"m1","tool_call":{"mcpToolCall":{"args":{"providerIdentifier":"notes","toolName":"add_note","args":{}}}}}` + "\n"
	res, _ = Parse([]byte(cut))
	if tc := res.Events.ToolCalls; len(tc) != 1 || !tc[0].IsError || tc[0].Tool != "add_note" {
		t.Fatalf("unfinished MCP call %+v", tc)
	}
}

type fakeSandbox struct {
	t     *testing.T
	turns [][]byte
	calls [][]string
	asked int
	exit  int
}

func (f *fakeSandbox) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if reflect.DeepEqual(argv, []string{"cursor-agent", "--version"}) {
		f.asked++
		return sandbox.ExecResult{Stdout: []byte("2026.12.04-3564be9\n")}, nil
	}
	f.calls = append(f.calls, argv)
	if opt.Dir != "/work" || opt.Stdout == nil || opt.Stdin != nil {
		f.t.Fatalf("options %+v", opt)
	}
	out := f.turns[0]
	f.turns = f.turns[1:]
	for len(out) > 0 {
		n := min(53, len(out))
		opt.Stdout.Write(out[:n])
		out = out[n:]
		time.Sleep(20 * time.Microsecond)
	}
	return sandbox.ExecResult{ExitCode: f.exit, Stderr: []byte("boom")}, nil
}

func TestSessionTurns(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "tools.jsonl"), fixture(t, "resume.jsonl")}}
	prices := map[string]price.Price{"sonnet-5.5": {Input: 2, CachedInput: 0.2, CacheWrite: 2.5, Output: 10}}
	s := New(f, "sonnet-5.5")
	s.prices = prices
	if s.SessionID() != "" {
		t.Fatalf("session id before a turn: %q", s.SessionID())
	}
	r1, err := s.Turn(context.Background(), "1", "Do the steps.")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := s.Turn(context.Background(), "1", "--what did it say?")
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"cursor-agent", "-p", "--output-format", "stream-json", "--force", "--trust", "--approve-mcps",
		"--sandbox", "disabled", "--disable-auto-update", "--model", "sonnet-5.5"}
	// The message follows "--", so one starting with a dash is never a flag; the second turn
	// resumes the chat the first one's stream named.
	if !reflect.DeepEqual(f.calls[0], append(append([]string{}, base...), "--", "Do the steps.")) ||
		!reflect.DeepEqual(f.calls[1], append(append([]string{}, base...), "--resume", "5d1c7e2a-0000-4000-8000-00000000003b", "--", "--what did it say?")) {
		t.Fatalf("argv %q", f.calls)
	}
	if r1.Version != "2026.12.04-3564be9" || r2.Version != r1.Version || f.asked != 1 {
		t.Fatalf("version %q %q asked %d", r1.Version, r2.Version, f.asked)
	}
	// Its tokens, and its one web search at price.HighestWebSearch (the price has none).
	cost := (float64(9500-7000-500)*2+7000*0.2+500*2.5+200*10)/1e6 + price.HighestWebSearch/1e3
	if r1.Unpriced != "" || math.Abs(r1.CostUSD-cost) > 1e-12 || r1.Model != "sonnet-5.5" ||
		!slices.Equal(r1.Notes, []string{"cursor: Cursor named the model Sonnet 5.5"}) || !slices.Equal(r1.NoteOnce, r1.Notes) {
		t.Fatalf("cost %v want %v, model %q, notes %q", r1.CostUSD, cost, r1.Model, r1.Notes)
	}
	if r2.Events.Commands != nil || r1.Events.Commands[2].ID != 3 || string(r1.Raw) != string(fixture(t, "tools.jsonl")) {
		t.Fatalf("second turn %+v", r2.Events)
	}
	c := r1.Events.Commands
	if c[1].At <= c[0].At {
		t.Fatalf("At %v %v", c[0].At, c[1].At)
	}

	// With no model asked for, Cursor chooses: the turn's model is its display name, priced only
	// when the table names it.
	f = &fakeSandbox{t: t, turns: [][]byte{fixture(t, "resume.jsonl"), fixture(t, "resume.jsonl")}}
	s = New(f, "")
	s.prices = prices
	r, err := s.Turn(context.Background(), "1", "x")
	if err != nil || r.Model != "Sonnet 5.5" || r.Unpriced != "Sonnet 5.5" || !slices.Contains(r.NoteOnce, harness.PriceNote("Sonnet 5.5")) ||
		r.CostUSD != 0 || len(f.calls[0]) != 12 {
		t.Fatalf("no model: %v %q %q %q", err, r.Model, r.Unpriced, f.calls[0])
	}
	s = New(f, "")
	s.prices = map[string]price.Price{"Sonnet 5.5": {Input: 1}}
	r, err = s.Turn(context.Background(), "1", "x")
	if err != nil || r.Unpriced != "" || r.CostUSD != 300.0/1e6 {
		t.Fatalf("display name priced: %v %q %v", err, r.Unpriced, r.CostUSD)
	}

	// A non-zero exit after a result fails the turn with stderr.
	f = &fakeSandbox{t: t, turns: [][]byte{fixture(t, "resume.jsonl")}, exit: 2}
	_, err = New(f, "").Turn(context.Background(), "1", "x")
	var te *common.TurnError
	if !errors.As(err, &te) || !strings.Contains(te.Detail, "exited 2: boom") {
		t.Fatalf("exit: %v", err)
	}
}

// A message too long for one command-line argument (print mode takes the prompt only as one) is
// refused before anything runs.
func TestTurnRefusesAnOverlongMessage(t *testing.T) {
	f := &fakeSandbox{t: t}
	_, err := New(f, "").Turn(context.Background(), "1", strings.Repeat("x", MaxMessage+1))
	if err == nil || !strings.Contains(err.Error(), "too long") || len(f.calls) != 0 {
		t.Fatalf("err %v calls %d", err, len(f.calls))
	}
}

// A fetch whose outcome is any failure (not only error or rejected) says so in its note, naming
// the outcome when Cursor gives no message.
func TestParseFetchFailureNotes(t *testing.T) {
	for kind, want := range map[string]string{"timeout": "Cursor's fetch failed: timeout", "failure": "Cursor's fetch failed: refused"} {
		body := `{}`
		if kind == "failure" {
			body = `{"error":"refused"}`
		}
		tc := `{"webFetchToolCall":{"args":{"url":"https://x.example/"},"result":{"` + kind + `":` + body + `}}}`
		stream := `{"type":"tool_call","subtype":"started","call_id":"f","tool_call":` + tc + "}\n" +
			`{"type":"tool_call","subtype":"completed","call_id":"f","tool_call":` + tc + "}\n" +
			`{"type":"result","subtype":"success","is_error":false,"result":"done"}` + "\n"
		res, _ := Parse([]byte(stream))
		if len(res.Events.Fetches) != 1 || res.Events.Fetches[0].Status != 0 || res.Events.Fetches[0].Note != want {
			t.Errorf("%s: fetches %+v", kind, res.Events.Fetches)
		}
	}
}

// The run's key goes on Cursor's command line, before the message, never after "--".
func TestArgvAPIKey(t *testing.T) {
	got := strings.Join(Argv("m", "key_0123456789abcdef", "", "hi"), " ")
	if !strings.Contains(got, " --api-key key_0123456789abcdef --model m -- hi") {
		t.Errorf("argv %s", got)
	}
	if strings.Contains(strings.Join(Argv("m", "", "", "hi"), " "), "--api-key") {
		t.Error("--api-key with no key")
	}
}
