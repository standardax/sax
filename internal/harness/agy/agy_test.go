package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// The fixtures are agy 1.5.24's stream-json output, recorded on a host with the paths made /work
// (write_run, tools, edit_error, first, resume; truncated is tools cut short), and three written
// by hand in its shape: print_timeout, failed and mcp (agy's MCP call and URL read steps weren't
// recorded: their parameter names are a guess).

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

func TestParseTools(t *testing.T) {
	res, err := parse(fixture(t, "tools.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if res.conversationID != "af60eb55-0000-4000-8000-000000000045" || res.Model != "gemini-4-neon-low" ||
		!strings.HasPrefix(res.Reply, "DONE\n1) Created [hello.txt](file:///work/hello.txt)") {
		t.Fatalf("result fields: %q %q %q", res.conversationID, res.Model, res.Reply)
	}
	want := Usage{InputTokens: 25060, OutputTokens: 1052, ThinkingTokens: 574, CacheReadTokens: 60686, TotalTokens: 26112}
	if res.usage != want || res.totalUsage != want {
		t.Fatalf("usage %+v", res.usage)
	}
	c := res.Events.Commands
	if len(c) != 3 {
		t.Fatalf("commands %+v", c)
	}
	if c[0].Line != "ls /nonexistent-dir" || c[0].ExitCode != 1 || c[0].Output != "ls: /nonexistent-dir: No such file or directory\n" ||
		!c[0].TopLevel || c[0].ID != 1 || !reflect.DeepEqual(c[0].Argv, []string{"ls", "/nonexistent-dir"}) {
		t.Fatalf("command 0 %+v", c[0])
	}
	if c[1].Line != "rm hello.txt" || c[1].ExitCode != 0 || c[1].Output != "" || c[1].ID != 2 {
		t.Fatalf("command 1 %+v", c[1])
	}
	if c[2].Line != "curl -s https://example.com" || !strings.HasPrefix(c[2].Output, "<!doctype html>") || c[2].ID != 3 {
		t.Fatalf("command 2 %+v", c[2])
	}
	if got := edits(res.TurnResult); !reflect.DeepEqual(got, []edit{{"hello.txt", "create"}, {"notes.txt", "modify"}}) {
		t.Fatalf("edits %v", got)
	}
	if s := res.Events.Searches; len(s) != 1 || s[0].Query != "searchkit api pricing" {
		t.Fatalf("searches %+v", s)
	}
	if len(res.Events.Fetches) != 0 || len(res.Events.ToolCalls) != 0 {
		t.Fatalf("fetches %+v tool calls %+v", res.Events.Fetches, res.Events.ToolCalls)
	}
	// The steps' usage adds up to the result's for a conversation's first turn.
	p := newParser(nil, nil)
	for _, l := range strings.Split(string(fixture(t, "tools.jsonl")), "\n") {
		p.line(0, []byte(l))
	}
	if p.steps != want {
		t.Fatalf("steps %+v", p.steps)
	}
}

func TestParseWriteRun(t *testing.T) {
	res, err := Parse(fixture(t, "write_run.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if got := edits(res); !reflect.DeepEqual(got, []edit{{"hello.txt", "create"}}) {
		t.Fatalf("edits %v", got)
	}
	if c := res.Events.Commands; len(c) != 1 || c[0].Line != "cat hello.txt && uname -s" || c[0].Output != "hi\nDarwin\n" {
		t.Fatalf("commands %+v", c)
	}
	if !strings.HasSuffix(res.Reply, "```\nhi\nDarwin\n```\n") {
		t.Fatalf("reply %q", res.Reply)
	}
	// The step's text deltas, joined, are the reply.
	if n := res.Events.Narrations; len(n) != 1 || n[0].Text != res.Reply {
		t.Fatalf("narrations %+v", n)
	}
}

// A failed edit wrote nothing; a whole-file write of a file the session hasn't written is still
// a create (agy doesn't say whether it existed); a read isn't an event.
func TestParseEditError(t *testing.T) {
	res, err := Parse(fixture(t, "edit_error.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if got := edits(res); !reflect.DeepEqual(got, []edit{{"notes.txt", "create"}}) {
		t.Fatalf("edits %v", got)
	}
	if len(res.Events.Commands) != 0 {
		t.Fatalf("commands %+v", res.Events.Commands)
	}
}

func TestParseMCPAndFetch(t *testing.T) {
	res, err := Parse(fixture(t, "mcp.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if f := res.Events.Fetches; len(f) != 1 || f[0].URL != "https://docs.searchkit.example/reference/search" || f[0].Status != 200 {
		t.Fatalf("fetches %+v", f)
	}
	tc := res.Events.ToolCalls
	if len(tc) != 2 {
		t.Fatalf("tool calls %+v", tc)
	}
	if tc[0].Server != "searchkit" || tc[0].Tool != "web_search_searchkit" || tc[0].IsError ||
		string(tc[0].Args) != `{"query":"acme print api"}` || string(tc[0].Result) != `{"results":[{"url":"https://api.acmeprint.example/docs/"}]}` {
		t.Fatalf("tool call 0 %+v", tc[0])
	}
	if !tc[1].IsError || tc[1].Args != nil || string(tc[1].Result) != `{"text":"unknown tool"}` {
		t.Fatalf("tool call 1 %+v", tc[1])
	}
	for _, c := range tc {
		if !json.Valid(c.Result) {
			t.Fatalf("invalid JSON in %+v", c)
		}
	}
	if *res.Usage != (rec.Usage{Input: 10000, Cached: 8000, Output: 30, Reasoning: 10}) {
		t.Fatalf("tokens %+v", *res.Usage)
	}
}

// A stream cut short keeps what it saw: the command in progress (exit -1: never a success), the
// reply so far, the steps' usage; and it's ErrNoResult, not a reply.
func TestParseTruncated(t *testing.T) {
	res, err := parse(fixture(t, "truncated.jsonl"))
	if !errors.Is(err, ErrNoResult) {
		t.Fatalf("err %v", err)
	}
	c := res.Events.Commands
	if len(c) != 1 || c[0].Line != "ls /nonexistent-dir" || c[0].ExitCode != -1 || c[0].Output != "" {
		t.Fatalf("commands %+v", c)
	}
	if got := edits(res.TurnResult); !reflect.DeepEqual(got, []edit{{"hello.txt", "create"}, {"notes.txt", "modify"}}) {
		t.Fatalf("edits %v", got)
	}
	if res.usage.InputTokens != 11257+2505+2203 || res.totalUsage != (Usage{}) {
		t.Fatalf("usage %+v total %+v", res.usage, res.totalUsage)
	}
}

func TestParseFailed(t *testing.T) {
	_, err := Parse(fixture(t, "failed.jsonl"))
	var te *common.TurnError
	if !errors.As(err, &te) || !strings.Contains(te.Detail, "API key not valid") || !strings.Contains(te.Detail, "(error)") {
		t.Fatalf("err %v", err)
	}
}

func TestParseEmpty(t *testing.T) {
	for _, s := range []string{"", "not json\n", `{"event":"init","conversation_id":"c","init":{"model":"m"}}` + "\n"} {
		if _, err := Parse([]byte(s)); !errors.Is(err, ErrNoResult) {
			t.Errorf("%q: err %v", s, err)
		}
	}
	// A result that did nothing and said nothing isn't a silent empty reply.
	nothing := `{"event":"result","result":{"conversation_id":"c","status":"SUCCESS","response":"","usage":{}}}`
	if _, err := Parse([]byte(nothing)); !errors.Is(err, ErrNoResult) {
		t.Errorf("empty result: err %v", err)
	}
}

func TestCommandOutput(t *testing.T) {
	for _, tc := range []struct {
		in, out string
		code    int
		ok      bool
	}{
		{"Command exited with code 0.\n\nCommand output:\nhi\r\n", "hi\n", 0, true},
		{"Command exited with code 127.\n\nCommand output:\nsh: nope: not found\r\n", "sh: nope: not found\n", 127, true},
		{"Command exited with code 2.", "", 2, true},
		{"something else", "something else", 0, false},
	} {
		code, out, ok := commandOutput(tc.in)
		if code != tc.code || out != tc.out || ok != tc.ok {
			t.Errorf("%q: %d %q %v", tc.in, code, out, ok)
		}
	}
}

func TestPrintTimeout(t *testing.T) {
	now := time.Now()
	s := New(nil, "")
	if got := s.printTimeout(context.Background(), now); got != "" {
		t.Fatalf("no deadline: %q", got)
	}
	for _, tc := range []struct {
		left time.Duration
		want string
	}{
		{30 * time.Minute, "1785s"}, // less 15s
		{100 * time.Second, "90s"},  // less a tenth
		{500 * time.Millisecond, "1s"},
		{-time.Second, "1s"},
	} {
		ctx, cancel := context.WithDeadline(context.Background(), now.Add(tc.left))
		if got := s.printTimeout(ctx, now); got != tc.want {
			t.Errorf("%s left: %q, want %q", tc.left, got, tc.want)
		}
		cancel()
	}
	// The run's limit as it stands (SessionEnv.Deadline), not the context's, which is the most it
	// can be extended to for the provider's waits.
	s.deadline = func(context.Context) (time.Time, bool) { return now.Add(100 * time.Second), true }
	ctx, cancel := context.WithDeadline(context.Background(), now.Add(time.Hour))
	defer cancel()
	if got := s.printTimeout(ctx, now); got != "90s" {
		t.Errorf("with the session's deadline: %q", got)
	}
}

// fakeSandbox plays fixtures, one per call to agy, writing each in uneven chunks.
type fakeSandbox struct {
	t        *testing.T
	turns    [][]byte
	exits    []int
	stderr   string
	calls    [][]string
	stdins   []string
	versions int
	dir      string // the expected working directory; "" means /work
}

func (f *fakeSandbox) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if reflect.DeepEqual(argv, []string{"agy", "--version"}) {
		f.versions++
		return sandbox.ExecResult{Stdout: []byte("1.5.24\n")}, nil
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
		time.Sleep(20 * time.Microsecond)
	}
	code := 0
	if len(f.exits) > 0 {
		code, f.exits = f.exits[0], f.exits[1:]
	}
	return sandbox.ExecResult{ExitCode: code, Stderr: []byte(f.stderr)}, nil
}

var neon = map[string]price.Price{"gemini-4-neon-low": {Input: 3, CachedInput: 0.15, Output: 15}}

func TestSessionTurns(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "first.jsonl"), fixture(t, "resume.jsonl")}}
	s := New(f, "gemini-4-neon-low")
	s.prices = neon
	ctx := context.Background()
	r1, err := s.Turn(ctx, "1", "Reply with exactly the word PONG.")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := s.Turn(ctx, "1", "-p now PING")
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"agy", "--model", "gemini-4-neon-low", "--output-format", "stream-json", "--input-format", "stream-json",
		"--dangerously-skip-permissions", "--settings", `{"modelProvider":"gemini"}`}
	if !reflect.DeepEqual(f.calls[0], append(append([]string{}, base...), "-p=")) ||
		!reflect.DeepEqual(f.calls[1], append(append([]string{}, base...), "--conversation", "b8a75b67-0000-4000-a000-000000000049", "-p=")) {
		t.Fatalf("argv %q", f.calls)
	}
	// The message is one stream-json input line, never an argument.
	var in struct {
		Event   string
		Message struct{ Role, Content string }
	}
	if err := json.Unmarshal([]byte(f.stdins[1]), &in); err != nil || in.Event != "user" || in.Message.Role != "user" ||
		in.Message.Content != "-p now PING" || !strings.HasSuffix(f.stdins[1], "}\n") {
		t.Fatalf("stdin %q", f.stdins[1])
	}
	if r1.Reply != "PONG\n" || r2.Reply != "PING\n" {
		t.Fatalf("replies %q %q", r1.Reply, r2.Reply)
	}
	// The result's usage is the conversation's running total: the second turn's is the difference.
	// In the record: input including cached, output including thinking.
	if *r1.Usage != (rec.Usage{Input: 11161, Output: 15, Reasoning: 12}) ||
		*r2.Usage != (rec.Usage{Input: 2283 + 9104, Cached: 9104, Output: 13, Reasoning: 11}) ||
		s.lastTotal.InputTokens != 13444 {
		t.Fatalf("usage %+v %+v", *r1.Usage, *r2.Usage)
	}
	// Cost: uncached input at $3, cached at $0.15, output (thinking included) at $15 per million.
	if want := (2283*3.0 + 9104*0.15 + 13*15) / 1e6; math.Abs(r2.CostUSD-want) > 1e-12 || r2.Unpriced != "" {
		t.Fatalf("cost %v want %v", r2.CostUSD, want)
	}
	if r1.Version != "1.5.24" || r2.Version != "1.5.24" || f.versions != 1 {
		t.Fatalf("version %q %q asked %d times", r1.Version, r2.Version, f.versions)
	}
	if r1.Model != "gemini-4-neon-low" || string(r1.Raw) != string(fixture(t, "first.jsonl")) {
		t.Fatalf("model %q or Raw", r1.Model)
	}
	if s.ConversationID() != "b8a75b67-0000-4000-a000-000000000049" {
		t.Fatalf("conversation %q", s.ConversationID())
	}
}

