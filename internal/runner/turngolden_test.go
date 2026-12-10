package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/sandbox"
)

// The harness goldens pin what each harness gives the runner today (its turns, its files, its
// routing, the runner's exported lookups), so moving the harnesses out of the runner changes none
// of it. go test ./internal/runner -run Golden -update rewrites them.
var updateHarnessGolden = flag.Bool("update", false, "rewrite testdata/harness-golden")

// checkGolden compares got with the golden file name under testdata/harness-golden, or writes it
// with -update.
func checkGolden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", "harness-golden", filepath.FromSlash(name))
	if *updateHarnessGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to write it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from today's (-update rewrites it):\n%s", path, firstDiff(string(want), string(got)))
	}
}

// firstDiff is the first line where want and got differ, with a little context.
func firstDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl {
			return fmt.Sprintf("line %d:\nwant %q\ngot  %q", i+1, wl, gl)
		}
	}
	return "(identical lines, different bytes)"
}

// turnStep is what the harness's turn command does: prints stdout, then exits or fails.
type turnStep struct {
	stdout []byte
	exit   int
	stderr string
	err    error
}

// execCall is one command a session ran, as the golden shows it.
type execCall struct {
	Argv        []string
	Dir         string            `json:",omitempty"`
	Stdin       string            `json:",omitempty"`
	StdinStream bool              `json:",omitempty"`
	Env         map[string]string `json:",omitempty"`
}

// recordingSandbox records every command a session runs and plays its turns from steps: a
// version query prints a version, opencode's export prints export, a chat server's session
// fails, and anything else is the next turn's command.
type recordingSandbox struct {
	mu      sync.Mutex
	steps   []turnStep
	export  []byte
	calls   []execCall
	copyOut []string
	last    []byte            // the stdout of the last turn command
	ids     map[string]string // session IDs the harness made, by their label
}

func (s *recordingSandbox) Exec(_ context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// A session ID the harness made itself (Pi's random --session-id) is named by the order it
	// first appeared in, so the golden holds whether each turn kept it.
	rec := append([]string(nil), argv...)
	for i := 1; i < len(rec); i++ {
		if rec[i-1] == "--session-id" {
			if s.ids == nil {
				s.ids = map[string]string{}
			}
			if s.ids[rec[i]] == "" {
				s.ids[rec[i]] = fmt.Sprintf("(session ID %d)", len(s.ids)+1)
			}
			rec[i] = s.ids[rec[i]]
		}
	}
	s.calls = append(s.calls, execCall{Argv: rec, Dir: opt.Dir, Stdin: string(opt.Stdin), StdinStream: opt.StdinStream != nil, Env: opt.Env})
	switch {
	case len(argv) == 2 && argv[1] == "--version":
		return sandbox.ExecResult{Stdout: []byte("9.8.7\n")}, nil
	case len(argv) > 1 && argv[0] == "opencode" && argv[1] == "export":
		return sandbox.ExecResult{Stdout: s.export}, nil
	case len(argv) > 0 && argv[0] == sandbox.MCPTapPath:
		return sandbox.ExecResult{}, errors.New("no MCP server in this test")
	case len(s.steps) == 0:
		return sandbox.ExecResult{}, errors.New("no turn left in this test")
	}
	st := s.steps[0]
	s.steps = s.steps[1:]
	s.last = st.stdout
	if opt.Stdout != nil {
		opt.Stdout.Write(st.stdout)
	}
	return sandbox.ExecResult{ExitCode: st.exit, Stderr: []byte(st.stderr)}, st.err
}

func (s *recordingSandbox) CopyIn(context.Context, string, string) error { return nil }

// CopyOut fails, so a harness that reads its own files after a turn (Codex's rollout, agy's
// transcript) takes its path that couldn't, with its note.
func (s *recordingSandbox) CopyOut(_ context.Context, path, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.copyOut = append(s.copyOut, path)
	return errors.New("no copy in this test")
}
func (s *recordingSandbox) ReadProxyFile(context.Context, string) ([]byte, error) {
	return nil, errors.New("none")
}
func (s *recordingSandbox) Kill(context.Context) error { return nil }
func (s *recordingSandbox) Stop(context.Context) error { return nil }

// scriptedModel is a chat model whose responses are scripted, one per Chat call.
type scriptedModel struct {
	name  string
	resps []scriptedResp
}

type scriptedResp struct {
	resp llm.ChatResponse
	err  error
}

func (m *scriptedModel) Name() string     { return "anthropic" }
func (m *scriptedModel) Model() string    { return m.name }
func (m *scriptedModel) CheckAuth() error { return nil }
func (m *scriptedModel) Chat(context.Context, llm.ChatRequest) (llm.ChatResponse, error) {
	if len(m.resps) == 0 {
		return llm.ChatResponse{}, errors.New("no response left in this test")
	}
	r := m.resps[0]
	m.resps = m.resps[1:]
	return r.resp, r.err
}

