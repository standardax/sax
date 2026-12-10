package codex

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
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

func TestParseMultiTool(t *testing.T) {
	res, err := Parse(fixture(t, "multi_tool.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if tr, _ := parse(fixture(t, "multi_tool.jsonl")); res.Reply != "Done: print job 4242 is created." || tr.sessionID != "0199a213-81c0-7000-8000-000000000001" {
		t.Fatalf("result fields: %+v", res)
	}
	want := rec.Usage{Input: 24763, Cached: 24448, Output: 122, Reasoning: 64}
	if res.Usage == nil || *res.Usage != want || res.CostUSD != 0 || res.Notes != nil {
		t.Fatalf("usage %+v cost %v notes %q", res.Usage, res.CostUSD, res.Notes)
	}

	cmds := res.Events.Commands
	if len(cmds) != 1 {
		t.Fatalf("commands: %+v", cmds)
	}
	if c := cmds[0]; c.Line != "ls -la && cat package.json | jq .dependencies" || c.ExitCode != 0 || !c.TopLevel || c.ID != 1 ||
		!strings.HasPrefix(c.Output, "total 8\n") ||
		!reflect.DeepEqual(c.Argv, []string{"ls", "-la", "&&", "cat", "package.json", "|", "jq", ".dependencies"}) {
		t.Fatalf("command 0: %+v", c)
	}

	wantEdits := []edit{
		{"acme.js", "create"},
		{"README.md", "modify"},
		{"old.js", "delete"},
		{"/tmp/scratch.txt", "create"}, // outside /work: absolute
		// missing.js failed: no write
	}
	if got := edits(res); !reflect.DeepEqual(got, wantEdits) {
		t.Fatalf("edits:\n got %v\nwant %v", got, wantEdits)
	}

	if f := res.Events.Fetches; len(f) != 1 || f[0].URL != "https://developers.acmeprint.example/docs" || f[0].Status != 200 {
		t.Fatalf("fetches: %+v", f)
	}
	if s := res.Events.Searches; len(s) != 1 || s[0].Query != "acme print api sandbox client credentials" ||
		!reflect.DeepEqual(s[0].Results, []string{"https://api.acmeprint.example/docs/", "https://developers.sandbox.acmeprint.example/"}) {
		t.Fatalf("searches: %+v", s)
	}

	tc := res.Events.ToolCalls
	if len(tc) != 3 {
		t.Fatalf("tool calls: %+v", tc)
	}
	if tc[0].Server != "acme" || tc[0].Tool != "create_print_job" || tc[0].IsError ||
		string(tc[0].Args) != `{"title":"Demo","quantity":1}` || string(tc[0].Result) != `{"id":4242,"status":"CREATED"}` {
		t.Fatalf("tool call 0: %+v", tc[0])
	}
	if tc[1].Server != "docs" || string(tc[1].Result) != `{"text":"first\nsecond"}` || tc[1].IsError {
		t.Fatalf("tool call 1: %+v", tc[1])
	}
	if !tc[2].IsError || tc[2].Args != nil || string(tc[2].Result) != `{"text":"tool call failed: unknown job"}` {
		t.Fatalf("tool call 2: %+v", tc[2])
	}
	for _, c := range tc {
		if !json.Valid(c.Result) || (c.Args != nil && !json.Valid(c.Args)) {
			t.Fatalf("invalid JSON in %+v", c)
		}
	}
}

func TestParseFailedCommandAndUnknowns(t *testing.T) {
	res, err := Parse(fixture(t, "failed_command.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	c := res.Events.Commands
	if len(c) != 2 {
		t.Fatalf("commands %+v", c)
	}
	if c[0].Line != "npm test" || c[0].ExitCode != 1 || c[0].Output != "npm ERR! missing script: test\n" {
		t.Fatalf("command 0 %+v", c[0])
	}
	// Not wrapped in a shell: the line is the command; declined without an exit code counts as 1.
	if c[1].Line != "rg -n acme src" || c[1].ExitCode != 1 || !reflect.DeepEqual(c[1].Argv, []string{"rg", "-n", "acme", "src"}) {
		t.Fatalf("command 1 %+v", c[1])
	}
	if res.Model != "gpt-5.5-mini" || res.Reply != "There is no test script." {
		t.Fatalf("model %q reply %q", res.Model, res.Reply)
	}
}

func TestParseTurnFailed(t *testing.T) {
	res, err := parse(fixture(t, "turn_failed.jsonl"))
	var te *common.TurnError
	if !errors.As(err, &te) || !strings.Contains(te.Detail, "401 Unauthorized") {
		t.Fatalf("err %v", err)
	}
	if len(res.Events.Commands) != 1 || res.Reply != "" || res.sessionID != "01a23e76-1291-7000-b000-000000000002" {
		t.Fatalf("result %+v", res)
	}
}

func TestParseTruncated(t *testing.T) {
	res, err := parse(fixture(t, "truncated.jsonl"))
	if !errors.Is(err, ErrNoResult) || !strings.Contains(err.Error(), "stream disconnected") {
		t.Fatalf("err %v", err)
	}
	if res.Reply != "Starting the build." || res.sessionID != "9e9e9e9e-2222-4c1d-9a2b-000000000002" || res.hasUsage {
		t.Fatalf("partial result: %+v", res)
	}
	if c := res.Events.Commands; len(c) != 2 || c[0].Output != "added 12 packages" || c[1].Line != "npm run build" || c[1].Output != "" {
		t.Fatalf("commands %+v", c)
	}
	// A file change in progress may have written: recorded with its kinds.
	if got := edits(res.TurnResult); !reflect.DeepEqual(got, []edit{{"index.js", "modify"}}) {
		t.Fatalf("edits %v", got)
	}
	if tc := res.Events.ToolCalls; len(tc) != 1 || tc[0].Tool != "get_job" || tc[0].Result != nil {
		t.Fatalf("tool calls %+v", tc)
	}
}

func TestParseEmpty(t *testing.T) {
	if _, err := Parse(nil); !errors.Is(err, ErrNoResult) {
		t.Fatalf("err %v", err)
	}
}

func TestCommandLine(t *testing.T) {
	for in, want := range map[string]string{
		`/bin/bash -lc 'npm test'`:      "npm test",
		`bash -c "echo 'hi there'"`:     "echo 'hi there'",
		`/usr/bin/zsh -lc ls`:           "ls",
		`python3 -c 'print(1)'`:         `python3 -c 'print(1)'`,
		`/bin/bash -lc 'a' extra`:       `/bin/bash -lc 'a' extra`,
		`apply_patch '*** Begin Patch'`: `apply_patch '*** Begin Patch'`,
	} {
		if got, _ := commandLine(in); got != want {
			t.Errorf("commandLine(%q) = %q, want %q", in, got, want)
		}
	}
}

// fakeSandbox plays fixtures, one per call to codex exec, writing each in uneven chunks.
type fakeSandbox struct {
	t        *testing.T
	turns    [][]byte
	calls    [][]string
	stdins   []string
	versions int
	dir      string // the expected working directory; "" means /work
}

func (f *fakeSandbox) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if reflect.DeepEqual(argv, []string{"codex", "--version"}) {
		f.versions++
		return sandbox.ExecResult{Stdout: []byte("codex-cli 0.173.0\n")}, nil
	}
	f.calls = append(f.calls, argv)
	f.stdins = append(f.stdins, string(opt.Stdin))
	want := f.dir
	if want == "" {
		want = "/work"
	}
	if opt.Dir != want || opt.Stdout == nil || opt.Env != nil {
		f.t.Fatalf("options %+v", opt)
	}
	out := f.turns[0]
	f.turns = f.turns[1:]
	for len(out) > 0 {
		n := min(37, len(out))
		opt.Stdout.Write(out[:n])
		out = out[n:]
		time.Sleep(50 * time.Microsecond)
	}
	return sandbox.ExecResult{ExitCode: 0, Stderr: []byte("some log\n")}, nil
}

func TestSessionTurns(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "multi_tool.jsonl"), fixture(t, "resume.jsonl")}}
	s := New(nil, "gpt-5.5")
	s.prices = map[string]price.Price{"gpt-5.5": {Input: 2, CachedInput: 0.5, Output: 10}}
	s.sb = f
	ctx := context.Background()

	r1, err := s.Turn(ctx, "1", "Print a book with Acme.")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := s.Turn(ctx, "1", "Now another.")
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"codex", "exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox",
		"--cd", "/work", "--model", "gpt-5.5"}
	if !reflect.DeepEqual(f.calls[0], append(append([]string{}, base...), "-")) ||
		!reflect.DeepEqual(f.calls[1], append(append([]string{}, base...), "resume", "0199a213-81c0-7000-8000-000000000001", "-")) {
		t.Fatalf("argv %q", f.calls)
	}
	if f.stdins[0] != "Print a book with Acme." || f.stdins[1] != "Now another." {
		t.Fatalf("stdin %q", f.stdins)
	}
	// Usage: the second turn's total includes the first's.
	if r1.Usage.Input != 24763 || *r2.Usage != (rec.Usage{Input: 25237, Cached: 23552, Output: 178, Reasoning: 36}) ||
		s.lastTotal.InputTokens != 50000 {
		t.Fatalf("usage %+v %+v", *r1.Usage, *r2.Usage)
	}
	// Cost: (24763-24448)*2 + 24448*0.5 + 122*10 per million, and its one search at OpenAI's fee (the price has none).
	if want := (315*2.0+24448*0.5+122*10)/1e6 + price.OpenAIWebSearch/1e3; abs(r1.CostUSD-want) > 1e-12 {
		t.Fatalf("cost %v want %v", r1.CostUSD, want)
	}
	if r1.Version != "0.173.0" || r2.Version != "0.173.0" || f.versions != 1 {
		t.Fatalf("version %q %q asked %d times", r1.Version, r2.Version, f.versions)
	}
	if r1.Model != "gpt-5.5" {
		t.Fatalf("model %q", r1.Model)
	}
	if r2.Events.Commands[0].ID != 2 || r2.Events.Commands[0].Line != `curl -s -X POST https://api.sandbox.acmeprint.example/print-jobs/ -H 'Authorization: Bearer [REDACTED_SECRET]'` {
		t.Fatalf("second turn's command %+v", r2.Events.Commands[0])
	}
	if string(r1.Raw) != string(fixture(t, "multi_tool.jsonl")) {
		t.Fatal("Raw isn't the stream as received")
	}
	// Arrival times increase through the turn.
	e := r1.Events
	if e.Commands[0].At <= 0 || e.Searches[0].At <= e.Commands[0].At || e.Fetches[0].At <= e.Searches[0].At ||
		e.Edits[0].At <= e.Fetches[0].At || e.ToolCalls[0].At <= e.Edits[0].At {
		t.Fatalf("At offsets: %+v", e)
	}
	if s.SessionID() != "0199a213-81c0-7000-8000-000000000001" {
		t.Fatalf("session id %q", s.SessionID())
	}
}

