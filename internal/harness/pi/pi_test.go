package pi

import (
	"context"
	"errors"
	"math"
	"os"
	"reflect"
	"regexp"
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

// The fixtures tools, resume and skill are Pi 1.8.0's `--mode json` output, recorded in
// sax/pi:1.8.0-r4 (tools and resume on anthropic/claude-sonnet-5-5, the second resuming the first
// by session ID; skill on openai/gpt-6.2-sol, with a skill in ~/.claude/skills), with a local MCP
// server named notes, reached from codemode scripts (Pi's default for MCP tools). They're trimmed
// of what the parser never reads: message_update and tool_execution_update lines, the system and
// tool-result messages, and agent_end's and turn_end's copies of the messages. error, truncated and
// retry are written by hand in their shape.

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
	tr, _ := parse(fixture(t, "tools.jsonl"))
	if tr.sessionID != "0b6c1f3e-0000-4000-9000-000000000031" || res.Model != "anthropic/claude-sonnet-5-5" ||
		!strings.HasPrefix(res.Reply, "I ran all the steps except the web search") {
		t.Fatalf("result %q %q %q", tr.sessionID, res.Model, res.Reply)
	}
	if want := (rec.Usage{Input: 33316, Cached: 28340, CacheWrite: 4958, Output: 807}); *res.Usage != want {
		t.Fatalf("usage %+v", *res.Usage)
	}
	c := res.Events.Commands
	if !reflect.DeepEqual(lines(c), []string{"ls -la", "cat missing-file.txt", "curl -sL https://example.com | grep -i '<title>'", "rm a.txt"}) {
		t.Fatalf("commands %v", lines(c))
	}
	if c[1].ExitCode != 1 || c[1].Output != "cat: missing-file.txt: No such file or directory\n" || c[3].Output != "" || c[3].ID != 4 {
		t.Fatalf("commands %+v", c)
	}
	if got := edits(res); !reflect.DeepEqual(got, []edit{{"a.txt", "create"}, {"a.txt", "modify"}}) {
		t.Fatalf("edits %v", got)
	}
	if r := res.Events.Reads; len(r) != 1 || r[0].Path != "a.txt" {
		t.Fatalf("reads %+v", r)
	}
	// The MCP call made from a codemode script; the scripts themselves (one only searched the
	// tools) aren't events.
	tc := res.Events.ToolCalls
	if len(tc) != 1 || tc[0].Server != "notes" || tc[0].Tool != "lookup" || string(tc[0].Args) != `{"key":"groceries"}` ||
		string(tc[0].Result) != `{"text":"note groceries: buy milk"}` {
		t.Fatalf("tool calls %+v", tc)
	}
	if n := res.Events.Narrations; len(n) != 2 || n[0].Text != "Step 7 skipped (no search tool)." || n[1].Text != res.Reply {
		t.Fatalf("narrations %+v", n)
	}
}