// Command IDs continue across turns; edits of a path the session wrote are modifies.
func TestSessionCommandIDsAndWrites(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "tools.jsonl"), fixture(t, "write_run.jsonl")}}
	s := New(f, "m")
	if _, err := s.Turn(context.Background(), "1", "a"); err != nil {
		t.Fatal(err)
	}
	r, err := s.Turn(context.Background(), "1", "b")
	if err != nil {
		t.Fatal(err)
	}
	if c := r.Events.Commands; len(c) != 1 || c[0].ID != 4 {
		t.Fatalf("commands %+v", c)
	}
	if got := edits(r); !reflect.DeepEqual(got, []edit{{"hello.txt", "modify"}}) {
		t.Fatalf("edits %v", got)
	}
	if r.Unpriced != r.Model || !slices.Contains(r.NoteOnce, harness.PriceNote(r.Model)) || r.CostUSD != 0 {
		t.Fatalf("priced without a table: %q %v", r.Unpriced, r.CostUSD)
	}
}

func TestSessionPrintTimeout(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "print_timeout.jsonl")}, exits: []int{3}, stderr: "[agy] print timeout after 30s\n"}
	s := New(f, "gemini-4-neon-medium")
	s.prices = map[string]price.Price{"gemini-4-neon-medium": neon["gemini-4-neon-low"]}
	now := time.Now()
	s.now = func() time.Time { return now }
	ctx, cancel := context.WithDeadline(context.Background(), now.Add(10*time.Minute))
	defer cancel()
	r, err := s.turn(ctx, "install it")
	if !errors.Is(err, ErrPrintTimeout) || !strings.Contains(err.Error(), "print timeout after 30s") {
		t.Fatalf("err %v", err)
	}
	if i := indexOf(f.calls[0], "--print-timeout"); i < 0 || f.calls[0][i+1] != "585s" {
		t.Fatalf("argv %q", f.calls[0])
	}
	if c := r.Events.Commands; len(c) != 1 || c[0].Line != "npm install" || r.finishedReason != "print_timeout" {
		t.Fatalf("partial events %+v reason %q", c, r.finishedReason)
	}
	if r.usage.InputTokens != 9000 {
		t.Fatalf("usage %+v", r.usage)
	}
	// A print timeout's result reports every finished step's usage: the spend is known (priced
	// here), with a note that a model call in flight at the cut may not be in it. It's the
	// harness's time limit.
	if res := r.result("1"); !r.reported || res.Unpriced != "" || slices.Contains(res.Notes, harness.UnreportedNote("agy", "1")) ||
		!slices.Contains(res.Notes, printTimeoutNote("1")) || res.Usage == nil || res.CostUSD == 0 {
		t.Fatalf("print timeout: reported %v, unpriced %q, notes %q, cost %v", r.reported, res.Unpriced, res.Notes, res.CostUSD)
	}
	if !errors.Is(err, harness.ErrTimeLimit) {
		t.Fatalf("not the harness's time limit: %v", err)
	}
}