func TestSessionNoResultAndNoModel(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "truncated.jsonl"), fixture(t, "failed_command.jsonl")}}
	s := New(nil, "")
	s.sb = f
	r, err := s.Turn(context.Background(), "1", "build it")
	if !errors.Is(err, ErrNoResult) || !strings.Contains(err.Error(), "some log") || r.Reply != "Starting the build." {
		t.Fatalf("err %v reply %q", err, r.Reply)
	}
	if r.Usage != nil || r.Unpriced != "(unknown)" || !slices.Contains(r.Notes, harness.UnreportedNote("codex", "1")) {
		t.Fatalf("usage %+v, unpriced %q, notes %q", r.Usage, r.Unpriced, r.Notes)
	}
	// The thread started, so the next turn resumes it; an empty model passes no --model.
	r, err = s.Turn(context.Background(), "1", "again")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"codex", "exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox",
		"--cd", "/work", "resume", "9e9e9e9e-2222-4c1d-9a2b-000000000002", "-"}
	if !reflect.DeepEqual(f.calls[1], want) {
		t.Fatalf("argv %q", f.calls[1])
	}
	if r.Model != "gpt-5.5-mini" || r.Usage.Input != 1000 {
		t.Fatalf("model %q usage %+v", r.Model, r.Usage)
	}
}

