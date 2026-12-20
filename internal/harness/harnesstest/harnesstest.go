// Package harnesstest is the conformance suite every harness runs (Run): what the runner relies
// on from a registered harness, whatever drives its agent.
package harnesstest

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
)

// Fixtures are a harness's recorded turns: each *.jsonl in Dir is one turn's output, as its
// command printed it, but those named in Skip (a file of another kind, agy's own transcript). A
// tools-only harness has none: its turns are a scripted model's.
type Fixtures struct {
	Dir  string
	Skip []string
}

// Run checks the harness registered as name:
//   - its Def: an agent with a session, a default image and key variable, a CLI unless it's
//     tools-only, and where its key goes (KeyVar and KeyScope, or Providers) and how it reads it
//     (one of WriteKey, KeyOnCommandLine, KeyInEnv) unless it stays on the host
//   - each fixture played as a turn: the transcript as printed (unless the driver cut it), usage
//     with no negative count, events at no negative offset
//   - a turn that printed nothing: an error, and no usage, not 0 tokens
//   - spend: some fixture's turn reports what it spent, and the same output cut before its last
//     line (or after its first) doesn't: its spend is unknown (Unpriced, with UnreportedNote),
//     never a known $0 or a partial sum
//   - two turns of one session: the CLI's version read at most once, the same both turns
//   - Close: safe to call twice
func Run(t *testing.T, name string, fx Fixtures) {
	t.Helper()
	d, ok := harness.Lookup(name)
	if !ok {
		t.Fatalf("no harness %q is registered", name)
	}
	t.Run("Def", func(t *testing.T) { checkDef(t, d) })
	if d.ToolsOnly {
		t.Run("ScriptedTurns", func(t *testing.T) { scriptedTurns(t, d) })
		return
	}
	outputs := fixtures(t, fx)
	if len(outputs) == 0 {
		t.Fatalf("%s: no fixtures in %s", name, fx.Dir)
	}
	for _, f := range slices.Sorted(maps.Keys(outputs)) {
		t.Run(f, func(t *testing.T) {
			sb := &script{turns: [][]byte{outputs[f]}}
			s := d.NewSession(env(d, sb))
			res, _ := s.Turn(context.Background(), "start", "Do the task.")
			checkResult(t, res)
			if res.Cut == "" && !bytes.Equal(res.Raw, outputs[f]) {
				t.Errorf("Raw isn't the turn's output as printed (%d bytes, printed %d)", len(res.Raw), len(outputs[f]))
			}
			s.Close()
			s.Close()
		})
	}
	t.Run("Spend", func(t *testing.T) { checkSpend(t, d, outputs) })
	t.Run("NoOutput", func(t *testing.T) {
		s := d.NewSession(env(d, &script{turns: [][]byte{nil}, exit: 1}))
		res, err := s.Turn(context.Background(), "start", "Do the task.")
		if err == nil {
			t.Error("a turn that printed nothing gave no error")
		}
		if res.Usage != nil {
			t.Errorf("a turn that printed nothing has usage %+v, not none", *res.Usage)
		}
		s.Close()
	})
	t.Run("VersionOnce", func(t *testing.T) {
		first := outputs[slices.Sorted(maps.Keys(outputs))[0]]
		sb := &script{turns: [][]byte{first, first}}
		s := d.NewSession(env(d, sb))
		a, _ := s.Turn(context.Background(), "start", "Do the task.")
		b, _ := s.Turn(context.Background(), "2", "And then?")
		if sb.versions > 1 {
			t.Errorf("the version was read %d times", sb.versions)
		}
		if a.Version != b.Version {
			t.Errorf("the version changed: %q, then %q", a.Version, b.Version)
		}
		s.Close()
	})
}