func TestParseSkillAndResume(t *testing.T) {
	res, err := Parse(fixture(t, "skill.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if s := res.Events.Skills; len(s) != 1 || s[0].Name != "greeting" {
		t.Fatalf("skills %+v", s)
	}
	if r := res.Events.Reads; len(r) != 2 || r[1].Path != "/home/agent/.claude/skills/greeting/SKILL.md" {
		t.Fatalf("reads %+v", r)
	}
	if res.Model != "openai/gpt-6.2-sol" || !strings.HasSuffix(res.Reply, "Ahoy there") || res.Usage == nil || res.Usage.Output != 349 {
		t.Fatalf("result %q %q %+v", res.Model, res.Reply, res.Usage)
	}
	res, err = Parse(fixture(t, "resume.jsonl"))
	if err != nil || res.Reply != "hello world" || *res.Usage != (rec.Usage{Input: 5079, Cached: 4958, CacheWrite: 117, Output: 5}) {
		t.Fatalf("resume %v %q %+v", err, res.Reply, res.Usage)
	}
}

func TestSkillPath(t *testing.T) {
	for p, want := range map[string]string{
		"/home/agent/.claude/skills/greeting/SKILL.md":    "greeting",
		"~/.pi/agent/skills/pdf-tools/SKILL.md":           "pdf-tools",
		"/home/agent/.agents/skills/group/notes/SKILL.md": "notes",
		"/work/skills/greeting/SKILL.md":                  "",
		"/home/agent/.claude/skills/greeting/README.md":   "",
		"/work/x/home/agent/.claude/skills/foo/SKILL.md":  "", // a copy in the workspace isn't a skill read
	} {
		got := ""
		if m := skillPath.FindStringSubmatch(p); m != nil {
			got = m[1]
		}
		if got != want {
			t.Errorf("%s: %q", p, got)
		}
	}
}

func TestParseFailures(t *testing.T) {
	_, err := Parse(fixture(t, "error.jsonl"))
	var te *common.TurnError
	if !errors.As(err, &te) || !strings.Contains(te.Detail, "invalid x-api-key") {
		t.Fatalf("error turn: %v", err)
	}
	_, err = Parse(fixture(t, "retry.jsonl"))
	if !errors.As(err, &te) || !strings.Contains(te.Detail, "retries gave up: 529 overloaded") {
		t.Fatalf("retry: %v", err)
	}
	res, err := Parse(fixture(t, "truncated.jsonl"))
	if !errors.Is(err, ErrNoResult) || !strings.Contains(err.Error(), "toolUse") {
		t.Fatalf("truncated: %v", err)
	}
	// Calls still running are recorded as they were: the command unfinished, the write as started.
	if c := res.Events.Commands; len(c) != 1 || c[0].ExitCode != 1 || c[0].Line != "npm install acme-notes" {
		t.Fatalf("commands %+v", c)
	}
	if got := edits(res); !reflect.DeepEqual(got, []edit{{"app.js", "create"}}) {
		t.Fatalf("edits %v", got)
	}
	if *res.Usage != (rec.Usage{Input: 1000, Cached: 100, Output: 40, Reasoning: 12}) || res.Reply != "Installing the SDK." {
		t.Fatalf("truncated result %+v %q", res.Usage, res.Reply)
	}
	if _, err := Parse(nil); !errors.Is(err, ErrNoResult) {
		t.Fatalf("empty: %v", err)
	}
}

type fakeSandbox struct {
	t      *testing.T
	turns  [][]byte
	calls  [][]string
	stdins []string
	asked  int
}

func (f *fakeSandbox) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if reflect.DeepEqual(argv, []string{"pi", "--version"}) {
		f.asked++
		return sandbox.ExecResult{Stdout: []byte("1.8.0\n")}, nil
	}
	f.calls = append(f.calls, argv)
	f.stdins = append(f.stdins, string(opt.Stdin))
	if opt.Dir != "/work" || opt.Stdout == nil {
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
	return sandbox.ExecResult{}, nil
}

func TestSessionTurns(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "tools.jsonl"), fixture(t, "resume.jsonl")}}
	prices := map[string]price.Price{"claude-sonnet-5-5": {Input: 2, CachedInput: 0.2, CacheWrite: 2.5, Output: 10}}
	s := New(f, "anthropic/claude-sonnet-5-5")
	s.prices = prices
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(s.SessionID()) {
		t.Fatalf("session id %q", s.SessionID())
	}
	r1, err := s.Turn(context.Background(), "1", "Do the steps.")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := s.Turn(context.Background(), "1", "--what did it say?")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"pi", "--mode", "json", "-p", "--session-id", s.SessionID(), "--provider", "anthropic", "--model", "claude-sonnet-5-5"}
	if !reflect.DeepEqual(f.calls[0], want) || !reflect.DeepEqual(f.calls[1], want) {
		t.Fatalf("argv %q", f.calls)
	}
	if f.stdins[0] != "Do the steps." || f.stdins[1] != "--what did it say?" {
		t.Fatalf("stdin %q", f.stdins)
	}
	if r1.Version != "1.8.0" || r2.Version != "1.8.0" || f.asked != 1 {
		t.Fatalf("version %q %q asked %d", r1.Version, r2.Version, f.asked)
	}
	cost := (float64(33316-28340-4958)*2 + 28340*0.2 + 4958*2.5 + 807*10) / 1e6
	if r1.Unpriced != "" || r1.Notes != nil || math.Abs(r1.CostUSD-cost) > 1e-12 {
		t.Fatalf("cost %v want %v", r1.CostUSD, cost)
	}
	if r2.Events.Commands != nil || r1.Events.Commands[3].ID != 4 || string(r1.Raw) != string(fixture(t, "tools.jsonl")) {
		t.Fatalf("second turn %+v", r2.Events)
	}
	c := r1.Events.Commands
	if c[1].At <= c[0].At || c[3].At <= c[2].At {
		t.Fatalf("At %v", []time.Duration{c[0].At, c[1].At, c[2].At, c[3].At})
	}
	// A model ID with slashes of its own goes whole to --model; Name renames it.
	f = &fakeSandbox{t: t, turns: [][]byte{fixture(t, "resume.jsonl")}}
	s = New(f, "example/vendor/model-x")
	s.name = "example/vendor/model-x"
	s.id = "s1"
	r, _ := s.Turn(context.Background(), "1", "x")
	if !reflect.DeepEqual(f.calls[0][4:], []string{"--session-id", "s1", "--provider", "example", "--model", "vendor/model-x"}) ||
		r.Model != "example/vendor/model-x" || r.Unpriced != "example/vendor/model-x" || !slices.Contains(r.NoteOnce, harness.PriceNote(r.Model)) {
		t.Fatalf("argv %q model %q", f.calls[0], r.Model)
	}
}

