package opencode

import (
	"context"
	"errors"
	"fmt"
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

// The fixtures tools, resume and patch_skill are OpenCode 1.19.6's `run --format json` output,
// recorded in sax/opencode:1.19.6-r4 (tools and resume on anthropic/claude-sonnet-5-5, the second
// resuming the first; patch_skill on openai/gpt-6.1-sol, whose edits are apply_patch calls), with
// a local MCP server named notes. error, truncated, task_invalid and child_export (a subagent's
// session as `opencode export` prints it) are written by hand in their shape.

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

// subagentNote is the turn's note (once per session) that a subagent's session wasn't read, "" for none.
func subagentNote(r harness.TurnResult) string {
	for _, n := range r.NoteOnce {
		if strings.HasPrefix(n, "opencode: ") && strings.Contains(n, "subagent") {
			return n
		}
	}
	return ""
}

func lines(cs []rec.Command) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Line)
	}
	return out
}

func TestParseTools(t *testing.T) {
	res, err := Parse(fixture(t, "tools.jsonl"), "notes")
	if err != nil {
		t.Fatal(err)
	}
	if tr, _ := parse(fixture(t, "tools.jsonl"), "notes"); tr.sessionID != "ses_dbb12c6e5ffeTlroDPSoteeS0C" || !strings.HasPrefix(res.Reply, "I ran all the steps except the web search") {
		t.Fatalf("result %q %q", tr.sessionID, res.Reply)
	}
	// Nine steps' tokens summed: input 20 uncached, 89589 cache reads, 11596 cache writes; output
	// 600 and reasoning 19, which OpenCode counts apart.
	if want := (rec.Usage{Input: 101205, Cached: 89589, CacheWrite: 11596, Output: 619, Reasoning: 19}); *res.Usage != want {
		t.Fatalf("usage %+v", *res.Usage)
	}
	c := res.Events.Commands
	if !reflect.DeepEqual(lines(c), []string{"ls -la", "cat missing-file.txt", "rm a.txt"}) {
		t.Fatalf("commands %v", lines(c))
	}
	if c[0].ExitCode != 0 || !strings.HasPrefix(c[0].Output, "total 8\n") || !c[0].TopLevel || c[0].ID != 1 ||
		!reflect.DeepEqual(c[0].Argv, []string{"ls", "-la"}) {
		t.Fatalf("command 0 %+v", c[0])
	}
	if c[1].ExitCode != 1 || c[1].Output != "cat: missing-file.txt: No such file or directory\n" {
		t.Fatalf("command 1 %+v", c[1])
	}
	if c[2].Output != "" || c[2].ID != 3 { // "(no output)" is OpenCode's, not the command's
		t.Fatalf("command 2 %+v", c[2])
	}
	if got := edits(res); !reflect.DeepEqual(got, []edit{{"a.txt", "create"}, {"a.txt", "modify"}}) {
		t.Fatalf("edits %v", got)
	}
	if r := res.Events.Reads; len(r) != 1 || r[0].Path != "/work/a.txt" {
		t.Fatalf("reads %+v", r)
	}
	if f := res.Events.Fetches; len(f) != 1 || f[0].URL != "https://example.com" || f[0].Status != 200 {
		t.Fatalf("fetches %+v", f)
	}
	tc := res.Events.ToolCalls
	if len(tc) != 1 || tc[0].Server != "notes" || tc[0].Tool != "lookup" || string(tc[0].Args) != `{"key":"groceries"}` ||
		string(tc[0].Result) != `{"text":"note groceries: buy milk"}` || tc[0].IsError {
		t.Fatalf("tool calls %+v", tc)
	}
	if n := res.Events.Narrations; len(n) != 1 || n[0].Text != res.Reply {
		t.Fatalf("narrations %+v", n)
	}
	if len(res.Events.Searches)+len(res.Events.Skills)+len(res.Events.Rejected) != 0 {
		t.Fatalf("events %+v", res.Events)
	}
	// Without the server's name, the call is a tool of OpenCode's own.
	res, _ = Parse(fixture(t, "tools.jsonl"))
	if tc := res.Events.ToolCalls; len(tc) != 1 || tc[0].Server != "" || tc[0].Tool != "notes_lookup" {
		t.Fatalf("unsplit tool call %+v", tc)
	}
}