func TestSessionUsageNotRunningTotal(t *testing.T) {
	// If a resumed turn reports less than the last total, it's this turn's own.
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "resume.jsonl"), fixture(t, "failed_command.jsonl")}}
	s := New(nil, "m")
	s.sb = f
	if _, err := s.Turn(context.Background(), "1", "a"); err != nil {
		t.Fatal(err)
	}
	r, err := s.Turn(context.Background(), "1", "b")
	if err != nil || r.Usage.Input != 1000 || r.Usage.Output != 50 {
		t.Fatalf("usage %+v err %v", r.Usage, err)
	}
}

func TestSessionWorkDir(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "multi_tool.jsonl")}, dir: "/work/app"}
	s := New(nil, "gpt-5.5")
	s.dir = "/work/app"
	s.sb = f
	r, err := s.Turn(context.Background(), "1", "hi")
	if err != nil {
		t.Fatal(err)
	}
	if i := indexOf(f.calls[0], "--cd"); i < 0 || f.calls[0][i+1] != "/work/app" {
		t.Fatalf("argv %q", f.calls[0])
	}
	// Edit paths stay relative to /work, not to the working directory.
	if r.Events.Edits[0].Path != "acme.js" {
		t.Fatalf("edit path %q", r.Events.Edits[0].Path)
	}
}