// checkSpend plays the fixtures whose turn reported its spend cut short: before their last line,
// and after their first. A cut turn must say its spend is unknown. (Prices don't matter: a turn
// that reported its tokens but has no price says so with PriceNote, not UnreportedNote.)
func checkSpend(t *testing.T, d harness.Def, outputs map[string][]byte) {
	t.Helper()
	unreported := harness.UnreportedNote(d.Name, "start")
	play := func(out []byte) harness.TurnResult {
		s := d.NewSession(env(d, &script{turns: [][]byte{out}, exit: 1}))
		defer s.Close()
		res, _ := s.Turn(context.Background(), "start", "Do the task.")
		return res
	}
	accounted := 0
	for _, f := range slices.Sorted(maps.Keys(outputs)) {
		if slices.Contains(play(outputs[f]).Notes, unreported) {
			continue
		}
		accounted++
		lines := bytes.SplitAfter(bytes.TrimRight(outputs[f], "\n"), []byte("\n"))
		for _, cut := range []struct {
			what string
			out  []byte
		}{{"before its last line", bytes.Join(lines[:len(lines)-1], nil)}, {"after its first line", lines[0]}} {
			if res := play(cut.out); res.Unpriced == "" || !slices.Contains(res.Notes, unreported) {
				t.Errorf("%s cut %s: spend not unknown (Unpriced %q, notes %q)", f, cut.what, res.Unpriced, res.Notes)
			}
		}
	}
	if accounted == 0 {
		t.Errorf("no fixture's turn reported its spend: every turn says %q", unreported)
	}
}

// checkDef checks what every agent harness's Def gives.
func checkDef(t *testing.T, d harness.Def) {
	switch {
	case !d.Agent:
		t.Errorf("%s isn't an agent a run may name", d.Name)
	case d.NewSession == nil:
		t.Errorf("%s has no session", d.Name)
	case d.Defaults.Image == "" || d.Defaults.KeyEnv == "":
		t.Errorf("%s's defaults %+v lack an image or a key variable", d.Name, d.Defaults)
	case d.CLI == "" && !d.ToolsOnly:
		t.Errorf("%s runs no CLI but isn't tools-only", d.Name)
	case !d.ToolsOnly && d.Providers == nil && (d.KeyVar == "" || len(d.KeyScope) == 0):
		t.Errorf("%s says neither where its key goes nor its providers", d.Name)
	case !d.ToolsOnly && d.Providers == nil && len(d.KeyCalls) == 0:
		t.Errorf("%s says no calls its key goes into", d.Name)
	case !d.ToolsOnly && len(d.Hosts) == 0:
		t.Errorf("%s has no hosts of its own", d.Name)
	case !d.ToolsOnly && d.KeyWays() != 1:
		t.Errorf("%s says %d ways it reads its key (WriteKey, KeyOnCommandLine, KeyInEnv): it needs one, so the agent's shell sees no key it needn't", d.Name, d.KeyWays())
	}
}

// checkResult checks a turn's result: usage with no negative count, events at no negative offset.
func checkResult(t *testing.T, res harness.TurnResult) {
	t.Helper()
	if u := res.Usage; u != nil && (u.Input < 0 || u.Cached < 0 || u.CacheWrite < 0 || u.Output < 0 || u.Reasoning < 0) {
		t.Errorf("negative usage %+v", *u)
	}
	if res.CostUSD < 0 {
		t.Errorf("negative cost %v", res.CostUSD)
	}
	for _, at := range eventOffsets(res.Events) {
		if at < 0 {
			t.Errorf("an event at %v", at)
		}
	}
}

// scriptedTurns plays a tools-only harness's turns on a scripted model: a reply with usage, then
// a model error the provider answered (no usage, nothing spent), then one it may have billed (a
// call cut off: no usage, spend unknown).
func scriptedTurns(t *testing.T, d harness.Def) {
	model := &scripted{resps: []llm.ChatResponse{{Message: llm.Message{Role: "assistant", Text: "Done."}, StopReason: llm.StopEndTurn,
		Usage: llm.Tokens{Input: 10, Output: 2}}},
		errs: []error{&llm.HTTPError{Status: 400, Message: "bad request"}, errors.New("unexpected EOF")}}
	e := env(d, &script{})
	e.ToolModel = func(string, string) (llm.ToolModel, error) { return model, nil }
	s := d.NewSession(e)
	res, err := s.Turn(context.Background(), "start", "Do the task.")
	if err != nil || res.Reply != "Done." || res.Usage == nil {
		t.Errorf("a scripted reply: %+v, %v", res, err)
	}
	checkResult(t, res)
	unreported := func(turn string, res harness.TurnResult) bool {
		return slices.Contains(res.Notes, harness.UnreportedNote(d.Name, turn))
	}
	res, err = s.Turn(context.Background(), "2", "And then?")
	if err == nil || res.Usage != nil || unreported("2", res) {
		t.Errorf("a refused model call: usage %v, error %v, notes %q", res.Usage, err, res.Notes)
	}
	res, err = s.Turn(context.Background(), "3", "And then?")
	if err == nil || res.Unpriced == "" || !unreported("3", res) {
		t.Errorf("a model call cut off: Unpriced %q, error %v, notes %q", res.Unpriced, err, res.Notes)
	}
	s.Close()
	s.Close()
}