func TestParsePatchAndSkill(t *testing.T) {
	res, err := Parse(fixture(t, "patch_skill.jsonl"), "notes")
	if err != nil {
		t.Fatal(err)
	}
	if res.Reply != "Ahoy there" {
		t.Fatalf("reply %q", res.Reply)
	}
	if got := edits(res); !reflect.DeepEqual(got, []edit{{"a.txt", "create"}, {"a.txt", "modify"}}) {
		t.Fatalf("edits %v", got)
	}
	if s := res.Events.Skills; len(s) != 1 || s[0].Name != "greeting" {
		t.Fatalf("skills %+v", s)
	}
	if n := res.Events.Narrations; len(n) != 2 || !strings.HasPrefix(n[0].Text, "Completed steps 1–9") || n[1].Text != "Ahoy there" {
		t.Fatalf("narrations %+v", n)
	}
	if len(res.Events.Commands) != 3 || len(res.Events.Fetches) != 1 || len(res.Events.ToolCalls) != 1 {
		t.Fatalf("events %+v", res.Events)
	}
}

func TestPatchFilesFromThePatch(t *testing.T) {
	got := patchFiles(nil, "*** Begin Patch\n*** Add File: /work/n.txt\n+x\n*** Update File: /work/m.txt\n*** Move to: /work/m2.txt\n@@\n-a\n+b\n*** Delete File: /work/d.txt\n*** End Patch")
	want := []patchFile{{"/work/n.txt", "create"}, {"/work/m.txt", "modify"}, {"/work/m2.txt", "create"}, {"/work/d.txt", "delete"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	got = patchFiles([]byte(`{"files":[{"filePath":"/work/a","type":"move","movePath":"/work/b"},{"filePath":"/work/c","type":"delete"}]}`), "")
	if want := []patchFile{{"/work/a", "delete"}, {"/work/b", "create"}, {"/work/c", "delete"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
}

func TestParseFailures(t *testing.T) {
	res, err := Parse(fixture(t, "error.jsonl"))
	var te *common.TurnError
	if !errors.As(err, &te) || te.Detail != "APIError: invalid x-api-key" {
		t.Fatalf("error turn: %v", err)
	}
	res, err = Parse(fixture(t, "truncated.jsonl"))
	if !errors.Is(err, ErrNoResult) || !strings.Contains(err.Error(), "tool-calls") {
		t.Fatalf("truncated: %v", err)
	}
	// What it did before the cut is kept.
	if len(res.Events.Commands) != 1 || res.Reply != "Let me look around first." || res.Usage == nil || res.Usage.Input != 10 {
		t.Fatalf("truncated result %+v", res)
	}
	if _, err := Parse(nil); !errors.Is(err, ErrNoResult) {
		t.Fatalf("empty: %v", err)
	}
}

func TestParseRejectedSearchAndFailedEdit(t *testing.T) {
	res, err := Parse(fixture(t, "task_invalid.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if r := res.Events.Rejected; len(r) != 1 || r[0].Tool != "Bash" || !strings.HasPrefix(r[0].Error, "Model tried to call unavailable tool") {
		t.Fatalf("rejected %+v", r)
	}
	if len(res.Events.Edits) != 0 {
		t.Fatalf("a failed edit was recorded: %+v", res.Events.Edits)
	}
	s := res.Events.Searches
	if len(s) != 1 || s[0].Query != "acme notes api" || !reflect.DeepEqual(s[0].Results, []string{"https://www.docs.notes.example/api", "https://blog.example.org/post?x=1"}) ||
		!reflect.DeepEqual(s[0].Domains, []string{"docs.notes.example", "blog.example.org"}) || !strings.HasPrefix(s[0].Text, "Title: Acme Notes API") {
		t.Fatalf("searches %+v", s)
	}
}

type fakeSandbox struct {
	t      *testing.T
	turns  [][]byte
	calls  [][]string
	stdins []string
	export []byte
	asked  []string
}

func (f *fakeSandbox) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	switch {
	case reflect.DeepEqual(argv, []string{"opencode", "--version"}):
		f.asked = append(f.asked, "version")
		return sandbox.ExecResult{Stdout: []byte("1.19.6\n")}, nil
	case len(argv) == 3 && argv[1] == "export":
		f.asked = append(f.asked, "export "+argv[2])
		if ctx.Err() != nil {
			return sandbox.ExecResult{}, ctx.Err()
		}
		if argv[2] == "ses_slow" {
			<-ctx.Done() // an export that hangs until its time is up
			return sandbox.ExecResult{}, ctx.Err()
		}
		if f.export == nil {
			return sandbox.ExecResult{ExitCode: 1, Stderr: []byte("Session not found")}, nil
		}
		return sandbox.ExecResult{Stdout: f.export}, nil
	}
	f.calls = append(f.calls, argv)
	f.stdins = append(f.stdins, string(opt.Stdin))
	if opt.Dir != "/work/app" || opt.Stdout == nil {
		f.t.Fatalf("options %+v", opt)
	}
	out := f.turns[0]
	f.turns = f.turns[1:]
	for len(out) > 0 {
		n := min(41, len(out))
		opt.Stdout.Write(out[:n])
		out = out[n:]
		time.Sleep(50 * time.Microsecond)
	}
	return sandbox.ExecResult{}, nil
}

func TestSessionTurns(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "tools.jsonl"), fixture(t, "resume.jsonl")}}
	prices := map[string]price.Price{"claude-sonnet-5-5": {Input: 2, CachedInput: 0.2, CacheWrite: 2.5, Output: 10}}
	s := New(f, "anthropic/claude-sonnet-5-5")
	s.dir = "/work/app"
	s.prices = prices
	s.MCPServers("notes")
	r1, err := s.Turn(context.Background(), "1", "Do the steps.")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := s.Turn(context.Background(), "1", "-what did it say?")
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"opencode", "run", "--format", "json", "--auto", "--model", "anthropic/claude-sonnet-5-5"}
	if !reflect.DeepEqual(f.calls[0], base) || !reflect.DeepEqual(f.calls[1], append(append([]string{}, base...), "--session", "ses_dbb12c6e5ffeTlroDPSoteeS0C")) {
		t.Fatalf("argv %q", f.calls)
	}
	if f.stdins[0] != "Do the steps." || f.stdins[1] != "-what did it say?" {
		t.Fatalf("stdin %q", f.stdins)
	}
	if r1.Version != "1.19.6" || r2.Version != "1.19.6" || strings.Join(f.asked, ",") != "version" {
		t.Fatalf("version %q %q, asked %v", r1.Version, r2.Version, f.asked)
	}
	// Uncached input (input less cache reads and writes) at the input price, cache reads at the cached
	// price, cache writes at the cache-write price.
	want := (float64(101205-89589-11596)*2 + 89589*0.2 + 11596*2.5 + 619*10) / 1e6
	if r1.Unpriced != "" || r1.Notes != nil || math.Abs(r1.CostUSD-want) > 1e-12 || r1.Model != "anthropic/claude-sonnet-5-5" {
		t.Fatalf("cost %v (want %v) unpriced %q notes %q model %q", r1.CostUSD, want, r1.Unpriced, r1.Notes, r1.Model)
	}
	if r2.Events.Commands != nil || r2.Usage.Output != 9 {
		t.Fatalf("second turn %+v", r2)
	}
	c := r1.Events.Commands
	if c[1].At <= c[0].At || c[2].At <= c[1].At || string(r1.Raw) != string(fixture(t, "tools.jsonl")) {
		t.Fatalf("At offsets %v %v, or Raw isn't the stream", c[0].At, c[1].At)
	}
	// Under another name (sax's provider/model, where the CLI names the provider otherwise), priced by it.
	s = New(&fakeSandbox{t: t, turns: [][]byte{fixture(t, "resume.jsonl")}}, "example-ai/vendor/model-x")
	s.name = "example/vendor/model-x"
	s.dir = "/work/app"
	s.prices = map[string]price.Price{"example/vendor/model-x": {Input: 3, Output: 15}}
	r, _ := s.Turn(context.Background(), "1", "x")
	if r.Model != "example/vendor/model-x" || r.Unpriced != "" {
		t.Fatalf("named model %q unpriced %q", r.Model, r.Unpriced)
	}
}