func TestSessionWithoutSandbox(t *testing.T) {
	if _, err := New(nil, "m").Turn(context.Background(), "1", "hi"); err == nil {
		t.Fatal("no error without a sandbox")
	}
}

// TestImageRunsCodex checks the built image: codex --version runs, as agent. It needs Docker and
// the image (make -C images codex); it's skipped without them.
func TestImageRunsCodex(t *testing.T) {
	image := os.Getenv("SAX_CODEX_IMAGE")
	if image == "" {
		image = "sax/codex:0.173.0-r7"
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("no docker")
	}
	if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
		t.Skipf("image %s not built", image)
	}
	name := "sax-codex-version-check"
	_ = exec.Command("docker", "rm", "-f", name).Run()
	defer func() { _ = exec.Command("docker", "rm", "-f", name).Run() }()
	out, err := exec.Command("docker", "run", "--rm", "--name", name, "--network", "none", image,
		"sh", "-c", `id -un; echo "$HOME"; pwd; codex --version`).CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 4 || lines[0] != "agent" || lines[1] != "/home/agent" || lines[2] != "/work" ||
		!strings.HasPrefix(lines[3], "codex-cli ") {
		t.Fatalf("output %q", lines)
	}
}

func indexOf(ss []string, s string) int {
	for i, x := range ss {
		if x == s {
			return i
		}
	}
	return -1
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

// Every agent_message is a narration, the reply's included.
func TestParseNarrations(t *testing.T) {
	res, err := Parse(fixture(t, "multi_tool.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range res.Events.Narrations {
		got = append(got, n.Text)
	}
	if want := []string{"Checking the job.", "Done: print job 4242 is created."}; !reflect.DeepEqual(got, want) {
		t.Fatalf("narrations:\n got %q\nwant %q", got, want)
	}
	p := newParser(nil)
	p.line(2*time.Second, []byte(`{"type":"item.completed","item":{"id":"m1","type":"agent_message","text":"Reading the docs."}}`))
	p.line(3*time.Second, []byte(`{"type":"item.completed","item":{"id":"m1","type":"agent_message","text":"Reading the docs."}}`))
	if n := p.res.Events.Narrations; len(n) != 1 || n[0].At != 2*time.Second {
		t.Fatalf("narrations %+v", n)
	}
	// An empty agent_message after it doesn't blank the reply.
	p.line(4*time.Second, []byte(`{"type":"item.completed","item":{"id":"m2","type":"agent_message","text":" "}}`))
	if p.res.Reply != "Reading the docs." {
		t.Errorf("reply %q", p.res.Reply)
	}
}

// A turn that ran out its time still reads its rollout (for its web reads and model): the read
// gets a context of its own, not the turn's expired one.
func TestRolloutReadAfterTurnTimeout(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "multi_tool.jsonl")}}
	var readErr error
	read := false
	s := New(nil, "gpt-5.5")
	s.Rollouts(func(ctx context.Context, src, dst string) error {
		read, readErr = true, ctx.Err()
		return errors.New("no rollout here")
	}, "/home/agent")
	s.sb = f
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	s.Turn(ctx, "1", "Print a book with Acme.")
	if !read || readErr != nil {
		t.Fatalf("rollout read %v with %v", read, readErr)
	}
}