// agy can end a print timeout with exit 0 and a result whose status is SUCCESS: still the print
// timeout, the run's time limit, never a turn that finished.
func TestSessionPrintTimeoutExit0(t *testing.T) {
	cut := bytes.Replace(fixture(t, "print_timeout.jsonl"), []byte(`"status":"ERROR"`), []byte(`"status":"SUCCESS"`), 1)
	f := &fakeSandbox{t: t, turns: [][]byte{cut}, exits: []int{0}}
	s := New(f, "gemini-4-neon-medium")
	s.prices = map[string]price.Price{"gemini-4-neon-medium": neon["gemini-4-neon-low"]}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	res, err := s.Turn(ctx, "start", "install it")
	if !errors.Is(err, ErrPrintTimeout) || !errors.Is(err, harness.ErrTimeLimit) || !strings.Contains(err.Error(), "exit 0") {
		t.Fatalf("err %v", err)
	}
	if res.Unpriced != "" || res.CostUSD == 0 || !slices.Contains(res.Notes, printTimeoutNote("start")) {
		t.Fatalf("unpriced %q, cost %v, notes %q", res.Unpriced, res.CostUSD, res.Notes)
	}
}

// An empty stream with exit 0 is ErrNoResult with the exit code and stderr, never a silent
// empty reply; the next turn starts a conversation, as none was named.
func TestSessionEmptyStream(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{nil, fixture(t, "first.jsonl")}, stderr: "Error: something refused\n"}
	s := New(f, "m")
	r, err := s.Turn(context.Background(), "1", "hi")
	if !errors.Is(err, ErrNoResult) || !strings.Contains(err.Error(), "exit 0") || !strings.Contains(err.Error(), "something refused") || r.Reply != "" {
		t.Fatalf("err %v reply %q", err, r.Reply)
	}
	if _, err := s.Turn(context.Background(), "1", "again"); err != nil {
		t.Fatal(err)
	}
	if indexOf(f.calls[1], "--conversation") >= 0 {
		t.Fatalf("argv %q", f.calls[1])
	}
}