// A task call's subagent session is read after the turn: its actions at the task's start plus
// their offsets, its tokens added, its text never the reply.
func TestSessionSubagent(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "task_invalid.jsonl")}, export: append([]byte("Exporting session: ses_child1\n"), fixture(t, "child_export.json")...)}
	s := New(f, "anthropic/claude-sonnet-5-5")
	s.dir = "/work/app"
	r, err := s.Turn(context.Background(), "1", "Find it.")
	if err != nil {
		t.Fatal(err)
	}
	if r.Reply != "Done." || len(r.Events.Narrations) != 1 || subagentNote(r) != "" {
		t.Fatalf("reply %q narrations %+v notes %q", r.Reply, r.Events.Narrations, r.Notes)
	}
	if c := r.Events.Commands; len(c) != 1 || c[0].Line != "find . -name config.json" || c[0].ID != 1 {
		t.Fatalf("subagent commands %+v", c)
	}
	if rd := r.Events.Reads; len(rd) != 1 || rd[0].Path != "/work/config.json" {
		t.Fatalf("subagent reads %+v", rd)
	}
	// The command started 1s after the task (2000 - 1000 ms), its read 2s after.
	if d := r.Events.Reads[0].At - r.Events.Commands[0].At; d != time.Second {
		t.Fatalf("offsets: read %v after the command", d)
	}
	if want := (rec.Usage{Input: 1150 + 47, Cached: 1040, CacheWrite: 50, Output: 28, Reasoning: 5}); *r.Usage != want {
		t.Fatalf("usage %+v", *r.Usage)
	}
	// An export that fails is noted.
	f = &fakeSandbox{t: t, turns: [][]byte{fixture(t, "task_invalid.jsonl")}}
	s = New(f, "")
	s.dir = "/work/app"
	r, _ = s.Turn(context.Background(), "1", "Find it.")
	// Its tokens aren't all counted: the spend is unknown.
	if !strings.Contains(subagentNote(r), "ses_child1") || len(r.Events.Commands) != 0 || !slices.Contains(r.Notes, harness.UnreportedNote("opencode", "1")) {
		t.Fatalf("notes %q", r.Notes)
	}
}

