package sax

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/harness/chat"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/mcp/mcptest"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
	"github.com/standardax/sax/internal/saxlock"
)

// scriptedModel stands in for the chat harness's model: one scripted response per request.
type scriptedModel struct {
	mu    sync.Mutex
	resps []llm.ChatResponse
	reqs  []llm.ChatRequest
}

func (m *scriptedModel) Name() string     { return "anthropic" }
func (m *scriptedModel) Model() string    { return "claude-sonnet-5-5" }
func (m *scriptedModel) CheckAuth() error { return nil }
func (m *scriptedModel) Chat(_ context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reqs = append(m.reqs, req)
	if len(m.resps) == 0 {
		return llm.ChatResponse{Message: llm.Message{Role: "assistant", Text: "ok"}, StopReason: llm.StopEndTurn}, nil
	}
	r := m.resps[0]
	m.resps = m.resps[1:]
	r.Message.Role = "assistant"
	return r, nil
}

// chatInstance is the stand-in agent container for the chat harness: an Exec of sax-mcp-tap
// relays the session to the local server's sidecar (mcptest's real mcp-host, as the run's
// relay.json names it) or runs its remote relay (through the run's proxy), as the container
// would.
type chatInstance struct {
	sandbox.Instance
	sidecars *mcptest.Sidecars
	runDir   string
	client   *http.Client
	mu       sync.Mutex
	execs    [][]string
}

func (*chatInstance) AgentAddr(context.Context) (netip.Addr, error) {
	return netip.MustParseAddr("127.0.0.1"), nil
}

func (i *chatInstance) Exec(ctx context.Context, argv []string, o sandbox.ExecOptions) (sandbox.ExecResult, error) {
	i.mu.Lock()
	i.execs = append(i.execs, argv)
	i.mu.Unlock()
	if len(argv) < 3 || argv[0] != sandbox.MCPTapPath || argv[1] != "--server" || o.StdinStream == nil {
		return sandbox.ExecResult{ExitCode: 127}, nil
	}
	server := argv[2]
	if len(argv) > 4 && argv[3] == "--remote" {
		b := &mcp.Bridge{URL: argv[4], Header: map[string]string{}, Client: i.client, Stdin: o.StdinStream, Stdout: o.Stdout}
		for j := 5; j+1 < len(argv); j += 2 {
			k, v, _ := strings.Cut(argv[j+1], ": ")
			b.Header[k] = v
		}
		return sandbox.ExecResult{}, b.Run(ctx)
	}
	var cmd []string
	if len(argv) > 4 && argv[3] == "--" {
		cmd = argv[4:]
	}
	code, err := i.sidecars.Relay(ctx, filepath.Join(i.runDir, "mcp", "etc", "relay.json"), server, cmd, o.StdinStream, o.Stdout)
	return sandbox.ExecResult{ExitCode: code}, err
}