// A truncated turn's steps count toward the next turn's baseline, so the next result's total
// isn't priced twice.
func TestSessionTruncatedThenResult(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "truncated.jsonl"), fixture(t, "failed.jsonl")}, exits: []int{1, 1}}
	s := New(f, "m")
	r, err := s.Turn(context.Background(), "1", "a")
	if !errors.Is(err, ErrNoResult) || !strings.Contains(err.Error(), "exit 1") || r.Usage == nil || r.Usage.Input == 0 {
		t.Fatalf("err %v usage %+v", err, r.Usage)
	}
	r, err = s.Turn(context.Background(), "1", "b")
	var te *common.TurnError
	if !errors.As(err, &te) {
		t.Fatalf("err %v", err)
	}
	if r.Usage != nil { // a zero total, below the baseline: the turn's own
		t.Fatalf("usage %+v", r.Usage)
	}
}

func TestSessionNonzeroExitAfterSuccess(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "first.jsonl")}, exits: []int{1}, stderr: "boom"}
	_, err := New(f, "m").Turn(context.Background(), "1", "hi")
	var te *common.TurnError
	if !errors.As(err, &te) || !strings.Contains(te.Detail, "exited 1: boom") {
		t.Fatalf("err %v", err)
	}
}

func TestSessionWorkDir(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "write_run.jsonl")}, dir: "/work/app"}
	s := New(f, "m")
	s.dir = "/work/app"
	r, err := s.Turn(context.Background(), "1", "hi")
	if err != nil {
		t.Fatal(err)
	}
	if r.Events.Edits[0].Path != "hello.txt" {
		t.Fatalf("edit path %q", r.Events.Edits[0].Path)
	}
}