// A file read as /work/a.txt and then written as a.txt is one file: the write modifies it.
func TestParseOnePathTwoSpellings(t *testing.T) {
	tr := `{"type":"tool_execution_start","toolCallId":"r1","toolName":"read","args":{"path":"/work/a.txt"}}
{"type":"tool_execution_end","toolCallId":"r1","toolName":"read","result":{"content":[{"type":"text","text":"x"}]},"isError":false}
{"type":"tool_execution_start","toolCallId":"w1","toolName":"write","args":{"path":"a.txt","content":"y"}}
{"type":"tool_execution_end","toolCallId":"w1","toolName":"write","result":{"content":[{"type":"text","text":"ok"}]},"isError":false}
`
	res, _ := Parse([]byte(tr))
	if got := edits(res); !reflect.DeepEqual(got, []edit{{"a.txt", "modify"}}) {
		t.Fatalf("edits %v", got)
	}
}

// A read that failed (the file isn't there) doesn't make a later write of it a "modify".
func TestFailedReadDoesntTouch(t *testing.T) {
	tr := `{"type":"tool_execution_start","toolCallId":"r1","toolName":"read","args":{"path":"/work/new.txt"}}
{"type":"tool_execution_end","toolCallId":"r1","toolName":"read","result":{"content":[{"type":"text","text":"ENOENT"}]},"isError":true}
{"type":"tool_execution_start","toolCallId":"w1","toolName":"write","args":{"path":"new.txt","content":"y"}}
{"type":"tool_execution_end","toolCallId":"w1","toolName":"write","result":{"content":[{"type":"text","text":"ok"}]},"isError":false}
`
	res, _ := Parse([]byte(tr))
	if got := edits(res); !reflect.DeepEqual(got, []edit{{"new.txt", "create"}}) {
		t.Fatalf("edits %v", got)
	}
}

// Pi's exit trailer: its code, and the output before it with one newline (none when there's
// none); a code past an int is no code.
func TestExitTrailer(t *testing.T) {
	for in, want := range map[string]struct {
		code int
		out  string
	}{
		"out\n\nCommand exited with code 2":             {2, "out\n"},
		"Command exited with code 1":                    {1, ""},
		"Command exited with code 99999999999999999999": {-1, ""},
		"(no output)": {-1, ""},
		"plain":       {-1, "plain"},
	} {
		if code, out := exitTrailer(in); code != want.code || out != want.out {
			t.Errorf("%q: %d %q", in, code, out)
		}
	}
}