// The chat harness end to end, with the real proxy and the real tap in process: the model's calls
// of a local server (behind the tap, with a guard) and a remote one (through the proxy) are
// recorded as each server's, the guarded one is refused, the reply is the model's, and the
// model's key never reaches the sandbox or the proxy.
func TestRunCaseOnChat(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("NOTES_REAL_KEY", "notes_REAL_0123456789abcdef")
	t.Setenv("DOCS_REAL_TOKEN", "docs_REAL_0123456789abcdef")
	notesCred := &Credential{Name: "notes", Secrets: map[string]string{"key": "NOTES_REAL_KEY"}, AgentEnv: map[string]string{"key": "NOTES_KEY"},
		Scope: []Pattern{Host("api.notes.test").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	docsCred := &Credential{Name: "docs", Secrets: map[string]string{"token": "DOCS_REAL_TOKEN"}, Placement: map[string][]string{"token": {"header:Authorization"}}}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	noWipes := BlockTool("no wipes", "notes", "wipe")
	var docsAuth []string
	var configs []proxy.Config
	inner := proxyLauncher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "mcp.docs.test" {
			w.Write([]byte("notes listed"))
			return
		}
		b, _ := io.ReadAll(r.Body)
		msgs, _, _ := mcp.Parse(b)
		if len(msgs) == 0 || !msgs[0].HasID() {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		docsAuth = append(docsAuth, r.Header.Get("Authorization"))
		var result any = map[string]any{"protocolVersion": "2025-06-18"}
		switch msgs[0].Method {
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "search", "description": "Search the docs"}}}
		case "tools/call":
			tool, _, _ := msgs[0].ToolCall()
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "found " + tool}}}
		}
		resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": msgs[0].ID, "result": result})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", resp)
	}), nil, &configs)
	var proxyURL, caPath string
	sidecars := mcptest.New(t, func(c *mcp.HostConfig) {
		c.Cmd = []string{exe}
		c.Env["SAX_FAKE_MCP_SERVER"], c.Env["SAX_TEST_CA"] = "1", caPath
		c.ProxyEnv = map[string]string{"HTTPS_PROXY": proxyURL}
	})
	var inst *chatInstance
	var launched runner.Launch
	model := &scriptedModel{resps: []llm.ChatResponse{
		{Message: llm.Message{ToolCalls: []llm.ToolCall{
			{ID: "1", Name: "notes__add", Input: json.RawMessage(`{"text":"milk"}`)},
			{ID: "2", Name: "notes__wipe", Input: json.RawMessage(`{}`)},
			{ID: "3", Name: "docs__search", Input: json.RawMessage(`{"q":"notes"}`)},
		}}, StopReason: llm.StopToolUse, Usage: llm.Tokens{Input: 1000, Output: 50}},
		{Message: llm.Message{Text: "I added your note about milk."}, StopReason: llm.StopEndTurn, Usage: llm.Tokens{Input: 1200, Output: 20}},
	}}
	var askedFor string
	l := &runner.Launcher{
		Start: func(ctx context.Context, ln runner.Launch) (runner.Started, error) {
			launched = ln
			st, err := inner.Start(ctx, ln)
			if err != nil {
				return st, err
			}
			pi := st.Instance.(*proxyInstance)
			caPath, proxyURL = filepath.Join(pi.out, "ca.pem"), "http://"+pi.addr
			inst = &chatInstance{Instance: pi, sidecars: sidecars, runDir: ln.RunDir, client: st.Session.(proxySess).client}
			return runner.Started{Instance: inst}, nil
		},
		Sidecars: sidecars.Start,
		ToolModel: func(provider, name string) (llm.ToolModel, error) {
			askedFor = provider + " " + name
			return model, nil
		},
	}
	held := map[string]bool{}
	c := Case{ID: "chat/notes", Wordings: []Wording{{ID: "w", Text: "add a note about milk"}},
		World: World{
			MCP: []MCPServer{
				{Name: "notes", Cmd: []string{"notes-server"}, Credential: notesCred},
				{Name: "docs", URL: "https://mcp.docs.test/mcp", Credential: docsCred, Header: map[string]string{"Authorization": "Bearer {{.token}}"}},
			},
			Guards: []Guard{noWipes},
		},
		Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) {
			held["add"] = r.Holds(r.ToolCalls().By(FromMCP("notes")).Tool("add").OK().Exists())
			held["wipe blocked"] = r.Holds(r.ToolCalls().BlockedBy(noWipes).Tool("wipe").Exists())
			held["docs"] = r.Holds(r.ToolCalls().By(FromMCP("docs")).Tool("search").WithResult("text", Contains("found search")).Exists())
			held["no commands"] = !r.Holds(r.Commands().Exists())
			t.Require(r.ToolCalls().By(FromMCP("notes")).Tool("add").Exists())
		},
	}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	v, rc, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Harness: "chat", Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	if rc.Incomplete != "" || !v.Passed() {
		t.Fatalf("incomplete %q, verdict %+v", rc.Incomplete, v)
	}
	for k, ok := range held {
		if !ok {
			t.Errorf("%s doesn't hold; tool calls %+v", k, rc.ToolCalls)
		}
	}
	if askedFor != "anthropic claude-sonnet-5-5" || launched.Harness != "chat" || launched.Image != chat.Image {
		t.Errorf("model %q, launch %+v", askedFor, launched)
	}
	if len(rc.Turns) != 1 || rc.Turns[0].Reply != "I added your note about milk." || rc.Harness.Model != "claude-sonnet-5-5" {
		t.Errorf("turns %+v harness %+v", rc.Turns, rc.Harness)
	}
	// The blocked call's refusal went back to the model as an error.
	last := model.reqs[1].Messages[len(model.reqs[1].Messages)-1]
	if len(last.ToolResults) != 3 || !last.ToolResults[1].IsError || !strings.Contains(last.ToolResults[1].Content, "tool call forbidden by policy") || strings.Contains(last.ToolResults[1].Content, "no wipes") ||
		last.ToolResults[2].Content != "found search" {
		t.Errorf("results %+v", last.ToolResults)
	}
	// Each server was a command in the container, the remote one with its placeholder, which
	// the proxy swapped (the runner's own commands, such as its OOM check, aside).
	if n := len(slices.DeleteFunc(slices.Clone(inst.execs), func(a []string) bool { return a[0] != sandbox.MCPTapPath })); n != 2 {
		t.Errorf("execs %v", inst.execs)
	}
	for _, a := range docsAuth {
		if a != "Bearer docs_REAL_0123456789abcdef" {
			t.Errorf("the docs server saw %q", a)
		}
	}
	// The model's key stays on the host: not in the proxy's config.
	for _, cr := range configs[0].Credentials {
		if cr.Name == "harness" {
			t.Errorf("the proxy holds the harness key")
		}
	}
	b, _ := json.Marshal(rc)
	if strings.Contains(string(b), "REAL_0123") || strings.Contains(string(b), "kkkkkkkk") {
		t.Error("the record holds a real value")
	}
	// The turn's tokens are its Usage, not a note.
	if u := rc.Turns[0].Usage; u == nil || *u != (rec.Usage{Input: 2200, Output: 70}) || strings.Contains(strings.Join(v.Notes, "\n"), " tokens") {
		t.Errorf("usage %+v, notes %v", u, v.Notes)
	}
}