// goldenPrices is the price table the turn goldens run with: the "priced" models only.
var goldenPrices = map[string]price.Price{
	"claude-priced": {Input: 3, CachedInput: 0.3, Output: 15},
	"gpt-priced":    {Input: 2, CachedInput: 0.2, Output: 8},
	"gemini-priced": {Input: 1, CachedInput: 0.1, Output: 4},
	"cursor-priced": {Input: 5, CachedInput: 0.5, Output: 20},
}

// goldenModel is a harness's model in the turn goldens: priced or not.
func goldenModel(harness string, priced bool) string {
	m := map[string]string{"claude-code": "claude", "codex": "gpt", "agy": "gemini", "cursor": "cursor", "chat": "claude",
		"opencode": "anthropic/claude", "pi": "anthropic/claude"}[harness]
	if priced {
		return m + "-priced"
	}
	return m + "-unpriced"
}

// driverFixtures are a harness driver's turn transcripts (its testdata's *.jsonl, less agy's own
// full transcript, which isn't a turn's output), by name.
func driverFixtures(t *testing.T, harness string) (names []string, data map[string][]byte) {
	t.Helper()
	dir := map[string]string{"claude-code": "claudecode"}[harness]
	if dir == "" {
		dir = harness
	}
	paths, err := filepath.Glob(filepath.Join("..", "harness", dir, "testdata", "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	data = map[string][]byte{}
	for _, p := range paths {
		name := filepath.Base(p)
		if name == "transcript_full.jsonl" {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
		data[name] = b
	}
	sort.Strings(names)
	return names, data
}

// goldenSeq is one session's turns: what each turn's command does, under one spec.
type goldenSeq struct {
	name  string
	spec  Spec
	steps []string // fixture names, or "exec-error" and "exit-1"
	chat  []scriptedResp
}

// goldenSeqOut is a sequence as the golden holds it.
type goldenSeqOut struct {
	Sequence    string
	Model       string
	NoWebSearch bool     `json:",omitempty"`
	WorkDir     string   `json:",omitempty"`
	MCP         []string `json:",omitempty"`
	Turns       []goldenTurnOut
	CopiedOut   []string `json:",omitempty"`
}

type goldenTurnOut struct {
	Name   string
	Steps  string `json:",omitempty"` // the turn command's script
	Execs  []execCall
	Result json.RawMessage
	Error  string `json:",omitempty"`
}

var (
	chatStampRE = regexp.MustCompile(`"t":"[^"]*"`)
	chatDateRE  = regexp.MustCompile(`[A-Z][a-z]+day, [A-Z][a-z]+ [0-9]{1,2}, [0-9]{4}`)
)

// goldenResult is res as JSON with what changes from run to run taken out: every event's At, and
// for chat, its transcript's times and the date in its prompt. Raw is "(the turn's output)" when
// it's the turn command's output as printed.
func goldenResult(t *testing.T, res harnessapi.TurnResult, printed []byte) json.RawMessage {
	t.Helper()
	raw := res.Raw
	res.Raw = nil
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var m map[string]any
	if err := d.Decode(&m); err != nil {
		t.Fatal(err)
	}
	zeroAt(m)
	switch {
	case raw == nil:
		m["Raw"] = nil
	case printed != nil && bytes.Equal(raw, printed):
		m["Raw"] = "(the turn's output)"
	default:
		s := chatStampRE.ReplaceAllString(string(raw), `"t":"T"`)
		m["Raw"] = chatDateRE.ReplaceAllString(s, "DATE")
	}
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// zeroAt sets every "at" in v to 0: an event's offset is wall-clock time.
func zeroAt(v any) {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if k == "at" {
				v[k] = 0
				continue
			}
			zeroAt(x)
		}
	case []any:
		for _, x := range v {
			zeroAt(x)
		}
	}
}

// harnessSequences are the sessions each harness's golden plays: every fixture in one session
// (running totals, once-only notes and resume flags across turns), resume twice (the same
// total again), the error branches (the command failing, and exiting 1 with nothing printed),
// an unpriced model twice (its note once), no model where the harness has no default, and the
// spec's options (a repository folder, web search off, a local MCP server).
func harnessSequences(t *testing.T, harness string) ([]goldenSeq, map[string][]byte) {
	t.Helper()
	spec := func(model string) Spec { return Spec{Harness: harness, Model: model} }
	opts := spec(goldenModel(harness, true))
	opts.RepoGit, opts.NoWebSearch = &GitRepo{Folder: "app"}, true
	opts.MCP = []MCPServerSpec{{Name: "notes", Cmd: []string{"python3", "/work/notes.py"}}}
	if harness == "chat" {
		text := func(s string, stop string, u llm.Tokens) scriptedResp {
			return scriptedResp{resp: llm.ChatResponse{Message: llm.Message{Role: "assistant", Text: s}, StopReason: stop, RawStop: stop + "!", Usage: u}}
		}
		u := llm.Tokens{Input: 120, Cached: 20, Output: 30, Reasoning: 5}
		call := scriptedResp{resp: llm.ChatResponse{Message: llm.Message{Role: "assistant", Text: "Looking.",
			ToolCalls: []llm.ToolCall{{ID: "c1", Name: "search", Input: json.RawMessage(`{"q":"x"}`)}}}, StopReason: llm.StopToolUse, Usage: u}}
		return []goldenSeq{
			{name: "replies", spec: spec(goldenModel(harness, true)), steps: []string{"model", "model"},
				chat: []scriptedResp{text("Hello.", llm.StopEndTurn, u), call, text("", llm.StopMaxTokens, llm.Tokens{Input: 200, Output: 10})}},
			{name: "errors", spec: spec(goldenModel(harness, true)), steps: []string{"model", "model"},
				chat: []scriptedResp{{err: errors.New("the API said no")}, text("Back.", llm.StopEndTurn, u)}},
			{name: "unpriced", spec: spec(goldenModel(harness, false)), steps: []string{"model", "model"},
				chat: []scriptedResp{text("One.", llm.StopEndTurn, u), text("Two.", llm.StopEndTurn, u)}},
			{name: "no-model", spec: spec(""), steps: []string{"model"}, chat: []scriptedResp{text("Default.", llm.StopEndTurn, u)}},
			{name: "options", spec: opts, steps: []string{"model", "model"},
				chat: []scriptedResp{text("With a server.", llm.StopEndTurn, u), text("Again.", llm.StopEndTurn, u)}},
		}, nil
	}
	names, data := driverFixtures(t, harness)
	if len(names) == 0 {
		t.Fatalf("%s: no fixtures", harness)
	}
	seqs := []goldenSeq{
		{name: "fixtures", spec: spec(goldenModel(harness, true)), steps: names},
		{name: "resume-twice", spec: spec(goldenModel(harness, true)), steps: []string{"resume.jsonl", "resume.jsonl"}},
		{name: "errors", spec: spec(goldenModel(harness, true)), steps: []string{"exec-error", "exit-1", "resume.jsonl"}},
		{name: "unpriced", spec: spec(goldenModel(harness, false)), steps: []string{names[0], names[0]}},
	}
	if harnessapi.DefaultsOf(harness).Model == "" {
		seqs = append(seqs, goldenSeq{name: "no-model", spec: spec(""), steps: []string{"resume.jsonl", "resume.jsonl"}})
	}
	seqs = append(seqs, goldenSeq{name: "options", spec: opts, steps: []string{"resume.jsonl"}})
	return seqs, data
}

// TestTurnGolden: each harness's sessions, through today's newSession and adapter, give the
// runner these TurnResults (notes included) from these commands, turn by turn.
func TestTurnGolden(t *testing.T) {
	export, err := os.ReadFile(filepath.Join("..", "harness", "opencode", "testdata", "child_export.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, harness := range harnessapi.Agents() {
		t.Run(harness, func(t *testing.T) {
			seqs, data := harnessSequences(t, harness)
			var out []goldenSeqOut
			for _, seq := range seqs {
				sb := &recordingSandbox{export: export}
				for _, st := range seq.steps {
					switch st {
					case "model":
					case "exec-error":
						sb.steps = append(sb.steps, turnStep{err: errors.New("the sandbox is gone")})
					case "exit-1":
						sb.steps = append(sb.steps, turnStep{exit: 1, stderr: "it fell over\n"})
					default:
						sb.steps = append(sb.steps, turnStep{stdout: data[st]})
					}
				}
				spec := seq.spec
				if seq.chat != nil {
					model := &scriptedModel{resps: seq.chat}
					spec.Launcher = &Launcher{ToolModel: func(_, name string) (llm.ToolModel, error) {
						model.name = name
						return model, nil
					}}
				}
				r := &run{spec: spec, h: lookupHarness(harness), runDir: t.TempDir(), prices: goldenPrices}
				sess := r.harnessSession(sb)
				so := goldenSeqOut{Sequence: seq.name, Model: spec.Model, NoWebSearch: spec.NoWebSearch}
				if spec.RepoGit != nil {
					so.WorkDir = AgentDir(spec.RepoGit)
				}
				for _, m := range spec.MCP {
					so.MCP = append(so.MCP, m.Name)
				}
				for i, st := range seq.steps {
					name := "start"
					if i > 0 {
						name = fmt.Sprint(i + 1)
					}
					before := len(sb.calls)
					sb.last = nil
					res, err := sess.Turn(context.Background(), name, fmt.Sprintf("Message %d.", i+1))
					to := goldenTurnOut{Name: name, Steps: st, Execs: append([]execCall(nil), sb.calls[before:]...),
						Result: goldenResult(t, res, sb.last)}
					if err != nil {
						to.Error = err.Error()
					}
					so.Turns = append(so.Turns, to)
				}
				if c, ok := sess.(interface{ Close() }); ok {
					c.Close()
				}
				so.CopiedOut = sb.copyOut
				out = append(out, so)
			}
			b, err := json.MarshalIndent(out, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			checkGolden(t, "turns/"+harness+".json", append(b, '\n'))
		})
	}
}