func TestSessionWithoutSandbox(t *testing.T) {
	if _, err := New(nil, "m").Turn(context.Background(), "1", "hi"); err == nil {
		t.Fatal("no error without a sandbox")
	}
}

// TestImageRunsAgy checks the built image: agy --version runs, as agent, with auto-update off.
// It needs Docker and the image (make -C images agy); it's skipped without them.
func TestImageRunsAgy(t *testing.T) {
	image := os.Getenv("SAX_AGY_IMAGE")
	if image == "" {
		image = "sax/agy:1.5.24-r7"
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("no docker")
	}
	if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
		t.Skipf("image %s not built", image)
	}
	name := "sax-agy-version-check"
	_ = exec.Command("docker", "rm", "-f", name).Run()
	defer func() { _ = exec.Command("docker", "rm", "-f", name).Run() }()
	out, err := exec.Command("docker", "run", "--rm", "--name", name, "--network", "none", image,
		"sh", "-c", `id -un; echo "$HOME"; pwd; echo "$AGY_CLI_DISABLE_AUTO_UPDATE"; agy --version`).CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 5 || lines[0] != "agent" || lines[1] != "/home/agent" || lines[2] != "/work" || lines[3] != "true" ||
		!strings.HasPrefix(image, "sax/agy:"+lines[4]) {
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

func TestAPIModel(t *testing.T) {
	for in, want := range map[string]string{
		"gemini-4-hydrogen-medium": "gemini-4-hydrogen", "gemini-4-hydrogen-xhigh": "gemini-4-hydrogen",
		"gemini-4-hydrogen":    "gemini-4-hydrogen",
		"gemini-4-neon-medium": "gemini-4-neon", "gemini-4-neon-xhigh": "gemini-4-neon",
		"gemini-helium-medium": "gemini-helium", "gemini-helium": "gemini-helium",
		"gemini-4-neon": "gemini-4-neon", "gemini-3.6-flash": "gemini-3.6-flash", "-low": "-low",
	} {
		if got := APIModel(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

// agy's own list has no Helium with an API key: it goes as a model URL with its level as the effort,
// high when it's named without one; every other model goes by its name.
func TestModelArgs(t *testing.T) {
	for in, want := range map[string][]string{
		"":                         nil,
		"gemini-helium-medium":     {"--model", "gemini-api://gemini-helium", "--effort", "medium"},
		"gemini-helium-xhigh":      {"--model", "gemini-api://gemini-helium", "--effort", "xhigh"},
		"gemini-helium":            {"--model", "gemini-api://gemini-helium", "--effort", "high"},
		"gemini-4-hydrogen-medium": {"--model", "gemini-4-hydrogen-medium"},
		"gemini-4-neon":            {"--model", "gemini-4-neon"},
	} {
		if got := modelArgs(in); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// agy reports a Helium run's model as the URL it was given: the record names the model asked for,
// and the turn is priced as it.
func TestSessionHeliumModel(t *testing.T) {
	stream := bytes.ReplaceAll(fixture(t, "first.jsonl"), []byte(`"model":"gemini-4-neon-low"`), []byte(`"model":"gemini-api://gemini-helium"`))
	if !bytes.Contains(stream, []byte("gemini-api://gemini-helium")) {
		t.Fatal("the fixture's init event names another model")
	}
	s := New(&fakeSandbox{t: t, turns: [][]byte{stream}}, "gemini-helium-medium")
	s.prices = map[string]price.Price{"gemini-helium-medium": {Input: 1.5, CachedInput: 0.075, Output: 7.5}}
	r, err := s.Turn(context.Background(), "1", "Reply with exactly the word PONG.")
	if err != nil {
		t.Fatal(err)
	}
	if want := (11161*1.5 + 15*7.5) / 1e6; r.Model != "gemini-helium-medium" || r.Unpriced != "" || math.Abs(r.CostUSD-want) > 1e-12 {
		t.Errorf("model %q, unpriced %q, cost %v, want %v", r.Model, r.Unpriced, r.CostUSD, want)
	}
}

// An agent_response step's text deltas make one narration, at its first delta, said when the step
// ends or, for a step the stream left in progress, at the end.
func TestParseNarrations(t *testing.T) {
	res, err := Parse(fixture(t, "first.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if n := res.Events.Narrations; len(n) != 1 || n[0].Text != "PONG\n" {
		t.Fatalf("narrations %+v", n)
	}
	step := func(i int, state, delta string) []byte {
		return []byte(fmt.Sprintf(`{"event":"step_update","step_update":{"step_index":%d,"state":%q,"step_type":"agent_response","text_delta":%q}}`, i, state, delta))
	}
	p := newParser(nil, nil)
	p.line(1*time.Second, step(1, "ACTIVE", "Let me "))
	p.line(2*time.Second, step(1, "ACTIVE", "check the docs."))
	p.line(3*time.Second, step(1, "DONE", ""))
	p.line(4*time.Second, step(1, "DONE", "")) // repeated
	p.line(5*time.Second, step(3, "ACTIVE", "Half a "))
	p.line(6*time.Second, step(4, "ERROR", "")) // no text: nothing said
	got, err := p.finish()
	if !errors.Is(err, ErrNoResult) {
		t.Fatalf("err %v", err)
	}
	want := []rec.Narration{
		{Event: rec.Event{At: 1 * time.Second}, Text: "Let me check the docs."},
		{Event: rec.Event{At: 5 * time.Second}, Text: "Half a "},
	}
	if !reflect.DeepEqual(got.Events.Narrations, want) {
		t.Fatalf("narrations:\n got %+v\nwant %+v", got.Events.Narrations, want)
	}
}

// Stream lines in agy's shape (a quote's search_web, a read_file): a read is an event, and
// the search's results come from agy's own transcript, read from a copy that's removed after.
func TestSessionReadsAndSearchResults(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "read_search.jsonl")}}
	var copied []string
	var host string
	cp := func(_ context.Context, p, h string) error {
		copied, host = append(copied, p), h
		return os.WriteFile(h, fixture(t, "transcript_full.jsonl"), 0o600)
	}
	s := New(f, "gemini-4-neon-medium")
	s.Transcripts(cp, "/home/agent")
	r, err := s.Turn(context.Background(), "1", "Quote a paperback.")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Events.Reads) != 1 || r.Events.Reads[0].Path != "/work/research/sources.json" {
		t.Fatalf("reads %+v", r.Events.Reads)
	}
	want := "/home/agent/.gemini/antigravity-cli/brain/ea023422-0000-4000-9000-00000000004f/.system_generated/logs/transcript_full.jsonl"
	if len(copied) != 1 || copied[0] != want {
		t.Fatalf("copied %q", copied)
	}
	if _, err := os.Stat(host); !os.IsNotExist(err) {
		t.Errorf("the transcript's copy is still there: %v", err)
	}
	if len(r.Events.Searches) != 1 {
		t.Fatalf("searches %+v", r.Events.Searches)
	}
	sr := r.Events.Searches[0]
	if sr.Query != "Acme Print API sandbox print-job-cost-calculations pod_package_id authentication" ||
		!strings.HasPrefix(sr.Text, "The Acme Print API has a sandbox") || strings.Contains(sr.Text, "Created At") ||
		strings.Contains(sr.Text, "Sources:") {
		t.Fatalf("search %q: %q", sr.Query, sr.Text)
	}
	if !reflect.DeepEqual(sr.Domains, []string{"developers.acmeprint.example", "api.acmeprint.example", "help.acmeprint.example"}) || len(sr.Results) != 3 ||
		!strings.HasPrefix(sr.Results[0], "https://vertexaisearch.cloud.google.com/grounding-api-redirect/") || sr.Hits[0].Title != "developers.acmeprint.example" {
		t.Fatalf("results %v, domains %v", sr.Results, sr.Domains)
	}
	if slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "searches' results") }) {
		t.Errorf("notes %q", r.Notes)
	}

	// A transcript that can't be copied: the turn says so, and keeps the stream's search.
	f = &fakeSandbox{t: t, turns: [][]byte{fixture(t, "read_search.jsonl")}}
	s = New(f, "")
	s.Transcripts(func(context.Context, string, string) error { return errors.New("no such file") }, "/home/agent")
	r, _ = s.Turn(context.Background(), "1", "x")
	if len(r.Events.Searches) != 1 || len(r.NoteOnce) == 0 || !strings.Contains(r.NoteOnce[0], "no such file") || r.Notes[0] != r.NoteOnce[0] {
		t.Fatalf("searches %+v, notes %q", r.Events.Searches, r.Notes)
	}
}