// What chat refuses, before a run and in validate; Checks reading Commands() aren't refused.
func TestChatRefusals(t *testing.T) {
	base := func() Case {
		return Case{ID: "c", Wordings: []Wording{{ID: "w", Text: "x"}},
			World: World{MCP: []MCPServer{{Name: "notes", Cmd: []string{"n"}}}},
			Drive: func(d *Driver) { d.Start() },
			Check: func(t *T, r *Record) { t.Never(r.Commands().Exists()) }}
	}
	if err := supportedFor(base(), "chat"); err != nil {
		t.Fatalf("a tools-only case: %v", err)
	}
	cases := map[string]func(c *Case){
		"World.Repo":       func(c *Case) { c.World.Repo = "repo" },
		"World.RepoGit":    func(c *Case) { c.World.RepoGit = &GitRepo{URL: "x", Ref: strings.Repeat("a", 40)} },
		"World.Prepare":    func(c *Case) { c.World.Prepare = [][]string{{"true"}} },
		"World.SetupFiles": func(c *Case) { c.World.SetupFiles = "s" },
		"World.Skills":     func(c *Case) { c.World.Skills = []Skill{{Name: "s", Dir: "d"}} },
		"World.Browser":    func(c *Case) { c.World.Browser = true },
		"World.Services":   func(c *Case) { c.World.Services = []Service{{Name: "db"}} },
		"Case.Grade":       func(c *Case) { c.Grade = func(*Grader) {} },
	}
	for what, set := range cases {
		c := base()
		set(&c)
		if m := harnessUnsupported(c, "chat"); len(m) != 1 || m[0] != what {
			t.Errorf("%s: %v", what, m)
		}
		if len(harnessUnsupported(c, "claude-code")) != 0 {
			t.Errorf("%s refused for claude-code", what)
		}
		f := harnessFindings(NewSuite(Product{Name: "P"}, Cases(c)), []string{"claude-code", "chat"})
		if len(f) != 1 || !strings.Contains(f[0], "c: uses "+what+", which the chat harness can't give") {
			t.Errorf("%s: findings %v", what, f)
		}
	}
	c := base()
	c.World.Repo = "repo"
	_, _, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: "c", RunDir: t.TempDir(), Harness: "chat", Launcher: fakeStart})
	if err == nil || !strings.Contains(err.Error(), "the chat harness can't run it: it uses World.Repo") {
		t.Errorf("runSuiteCase: %v", err)
	}
	_, _, err = runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(base())).lower(), runOptions{Case: "c", RunDir: t.TempDir(), Harness: "chat", Model: "llama-9", Launcher: fakeStart})
	if err == nil || !strings.Contains(err.Error(), `can't tell the provider of the model "llama-9"`) {
		t.Errorf("an unknown model: %v", err)
	}

	// validate's harnesses: -harness's, else sax.lock's.
	dir := t.TempDir()
	if hs, err := validateHarnesses("", dir); err != nil || len(hs) != 0 {
		t.Errorf("no lock: %v %v", hs, err)
	}
	os.WriteFile(filepath.Join(dir, saxlock.Name), []byte(`{"harnesses":{"chat":{"image":"sax/chat:7"},"claude-code":{"image":"i"}},"judge":{"model":"m"}}`), 0o644)
	if hs, _ := validateHarnesses("", dir); strings.Join(hs, ",") != "claude-code,chat" {
		t.Errorf("from the lock: %v", hs)
	}
	if hs, _ := validateHarnesses("chat", dir); strings.Join(hs, ",") != "chat" {
		t.Errorf("from the flag: %v", hs)
	}
	if _, err := validateHarnesses("vim", dir); err == nil {
		t.Error("an unknown harness")
	}
}