// A write without OpenCode's metadata is a create the first time the session writes the path, a
// modify after, in a later turn too.
func TestWriteWithoutMetadataAcrossTurns(t *testing.T) {
	turn := []byte(`{"type":"tool_use","sessionID":"s","part":{"type":"tool","tool":"write","state":{"status":"completed","input":{"filePath":"/work/n.txt","content":"x"},"output":"Wrote file successfully."}}}
{"type":"text","sessionID":"s","part":{"type":"text","text":"ok"}}
{"type":"step_finish","sessionID":"s","part":{"type":"step-finish","reason":"stop","tokens":{"input":1,"output":1,"reasoning":0,"cache":{"read":0,"write":0}}}}
`)
	f := &fakeSandbox{t: t, turns: [][]byte{turn, turn}}
	s := New(f, "anthropic/claude-sonnet-5-5")
	s.dir = "/work/app"
	r1, err1 := s.Turn(context.Background(), "1", "a")
	r2, err2 := s.Turn(context.Background(), "1", "b")
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if !reflect.DeepEqual(edits(r1), []edit{{"n.txt", "create"}}) || !reflect.DeepEqual(edits(r2), []edit{{"n.txt", "modify"}}) {
		t.Fatalf("edits %v then %v", edits(r1), edits(r2))
	}
}

// Each subagent's export has its own time: one that hangs doesn't keep the next from being read.
func TestSessionSlowSubagent(t *testing.T) {
	saved := postTurnTimeout
	postTurnTimeout = 100 * time.Millisecond
	t.Cleanup(func() { postTurnTimeout = saved })
	slow := []byte(`{"type":"tool_use","sessionID":"ses_hand1","part":{"type":"tool","tool":"task","state":{"status":"completed","input":{},"output":"x","metadata":{"sessionId":"ses_slow"},"time":{"start":500,"end":900}}}}
`)
	turn := append(slow, fixture(t, "task_invalid.jsonl")...)
	f := &fakeSandbox{t: t, turns: [][]byte{turn}, export: fixture(t, "child_export.json")}
	s := New(f, "")
	s.dir = "/work/app"
	r, err := s.Turn(context.Background(), "1", "Find it.")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Events.Commands) != 1 || !strings.Contains(subagentNote(r), "ses_slow") || strings.Contains(subagentNote(r), "ses_child1") {
		t.Fatalf("commands %+v, notes %q", r.Events.Commands, r.Notes)
	}
}

// A search result's domain is its host: no port, no user.
func TestSearchDomainsAreHosts(t *testing.T) {
	got := rec.URLDomains(common.URLsIn("see https://user@Docs.Example.com:8443/a and https://www.blog.example.org/b"))
	if !reflect.DeepEqual(got, []string{"docs.example.com", "blog.example.org"}) {
		t.Errorf("%q", got)
	}
}

// Only an ID OpenCode gives (ses_…) is passed to opencode export, and one turn reads at most
// maxSubagents subagent sessions; what's left out is noted.
func TestSubagentExportsChecked(t *testing.T) {
	f := &fakeSandbox{t: t}
	s := &Session{sb: f}
	p := newParser(nil, nil, nil)
	p.tasks = append(p.tasks, task{session: "--help"}, task{session: "ses_a;rm"})
	for i := 0; i < maxSubagents+3; i++ {
		p.tasks = append(p.tasks, task{session: fmt.Sprintf("ses_x%d", i)})
	}
	note := s.readSubagents(context.Background(), p)
	exports := 0
	for _, a := range f.asked {
		if strings.HasPrefix(a, "export ") {
			exports++
			if !strings.HasPrefix(a, "export ses_x") {
				t.Errorf("exported %q", a)
			}
		}
	}
	// The invalid IDs don't use up the cap: exactly maxSubagents real ones are read.
	if exports != maxSubagents || !strings.Contains(note, "3 subagent session(s) past the first") || !strings.Contains(note, `"--help"`) {
		t.Errorf("%d exports, note %q", exports, note)
	}
	// All of them together have one deadline.
	saved := subagentsTimeout
	subagentsTimeout = 0
	t.Cleanup(func() { subagentsTimeout = saved })
	f.asked = nil
	if note := s.readSubagents(context.Background(), p); !strings.Contains(note, fmt.Sprintf("%d subagent session(s)", maxSubagents+3)) {
		t.Errorf("past the deadline: note %q", note)
	}
}