func TestSearchOutputWithoutSources(t *testing.T) {
	text, hits := searchOutput("Created At: x\nThe search for \"q\" returned the following summary:\nNothing found.")
	if text != "Nothing found." || hits != nil {
		t.Fatalf("%q %v", text, hits)
	}
}

// A search step the transcript has, without sources: its output replaces the stream's, URLs
// included.
func TestEnrichSearchesWithoutSources(t *testing.T) {
	ev := Events{Searches: []rec.Search{{Query: "q", Results: []string{"https://stale.test/"}, Domains: []string{"stale.test"}}}}
	enrichSearches(&ev, []int{2}, []byte(`{"step_index":2,"type":"GENERIC","content":"The search for \"q\" returned the following summary:\nNothing."}`+"\n"))
	if s := ev.Searches[0]; s.Text != "Nothing." || s.Results != nil || s.Domains != nil {
		t.Fatalf("%+v", s)
	}
}

// A turn that ran out its time (or agy's print timeout just before it) still reads agy's version
// and its searches' transcript: the reads get a context of their own, not the turn's expired one.
func TestPostTurnReadsAfterTimeout(t *testing.T) {
	f := &ctxSandbox{fakeSandbox: fakeSandbox{t: t, turns: [][]byte{fixture(t, "read_search.jsonl")}}}
	var readErr error
	read := false
	s := New(f, "gemini-4-neon-low")
	s.Transcripts(func(ctx context.Context, src, dst string) error {
		read, readErr = true, ctx.Err()
		return errors.New("no transcript here")
	}, "/home/agent")
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	r, _ := s.Turn(ctx, "1", "Find the docs.")
	if !read || readErr != nil {
		t.Fatalf("transcript read %v with %v", read, readErr)
	}
	if r.Version != "1.5.24" {
		t.Fatalf("version %q", r.Version)
	}
}