// env is a session's environment for the suite: the harness's default model, no prices, no MCP
// servers, in sb.
func env(d harness.Def, sb sandbox.Instance) harness.SessionEnv {
	return harness.SessionEnv{Sandbox: sb, Model: d.CLIModel(d.Defaults.Model), Name: d.Defaults.Model, WorkDir: "/work"}
}

// fixtures are fx's turn outputs, by file name.
func fixtures(t *testing.T, fx Fixtures) map[string][]byte {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(fx.Dir, "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, p := range paths {
		if slices.Contains(fx.Skip, filepath.Base(p)) {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(p)] = b
	}
	return out
}

// eventOffsets are every event's At.
func eventOffsets(ev rec.Events) []int64 {
	var out []int64
	for _, e := range ev.Commands {
		out = append(out, int64(e.At))
	}
	for _, e := range ev.Edits {
		out = append(out, int64(e.At))
	}
	for _, e := range ev.Fetches {
		out = append(out, int64(e.At))
	}
	for _, e := range ev.Searches {
		out = append(out, int64(e.At))
	}
	for _, e := range ev.Skills {
		out = append(out, int64(e.At))
	}
	for _, e := range ev.Reads {
		out = append(out, int64(e.At))
	}
	for _, e := range ev.ToolCalls {
		out = append(out, int64(e.At))
	}
	for _, e := range ev.Narrations {
		out = append(out, int64(e.At))
	}
	for _, e := range ev.Rejected {
		out = append(out, int64(e.At))
	}
	return out
}

// script is a sandbox whose turn commands print turns in order (and exit with exit); a version
// query prints a version, counted; any other command (a subagent's export, an MCP server's
// session) and every copy out of it fail.
type script struct {
	sandboxtest.Fake
	mu       sync.Mutex
	turns    [][]byte
	exit     int
	versions int
}

func (s *script) Exec(_ context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case len(argv) == 2 && argv[1] == "--version":
		s.versions++
		return sandbox.ExecResult{Stdout: []byte(argv[0] + " 9.8.7\n")}, nil
	case len(s.turns) == 0 || len(argv) > 1 && argv[1] == "export":
		return sandbox.ExecResult{}, errors.New("not in this test")
	}
	out := s.turns[0]
	s.turns = s.turns[1:]
	if opt.Stdout != nil {
		opt.Stdout.Write(out)
	}
	return sandbox.ExecResult{ExitCode: s.exit}, nil
}

func (s *script) CopyOut(context.Context, string, string) error {
	return errors.New("not in this test")
}

// scripted is a tools-only harness's model: its responses in order, then its errors in order,
// then a refusal.
type scripted struct {
	resps []llm.ChatResponse
	errs  []error
}

func (m *scripted) Name() string     { return llm.Anthropic }
func (m *scripted) Model() string    { return "scripted" }
func (m *scripted) CheckAuth() error { return nil }
func (m *scripted) Chat(context.Context, llm.ChatRequest) (llm.ChatResponse, error) {
	if len(m.resps) == 0 {
		if len(m.errs) == 0 {
			return llm.ChatResponse{}, &llm.HTTPError{Status: 403, Message: "the API said no"}
		}
		err := m.errs[0]
		m.errs = m.errs[1:]
		return llm.ChatResponse{}, err
	}
	r := m.resps[0]
	m.resps = m.resps[1:]
	return r, nil
}