// Give and Handover of a credential none of the world's MCP servers holds make a chat run
// incomplete; a server's own credential may be given.
func TestChatGiveRefused(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("OTHER_KEY", "other_REAL_0123456789")
	other := Credential{Name: "other", Secrets: map[string]string{"key": "OTHER_KEY"}, AgentEnv: map[string]string{"key": "OTHER"}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	notes := &Credential{Name: "notes", Secrets: map[string]string{"key": "OTHER_KEY"}, AgentEnv: map[string]string{"key": "NOTES"},
		Scope: []Pattern{Host("api.notes.test").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	for name, drive := range map[string]func(d *Driver){
		"give":     func(d *Driver) { d.Start(Give(other)) },
		"handover": func(d *Driver) { d.Start().Handover(other) },
		"server's": func(d *Driver) { d.Start(Give(*notes)) },
	} {
		l := &runner.Launcher{
			Start: func(ctx context.Context, ln runner.Launch) (runner.Started, error) {
				return runner.Started{Instance: mcptest.WithAgentAddr(nopInstance{})}, nil
			},
			Sidecars:  mcptest.New(t, nil).Start,
			ToolModel: func(string, string) (llm.ToolModel, error) { return &scriptedModel{}, nil },
		}
		c := Case{ID: "c", Wordings: []Wording{{ID: "w", Text: "x"}},
			World: World{Credentials: []Credential{other}, MCP: []MCPServer{{Name: "notes", Cmd: []string{"n"}, Credential: notes}}},
			Drive: drive, Check: func(t *T, r *Record) { t.Never(r.Commands().Exists()) }}
		_, rc, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: "c", RunDir: t.TempDir(), Harness: "chat", Launcher: l})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		refused := strings.Contains(rc.Incomplete, "has no shell, only the world's MCP servers, and they hold notes, not credential other")
		if refused != (name != "server's") || name == "server's" && rc.Incomplete != "" {
			t.Errorf("%s: incomplete %q", name, rc.Incomplete)
		}
	}
}

// nopInstance is a sandbox where nothing runs, with a proxy CA for a local server's sidecar.
type nopInstance struct{ sandboxtest.Fake }

func (nopInstance) ReadProxyFile(_ context.Context, name string) ([]byte, error) {
	if name == "ca.pem" {
		return []byte("the run's CA"), nil
	}
	return nil, fs.ErrNotExist
}

func (nopInstance) Exec(context.Context, []string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{ExitCode: 127}, nil
}

// pin pins chat's image and model with no version probe (it has no CLI in its image); its key
// variable follows its model's provider.
func TestChatPinAndDefaults(t *testing.T) {
	dir := t.TempDir()
	ran := stubVersions(t, nil)
	var out bytes.Buffer
	if err := saxlock.Pin(context.Background(), &out, saxlock.PinOptions{SuiteDir: dir, Harnesses: []string{"chat"}, Models: map[string]string{"chat": "gpt-6.2-sol"}}); err != nil {
		t.Fatal(err)
	}
	l, _ := saxlock.Read(dir)
	if h := l.Harnesses["chat"]; h.Image != chat.Image || h.Version != "" || h.Model != "gpt-6.2-sol" || len(*ran) != 0 {
		t.Errorf("chat: %+v, probes %v", h, *ran)
	}
	for model, key := range map[string]string{"": "ANTHROPIC_API_KEY", "gpt-6.2-sol": "OPENAI_API_KEY", "gemini-4-neon": "GEMINI_API_KEY", "openai:ft-1": "OPENAI_API_KEY"} {
		o := runOptions{Harness: "chat", Model: model}.BuiltinDefaults()
		if o.HarnessKeyEnv != key || o.Image != chat.Image {
			t.Errorf("%q: %+v", model, o)
		}
	}
	if o := (runOptions{Harness: "codex"}).BuiltinDefaults(); o.HarnessKeyEnv != "CODEX_API_KEY" {
		t.Errorf("codex: %+v", o)
	}
}