// ctxSandbox is fakeSandbox whose agy --version fails, as Docker's exec does, once its context is
// done.
type ctxSandbox struct{ fakeSandbox }

func (f *ctxSandbox) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if reflect.DeepEqual(argv, []string{"agy", "--version"}) && ctx.Err() != nil {
		return sandbox.ExecResult{}, ctx.Err()
	}
	return f.fakeSandbox.Exec(ctx, argv, opt)
}

// A turn that only read files did something: with no reply it isn't the "did nothing" failure.
func TestReadOnlyTurnIsNotEmpty(t *testing.T) {
	p := newParser(new(int), map[string]bool{})
	if !p.empty() {
		t.Fatal("a new parser isn't empty")
	}
	p.res.Events.Reads = append(p.res.Events.Reads, rec.Read{Path: "/work/README.md"})
	if p.empty() {
		t.Error("a turn that read a file is empty")
	}
}

// A file written as /work/h.txt and again as h.txt is one file: the second write modifies it.
func TestParseOnePathTwoSpellings(t *testing.T) {
	step := func(i int, path, state string) string {
		return `{"event":"step_update","step_update":{"conversation_id":"c","step_index":` + strconv.Itoa(i) + `,"state":"` + state +
			`","step_type":"tool","tool_name":"write_file","tool_info":{"name":"write_file","parameters":{"Path":"` + path + `"}}}}` + "\n"
	}
	tr := step(1, "/work/h.txt", "ACTIVE") + step(1, "/work/h.txt", "DONE") + step(2, "h.txt", "ACTIVE") + step(2, "h.txt", "DONE") +
		`{"event":"result","result":{"conversation_id":"c","status":"SUCCESS","response":"done"}}` + "\n"
	res, _ := Parse([]byte(tr))
	if got := edits(res); !reflect.DeepEqual(got, []edit{{"h.txt", "create"}, {"h.txt", "modify"}}) {
		t.Fatalf("edits %v", got)
	}
}

// A print timeout whose result reports no usage for the turn (cut during its first model call)
// stays unreported, never a known $0; one sax didn't set (no deadline) isn't the run's time limit.
func TestSessionPrintTimeoutUnreported(t *testing.T) {
	zero := []byte(`{"event":"result","result":{"conversation_id":"5b1d6c0e-0000-4000-8000-000000000009","status":"SUCCESS","response":"","finished_reason":"print_timeout","usage":{"input_tokens":0,"output_tokens":0,"thinking_tokens":0,"cache_read_tokens":0,"total_tokens":0}}}` + "\n")
	f := &fakeSandbox{t: t, turns: [][]byte{zero}, exits: []int{0}}
	s := New(f, "gemini-4-neon-medium")
	s.prices = map[string]price.Price{"gemini-4-neon-medium": neon["gemini-4-neon-low"]}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	res, err := s.Turn(ctx, "start", "go")
	if !errors.Is(err, harness.ErrTimeLimit) || strings.HasSuffix(err.Error(), ": ") {
		t.Fatalf("err %v", err)
	}
	if res.Unpriced == "" || !slices.Contains(res.Notes, harness.UnreportedNote("agy", "start")) || slices.Contains(res.Notes, printTimeoutNote("start")) {
		t.Fatalf("zero usage: unpriced %q notes %q", res.Unpriced, res.Notes)
	}
	f = &fakeSandbox{t: t, turns: [][]byte{fixture(t, "print_timeout.jsonl")}, exits: []int{3}}
	s = New(f, "gemini-4-neon-medium")
	s.prices = map[string]price.Price{"gemini-4-neon-medium": neon["gemini-4-neon-low"]}
	res, err = s.Turn(context.Background(), "start", "go")
	var te *common.TurnError
	// Its steps streamed usage: counted by it, never unknown.
	if errors.Is(err, harness.ErrTimeLimit) || !errors.As(err, &te) || res.Unpriced != "" || res.Spend != harness.SpendStreamed || res.CostUSD <= 0 {
		t.Fatalf("no deadline: err %v unpriced %q spend %q $%v", err, res.Unpriced, res.Spend, res.CostUSD)
	}
}

// Exit 3 without a result is the print timeout only with agy's own message; a result whose total
// is below what its steps reported isn't a total.
func TestSessionPrintTimeoutEvidence(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	f := &fakeSandbox{t: t, turns: [][]byte{nil}, exits: []int{3}, stderr: "Error: bad flag\n"}
	if _, err := New(f, "gemini-4-neon-medium").Turn(ctx, "start", "go"); errors.Is(err, harness.ErrTimeLimit) {
		t.Fatalf("exit 3 without the message: %v", err)
	}
	lines := bytes.Split(bytes.TrimSpace(fixture(t, "print_timeout.jsonl")), []byte("\n"))
	last := bytes.Replace(lines[len(lines)-1], []byte(`"input_tokens":9000`), []byte(`"input_tokens":10`), 1)
	cut := append(bytes.Join(append(lines[:len(lines)-1:len(lines)-1], last), []byte("\n")), '\n')
	f = &fakeSandbox{t: t, turns: [][]byte{cut}, exits: []int{0}}
	s := New(f, "gemini-4-neon-medium")
	s.prices = map[string]price.Price{"gemini-4-neon-medium": neon["gemini-4-neon-low"]}
	res, err := s.Turn(ctx, "start", "go")
	// A total below the steps isn't the turn's: it's counted by what the steps streamed.
	if !errors.Is(err, harness.ErrTimeLimit) || res.Unpriced != "" || res.Spend != harness.SpendStreamed || res.Usage == nil || res.Usage.Input < 9000 {
		t.Fatalf("total below the steps: err %v unpriced %q spend %q usage %+v", err, res.Unpriced, res.Spend, res.Usage)
	}
}

// A failed turn (a provider's 429) is priced from its result's total only when the total covers
// every step the turn reported: a total below them isn't reported, and the turn is counted by the
// usage its steps streamed (never the short total, never $0).
func TestFailedTurnTotalCoversSteps(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	lines := bytes.Split(bytes.TrimSpace(fixture(t, "print_timeout.jsonl")), []byte("\n"))
	last := bytes.Replace(lines[len(lines)-1], []byte(`"finished_reason":"print_timeout"`),
		[]byte(`"error":"Error 429, Message: Resource has been exhausted (e.g. check quota)., Status: RESOURCE_EXHAUSTED","finished_reason":"error"`), 1)
	for _, tc := range []struct {
		name      string
		last      []byte
		wantSpend string
	}{
		{"total covers the steps", last, ""},
		{"total below the steps", bytes.Replace(last, []byte(`"input_tokens":9000`), []byte(`"input_tokens":10`), 1), harness.SpendStreamed},
	} {
		turn := append(bytes.Join(append(lines[:len(lines)-1:len(lines)-1], tc.last), []byte("\n")), '\n')
		s := New(&fakeSandbox{t: t, turns: [][]byte{turn}, exits: []int{1}}, "gemini-4-neon-medium")
		s.prices = map[string]price.Price{"gemini-4-neon-medium": neon["gemini-4-neon-low"]}
		res, err := s.Turn(ctx, "start", "go")
		if err == nil || res.Unpriced != "" || res.Spend != tc.wantSpend || res.Usage == nil || res.Usage.Input < 9000 {
			t.Errorf("%s: err %v, unpriced %q, spend %q, usage %+v", tc.name, err, res.Unpriced, res.Spend, res.Usage)
		}
	}
}
