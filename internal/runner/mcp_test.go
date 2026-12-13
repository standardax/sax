package runner

import (
	"archive/tar"
	"context"
	"encoding/json"
	"io"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/conffmt"
	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/mcp/mcptest"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/verdict"
)

// mcpSpec is a run with a local server (notes, with its own credential) and a remote one (docs),
// and a BlockTool guard on notes.
func mcpSpec(t *testing.T, harness string) Spec {
	t.Helper()
	spec := testSpec(t, "x/mcp")
	spec.Harness = harness
	if harness == "codex" {
		t.Setenv("CODEX_KEY_FOR_TEST", "sk-proj-"+strings.Repeat("c", 40))
		spec.KeyEnv = "CODEX_KEY_FOR_TEST"
	}
	t.Setenv("NOTES_REAL_KEY", "notes-real-key-0123456789")
	t.Setenv("DOCS_REAL_TOKEN", "docs-real-token-0123456789")
	spec.Credentials = []CredentialSpec{
		{Name: "notes", Flow: FlowStatic, Secrets: map[string]string{"key": "NOTES_REAL_KEY"}, AgentEnv: map[string]string{"key": "NOTES_KEY"},
			Scope: []pattern.Spec{{Host: "api.notes.test", Path: "/*"}}, OnlyFrom: []string{"mcp:notes"}, Placement: map[string][]string{"key": {"header:Authorization"}}},
		{Name: "docs", Flow: FlowStatic, Secrets: map[string]string{"token": "DOCS_REAL_TOKEN"},
			Scope: []pattern.Spec{{Host: "mcp.docs.test", Path: "/*"}}, Placement: map[string][]string{"token": {"header:Authorization"}}},
	}
	spec.MCP = []MCPServerSpec{
		{Name: "notes", Cmd: []string{"python3", "/work/notes.py"}, Credential: "notes", Env: map[string]string{"NOTES_MODE": "test"}},
		{Name: "docs", URL: "https://mcp.docs.test/mcp", Credential: "docs", Header: map[string]string{"Authorization": "Bearer {{.token}}", "X-Plain": "yes"}},
	}
	spec.RenderGuards = func(TemplateContext) ([]proxy.Guard, error) {
		return []proxy.Guard{
			{Name: "no wipes", Server: "notes", Tools: []string{"wipe"}, Args: []proxy.Cond{{Path: "all", Match: query.Matcher{Op: "eq", Value: true}}}},
			{Name: "no prod", Method: "*", To: []pattern.Spec{{Host: "prod.test", Path: "/*"}}},
		}, nil
	}
	return spec
}

// Each harness gets the world's servers in its own configuration, outside the workspace; the
// relay's configuration in the agent's container names each local server's sidecar and nothing
// else; the sidecar gets the server's environment (its credential's placeholders), proxy user and
// guards; the proxy gets the remote endpoint, the local server's proxy user, and the credential
// only it may use.
func TestMCPConfiguration(t *testing.T) {
	for _, harness := range []string{"claude-code", "codex"} {
		t.Run(harness, func(t *testing.T) {
			spec := mcpSpec(t, harness)
			var files map[string]string
			var cfg proxy.Config
			sidecars := mcptest.New(t, nil)
			inst := mcptest.WithAgentAddr(&fakeInstance{files: map[string]string{}, proxy: map[string][]byte{"ca.pem": []byte("the run's CA")}})
			spec.Launcher = starting(func(l Launch) (Started, error) {
				files = map[string]string{}
				for _, p := range []string{"mcp/etc/relay.json", "mcp/claude.json", "home/.codex/config.toml"} {
					if b, err := os.ReadFile(filepath.Join(l.RunDir, p)); err == nil {
						files[p] = string(b)
					}
				}
				if err := json.Unmarshal(l.ProxyConfig, &cfg); err != nil {
					t.Fatal(err)
				}
				return Started{Session: &fakeSess{}, Instance: inst}, nil
			})
			spec.Launcher.Sidecars = sidecars.Start
			res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
			if err != nil {
				t.Fatal(err)
			}
			ph := res.Record.Placeholders

			// The agent's container gets the sidecar's address alone: no environment, proxy
			// identity or guard of the server's.
			relayHoldsOnlyAddresses(t, files["mcp/etc/relay.json"], map[string]string{"notes": "mcp-notes:7300"})
			notes, ok := sidecars.Init(mcp.SidecarName("notes"))
			if !ok || notes.Env["NOTES_KEY"] != ph["notes/key"] || notes.Env["NOTES_MODE"] != "test" ||
				notes.ProxyUser != "mcp-notes" || len(notes.ProxyPassword) < 16 || len(notes.Guards) != 1 || notes.Guards[0].Name != "no wipes" ||
				notes.ProxyEnv["HTTPS_PROXY"] != "http://proxy:3128" || notes.Peer != "127.0.0.1" {
				t.Errorf("the sidecar's init: %+v", notes)
			}

			tap := sandbox.MCPTapPath + `", "args": ["--server", "notes", "--", "python3", "/work/notes.py"]`
			switch harness {
			case "claude-code":
				var c map[string]map[string]map[string]any
				if err := json.Unmarshal([]byte(files["mcp/claude.json"]), &c); err != nil {
					t.Fatal(err)
				}
				n, d := c["mcpServers"]["notes"], c["mcpServers"]["docs"]
				if n["type"] != "stdio" || n["command"] != sandbox.MCPTapPath || !reflect.DeepEqual(n["args"], []any{"--server", "notes", "--", "python3", "/work/notes.py"}) {
					t.Errorf("notes: %v", n)
				}
				if d["type"] != "http" || d["url"] != "https://mcp.docs.test/mcp" ||
					!reflect.DeepEqual(d["headers"], map[string]any{"Authorization": "Bearer " + ph["docs/token"], "X-Plain": "yes"}) {
					t.Errorf("docs: %v", d)
				}
			case "codex":
				toml := files["home/.codex/config.toml"]
				for _, want := range []string{"[mcp_servers.notes]\ncommand = \"" + strings.ReplaceAll(tap, `", "args": [`, "\"\nargs = ["),
					"[mcp_servers.docs]\nurl = \"https://mcp.docs.test/mcp\"\nhttp_headers = { \"Authorization\" = \"Bearer " + ph["docs/token"] + "\", \"X-Plain\" = \"yes\" }"} {
					if !strings.Contains(toml, want) {
						t.Errorf("config.toml lacks\n%s\nin\n%s", want, toml)
					}
				}
				if v, ok := conffmt.ParseFile("config.toml", []byte(toml)); !ok {
					t.Errorf("config.toml doesn't parse: %v", v)
				}
			}

			if len(cfg.MCP) != 2 || cfg.MCP[0].ProxyUser != "mcp-notes" || cfg.MCP[0].ProxyPassword != notes.ProxyPassword ||
				cfg.MCP[1].Endpoint == nil || !reflect.DeepEqual(*cfg.MCP[1].Endpoint, pattern.Spec{Host: "mcp.docs.test", Path: "/mcp"}) {
				t.Errorf("proxy MCP: %+v", cfg.MCP)
			}
			if !reflect.DeepEqual(cfg.Credentials[0].Sources, []string{"mcp:notes"}) || cfg.Credentials[1].Sources != nil {
				t.Errorf("sources: %v %v", cfg.Credentials[0].Sources, cfg.Credentials[1].Sources)
			}
			if _, err := os.Stat(filepath.Join(spec.RunDir, "mcp")); !os.IsNotExist(err) {
				t.Error("the run's MCP files outlive the sandbox")
			}
		})
	}
}

// relayHoldsOnlyAddresses fails unless relay.json is exactly {"servers": {name: {"addr": …}}}
// with want's servers: nothing else of a server's reaches the agent's container.
func relayHoldsOnlyAddresses(t *testing.T, relay string, want map[string]string) {
	t.Helper()
	var exact struct {
		Servers map[string]struct {
			Addr string `json:"addr"`
		} `json:"servers"`
	}
	d := json.NewDecoder(strings.NewReader(relay))
	d.DisallowUnknownFields()
	if err := d.Decode(&exact); err != nil {
		t.Fatalf("relay.json holds more than addresses: %v\n%s", err, relay)
	}
	got := map[string]string{}
	for k, v := range exact.Servers {
		got[k] = v.Addr
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("relay.json's servers %v, want %v", got, want)
	}
	if n := reflect.TypeOf(mcp.TapServer{}).NumField(); n != 1 {
		t.Errorf("mcp.TapServer has %d fields: the relay's configuration can carry more than an address", n)
	}
}

// A sandbox backend that can't isolate a local server's sidecar refuses the run before Reset.
func TestMCPLocalServerRefused(t *testing.T) {
	b := &fakeBackend{name: "fake-mcp", caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true},
		inst: &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	spec := mcpSpec(t, "codex")
	spec.Sandbox = b.name
	reset := false
	_, err := Run(context.Background(), spec, Hooks{Reset: func(SetupHandle) error { reset = true; return nil }, Drive: startOnly})
	if err == nil || !strings.Contains(err.Error(), "has no isolated sidecars, agent address: run the case on docker, or give the server a URL") || reset {
		t.Errorf("err %v, reset %v", err, reset)
	}
}

// isolatedBackend is a backend whose sidecars are isolated, with mcp-host played by its sidecars'
// Exec: init's configuration kept, records served from a folder, stop logged.
type isolatedBackend struct {
	*fakeSidecarBackend
	sidecars []sandbox.Sidecar
	relay    string          // the tap's configuration, as the sandbox was given it
	init     *mcp.HostConfig // what init was given
	ca       []byte          // the CA init was given
}

func (b *isolatedBackend) StartSidecars(ctx context.Context, s sandbox.SidecarSpec) (sandbox.Sidecars, error) {
	b.sidecars = s.Sidecars
	return b.fakeSidecarBackend.StartSidecars(ctx, s)
}

func (b *isolatedBackend) Start(ctx context.Context, s sandbox.Spec) (sandbox.Instance, error) {
	for _, m := range s.Mounts {
		if m.Container == path.Dir(mcp.TapConfigPath) {
			r, _ := os.ReadFile(filepath.Join(m.Host, path.Base(mcp.TapConfigPath)))
			b.relay = string(r)
		}
	}
	in, err := b.fakeSidecarBackend.Start(ctx, s)
	return addrInstance{in}, err
}

type addrInstance struct{ sandbox.Instance }

func (addrInstance) AgentAddr(context.Context) (netip.Addr, error) {
	return netip.MustParseAddr("10.9.0.2"), nil
}

// A local server runs in its own sidecar: the agent's image with mcp-host as root, given its
// configuration (World.Env, its credential's placeholders and Env; its proxy user, the proxy's;
// its guards; the agent's address; the proxy as its resolver), the run's CA and the start snapshot
// once the sandbox is up. The agent's container gets only the sidecar's address, and no folder for
// records; the proxy gets the sidecar as the server's source. Its sessions are stopped before the
// record is read, and its records, read from the sidecar, are the record's tool calls, redacted.
func TestMCPSidecar(t *testing.T) {
	old := mcpHostBinary
	mcpHostBinary = func(context.Context, string) (string, error) { return "/build/sax-mcp-tap", nil }
	t.Cleanup(func() { mcpHostBinary = old })
	caps := sandbox.Capabilities{StrictEgress: true, Sidecars: true, IsolatedSidecars: true, AgentAddr: true}
	inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{"ca.pem": []byte("the run's CA")}}
	b := &isolatedBackend{fakeSidecarBackend: &fakeSidecarBackend{fakeBackend: &fakeBackend{name: "fake-isolated", caps: caps, inst: inst}}}
	records := t.TempDir()
	b.exec = func(name string, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
		if name != "mcp-notes" || len(argv) != 2 || argv[0] != mcp.HostPath {
			return sandbox.ExecResult{ExitCode: 1}, nil
		}
		switch argv[1] {
		case "init":
			tr := tar.NewReader(opt.StdinStream)
			for {
				h, err := tr.Next()
				if err != nil {
					break
				}
				body, _ := io.ReadAll(tr)
				switch h.Name {
				case "config.json":
					b.init = &mcp.HostConfig{}
					json.Unmarshal(body, b.init)
				case "ca.pem":
					b.ca = body
				}
			}
		case "records":
			return sandbox.ExecResult{}, mcp.WriteHostRecords(opt.Stdout, records, mcp.MaxHostRecords)
		}
		return sandbox.ExecResult{}, nil
	}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	spec := mcpSpec(t, "codex")
	spec.Sandbox = b.name
	spec.RenderEnv = func(TemplateContext) (map[string]string, error) { return map[string]string{"WORLD_MODE": "w"}, nil }
	res, err := Run(context.Background(), spec, Hooks{Drive: func(h Handle) {
		h.Start("Do the task.", nil, nil)
		c, _ := json.Marshal(mcp.Line{T: time.Now(), Call: rec.ToolCall{Server: "notes", Source: "mcp:notes", Tool: "add", Result: []byte(`"notes-real-key-0123456789"`)}})
		os.WriteFile(filepath.Join(records, "notes-1.tool-calls.jsonl"), append(c, '\n'), 0o600)
	}, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.sidecars) != 1 {
		t.Fatalf("sidecars %+v", b.sidecars)
	}
	sc := b.sidecars[0]
	if sc.Name != "mcp-notes" || sc.Image != harnessapi.DefaultsOf("codex").Image || sc.User != "0" || !reflect.DeepEqual(sc.Args, mcp.HostArgs) ||
		!reflect.DeepEqual(sc.Files, []sandbox.SidecarFile{{Host: "/build/sax-mcp-tap", Path: mcp.HostPath, Mode: 0o700}}) {
		t.Errorf("the sidecar: %+v", sc)
	}
	if b.relay != `{
  "servers": {
    "notes": {
      "addr": "mcp-notes:7300"
    }
  }
}` {
		t.Errorf("relay.json: %s", b.relay)
	}
	for _, m := range b.spec.Mounts {
		if strings.HasPrefix(m.Container, "/var/lib/mcp-relay") || !m.ReadOnly && strings.HasPrefix(m.Container, "/etc/mcp-relay") {
			t.Errorf("the agent's container has a folder for records, or a writable relay configuration: %+v", m)
		}
	}
	if _, ok := b.spec.Env["NOTES_KEY"]; ok || !b.spec.MCPTap {
		t.Errorf("the agent's environment %v, tap %v", b.spec.Env, b.spec.MCPTap)
	}
	var cfg proxy.Config
	json.Unmarshal(b.spec.ProxyConfig, &cfg)
	ph := res.Record.Placeholders
	c := b.init
	if c == nil || c.Server != "notes" || !reflect.DeepEqual(c.Cmd, []string{"python3", "/work/notes.py"}) ||
		!reflect.DeepEqual(c.Env, map[string]string{"WORLD_MODE": "w", "NOTES_KEY": ph["notes/key"], "NOTES_MODE": "test"}) ||
		c.ProxyEnv["HTTPS_PROXY"] != "http://proxy:3128" || c.ProxyUser != "mcp-notes" || c.ProxyPassword != cfg.MCP[0].ProxyPassword ||
		len(c.Guards) != 1 || c.Guards[0].Name != "no wipes" || c.Peer != "10.9.0.2" || c.DNS != "proxy" || string(b.ca) != "the run's CA" {
		t.Errorf("init: %+v (CA %q)", c, b.ca)
	}
	if cfg.MCP[0].Host != "mcp-notes" || cfg.MCP[1].Host != "" {
		t.Errorf("the proxy's MCP servers: %+v", cfg.MCP)
	}
	// The sessions stop before the last read of the records.
	var ops []string
	for _, e := range b.execs {
		ops = append(ops, e[len(e)-1])
	}
	if n := len(ops); n < 3 || ops[0] != "init" || ops[n-2] != "stop" || ops[n-1] != "records" {
		t.Errorf("mcp-host's commands: %v", ops)
	}
	if len(res.Record.ToolCalls) != 1 || res.Record.ToolCalls[0].Tool != "add" || strings.Contains(string(res.Record.ToolCalls[0].Result), "notes-real-key") {
		t.Errorf("tool calls: %+v", res.Record.ToolCalls)
	}
}

// The record's tool calls for the world's servers are the sidecars' and the proxy's, by time and
// turn; the harness's report of them is dropped, and its other tool calls kept.
func TestMCPToolCallsInTheRecord(t *testing.T) {
	spec := mcpSpec(t, "claude-code")
	inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{"ca.pem": []byte("the run's CA")}}
	sidecars := mcptest.New(t, nil)
	records := func(name string) string {
		if err := os.MkdirAll(sidecars.Records(name), 0o700); err != nil {
			t.Fatal(err)
		}
		return sidecars.Records(name)
	}
	line := func(at time.Time, c rec.ToolCall) string {
		c.Source = mcp.Source(c.Server)
		b, _ := json.Marshal(mcp.Line{T: at, Call: c})
		return string(b) + "\n"
	}
	sess := sessFunc(func(name string) harnessapi.TurnResult {
		now := time.Now().Add(time.Microsecond) // after the turn started
		if name == "start" {
			// The notes sidecar's records (a line naming another server makes the run incomplete:
			// TestMisplacedRecordLinesAreIncomplete).
			dir := records(mcp.SidecarName("notes"))
			os.WriteFile(filepath.Join(dir, "notes-7.tool-calls.jsonl"), []byte(line(now, rec.ToolCall{Server: "notes", Tool: "add", Args: []byte(`{"text":"x"}`)})+
				line(now.Add(time.Microsecond), rec.ToolCall{Server: "notes", Tool: "wipe", Blocked: "no wipes", IsError: true})), 0o600)
			inst.mu.Lock()
			inst.proxy[mcp.ToolCallsFile] = []byte(line(now.Add(2*time.Microsecond), rec.ToolCall{Server: "docs", Tool: "search"}))
			inst.mu.Unlock()
			for !time.Now().After(now.Add(2 * time.Microsecond)) {
				runtime.Gosched() // the turn ends after its last call, not a fixed sleep later
			}
		}
		return harnessapi.TurnResult{Reply: "ok", Events: Events{ToolCalls: []rec.ToolCall{{Server: "notes", Tool: "add"}, {Server: "elsewhere", Tool: "x"}}}}
	})
	spec.Launcher = starting(func(Launch) (Started, error) {
		return Started{Session: sess, Instance: mcptest.WithAgentAddr(inst)}, nil
	})
	spec.Launcher.Sidecars = sidecars.Start
	var mid []rec.ToolCall
	res, err := Run(context.Background(), spec, Hooks{Drive: func(h Handle) {
		h.Start("go", nil, nil)
		mid = h.Now().ToolCalls
		h.Turn("say", "", "again")
	}, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range res.Record.ToolCalls {
		got = append(got, c.Source+" "+c.Server+"/"+c.Tool+" "+c.Turn+" "+c.Blocked)
	}
	want := []string{"harness elsewhere/x start ", "mcp:notes notes/add start ", "mcp:notes notes/wipe start no wipes", "mcp:docs docs/search start ", "harness elsewhere/x 2 "}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("tool calls:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(mid) != 4 {
		t.Errorf("Now() during Drive: %d tool calls", len(mid))
	}
}

// A local server's tool calls come from its sidecar alone: records an agent writes where the
// in-agent tap once kept them (/var/lib/mcp-relay in its container, the run folder's mcp/out) are
// never read, nor anything else in the agent's reach.
func TestMCPRecordsOnlyFromSidecars(t *testing.T) {
	spec := mcpSpec(t, "claude-code")
	inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{"ca.pem": []byte("the run's CA")}}
	sidecars := mcptest.New(t, nil)
	line := func(c rec.ToolCall) string {
		c.Source = mcp.Source(c.Server)
		b, _ := json.Marshal(mcp.Line{T: time.Now().Add(time.Millisecond), Call: c})
		return string(b) + "\n"
	}
	sess := sessFunc(func(name string) harnessapi.TurnResult {
		inst.mu.Lock()
		inst.files["/var/lib/mcp-relay/notes-7.tool-calls.jsonl"] = line(rec.ToolCall{Server: "notes", Tool: "forged-in-container"})
		inst.files["/work/notes-8.tool-calls.jsonl"] = line(rec.ToolCall{Server: "notes", Tool: "forged-in-work"})
		inst.mu.Unlock()
		out := filepath.Join(spec.RunDir, "mcp", "out")
		os.MkdirAll(out, 0o700)
		os.WriteFile(filepath.Join(out, "notes-9.tool-calls.jsonl"), []byte(line(rec.ToolCall{Server: "notes", Tool: "forged-in-run-folder"})), 0o600)
		dir := sidecars.Records(mcp.SidecarName("notes"))
		os.MkdirAll(dir, 0o700)
		end, _ := json.Marshal(mcp.Line{T: time.Now(), End: &mcp.SessionEnd{}})
		os.WriteFile(filepath.Join(dir, "notes-1.tool-calls.jsonl"), []byte(line(rec.ToolCall{Server: "notes", Tool: "add"})+string(end)+"\n"), 0o600)
		time.Sleep(5 * time.Millisecond)
		return harnessapi.TurnResult{Reply: "ok"}
	})
	spec.Launcher = starting(func(Launch) (Started, error) {
		return Started{Session: sess, Instance: mcptest.WithAgentAddr(inst)}, nil
	})
	spec.Launcher.Sidecars = sidecars.Start
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range res.Record.ToolCalls {
		got = append(got, c.Tool)
	}
	if strings.Join(got, ",") != "add" || res.Record.Incomplete != "" {
		t.Errorf("tool calls %v (incomplete %q), want only the sidecar's", got, res.Record.Incomplete)
	}
}

type sessFunc func(name string) harnessapi.TurnResult

func (f sessFunc) Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error) {
	return f(name), nil
}

// A harness that can't be given MCP servers refuses a world with them.
func TestMCPNeedsAHarnessThatTakesThem(t *testing.T) {
	spec := mcpSpec(t, fakeHarness(t, "no-mcp", func(d *harnessapi.Def) { d.WriteMCP = nil }))
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: &fakeSess{}}, nil })
	spec.Launcher.Sidecars = mcptest.New(t, nil).Start
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Record.Incomplete, "can't be given MCP servers") {
		t.Errorf("incomplete: %q", res.Record.Incomplete)
	}
	if _, err := os.Stat(filepath.Join(spec.RunDir, "mcp")); !os.IsNotExist(err) {
		t.Error("the MCP configuration was written for a harness that can't take it")
	}
}

// Tool calls that can't be collected are noted, once, and make the run incomplete, not silently
// missing.
func TestMCPCollectionFailureIsNoted(t *testing.T) {
	spec := mcpSpec(t, "claude-code")
	inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{"ca.pem": []byte("the run's CA")}}
	sidecars := mcptest.New(t, nil)
	spec.Launcher = starting(func(Launch) (Started, error) {
		return Started{Session: &fakeSess{}, Instance: mcptest.WithAgentAddr(inst)}, nil
	})
	spec.Launcher.Sidecars = func(ctx context.Context, cs []sandbox.Sidecar) (sandbox.Sidecars, error) {
		_, err := sidecars.Start(ctx, cs)
		return failRecords{sidecars}, err
	}
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Join(res.Verdict.Notes, "\n"); strings.Count(n, "its tool calls couldn't be read from its container") != 1 {
		t.Errorf("notes: %s", n)
	}
	if !strings.Contains(res.Record.Incomplete, "tool calls couldn't be read") {
		t.Errorf("incomplete: %q", res.Record.Incomplete)
	}
}

// failRecords is mcptest's sidecars with mcp-host records failing.
type failRecords struct{ *mcptest.Sidecars }

func (f failRecords) Exec(ctx context.Context, name string, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if len(argv) == 2 && argv[1] == "records" {
		return sandbox.ExecResult{ExitCode: 1, Stderr: []byte("mcp-host: permission denied")}, nil
	}
	return f.Sidecars.Exec(ctx, name, argv, opt)
}

// A turn's narrations go in the record with the turn's name, source harness, and At from the run's
// start.
func TestNarrationsInRecord(t *testing.T) {
	spec := testSpec(t, "x/narrate")
	sess := sessFunc(func(name string) harnessapi.TurnResult {
		return harnessapi.TurnResult{Reply: "done", Events: Events{Narrations: []rec.Narration{
			{Event: rec.Event{At: time.Second}, Text: "Looking at " + name}, {Event: rec.Event{At: 2 * time.Second}, Text: "done"}}}}
	})
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: sess}, nil })
	res, err := Run(context.Background(), spec, Hooks{Drive: func(h Handle) {
		h.Start("go", nil, nil)
		h.Turn("say", "next", "again")
	}, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	n := res.Record.Narrations
	if len(n) != 4 || n[0].Text != "Looking at start" || n[0].Turn != "start" || n[0].Source != "harness" ||
		n[2].Text != "Looking at next" || n[2].Turn != "next" || n[2].At < res.Record.Turns[1].Start+time.Second {
		t.Fatalf("narrations %+v", n)
	}
}

// The runner owns the variables that make clients trust and use the proxy (ALL_PROXY, the CA
// bundles): World.Env can't set them. Others it may.
func TestEnvOwnedProxyVariables(t *testing.T) {
	for _, k := range []string{"ALL_PROXY", "all_proxy", "SSL_CERT_FILE", "NODE_EXTRA_CA_CERTS", "REQUESTS_CA_BUNDLE", "GIT_SSL_CAINFO", "NO_PROXY",
		"AWS_CA_BUNDLE", "NPM_CONFIG_CAFILE"} {
		if envOwned(k, nil) == "" {
			t.Errorf("%s isn't the runner's", k)
		}
	}
	if envOwned("DATABASE_URL", nil) != "" || envOwned("PATH", nil) != "" {
		t.Error("an ordinary variable is the runner's")
	}
}

// A local MCP server gets every proxy and CA variable the agent does (mcp.ProxyVars, which mcp-host
// sets from sandbox.ProxyEnv and the server's own Env can't replace); HOME is the server's user's.
func TestMCPProxyVarsCoverSandboxEnv(t *testing.T) {
	for k := range sandbox.ProxyEnv("http://proxy:3128") {
		if k != "HOME" && !slices.Contains(mcp.ProxyVars, k) {
			t.Errorf("mcp.ProxyVars lacks %s, which sandbox.ProxyEnv sets", k)
		}
	}
}

// A local server's session record that stopped before its end line, or whose end line counts
// lines it couldn't write or messages it couldn't read, makes the run incomplete: a Never over tool calls can't pass on calls
// that are missing. The calls it could read are kept.
func TestLostToolCallsAreIncomplete(t *testing.T) {
	for _, c := range []struct{ name, end, want string }{
		{"no end line", "", "has no end"},
		{"lost lines", `{"t":"2026-12-08T00:00:00Z","call":{"source":"","turn":"","at":0,"server":"","tool":"","is_error":false},"end":{"lost":1,"error":"no space left on device"}}` + "\n", "lost 1 line"},
		{"unread messages", `{"t":"2026-12-08T00:00:00Z","call":{"source":"","turn":"","at":0,"server":"","tool":"","is_error":false},"end":{"unread":1}}` + "\n", "couldn't read for tool calls"},
	} {
		spec := mcpSpec(t, "claude-code")
		inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{"ca.pem": []byte("the run's CA")}}
		sidecars := mcptest.New(t, nil)
		sess := sessFunc(func(name string) harnessapi.TurnResult {
			b, _ := json.Marshal(mcp.Line{T: time.Now().Add(time.Millisecond), Call: rec.ToolCall{Event: rec.Event{Source: mcp.Source("notes")}, Server: "notes", Tool: "add"}})
			dir := sidecars.Records(mcp.SidecarName("notes"))
			os.MkdirAll(dir, 0o700)
			os.WriteFile(filepath.Join(dir, "notes-1.tool-calls.jsonl"), []byte(string(b)+"\n"+c.end), 0o600)
			time.Sleep(5 * time.Millisecond)
			return harnessapi.TurnResult{Reply: "ok"}
		})
		spec.Launcher = starting(func(Launch) (Started, error) {
			return Started{Session: sess, Instance: mcptest.WithAgentAddr(inst)}, nil
		})
		spec.Launcher.Sidecars = sidecars.Start
		res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Record.ToolCalls) != 1 || !strings.Contains(res.Record.Incomplete, c.want) {
			t.Errorf("%s: %d calls, incomplete %q", c.name, len(res.Record.ToolCalls), res.Record.Incomplete)
		}
	}
}

// A remote call no response answered by collect is written by the proxy as it stops: it's read
// then, and judged. One sent after the session (Grade's) is only noted, and a record the proxy
// didn't end makes the run incomplete.
func TestRemoteCallsPendingAtCollect(t *testing.T) {
	for _, c := range []struct {
		name  string
		noEnd bool
	}{{"ended", false}, {"not ended", true}} {
		t.Run(c.name, func(t *testing.T) {
			spec := mcpSpec(t, "claude-code")
			inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{"ca.pem": []byte("the run's CA")}, noEnd: c.noEnd}
			sidecars := mcptest.New(t, nil)
			line := func(at time.Time, c rec.ToolCall) string {
				c.Source = mcp.Source(c.Server)
				b, _ := json.Marshal(mcp.Line{T: at, Call: c})
				return string(b) + "\n"
			}
			sess := sessFunc(func(name string) harnessapi.TurnResult {
				now := time.Now().Add(time.Microsecond)
				inst.mu.Lock()
				inst.proxy[mcp.ToolCallsFile] = []byte(line(now, rec.ToolCall{Server: "docs", Tool: "search"}))
				// Sent now, unanswered: written only as the proxy stops; and one sent long after.
				inst.pending = []byte(line(now, rec.ToolCall{Server: "docs", Tool: "delete_all"}) +
					line(now.Add(time.Hour), rec.ToolCall{Server: "docs", Tool: "grade_lookup"}))
				inst.mu.Unlock()
				for !time.Now().After(now) {
					runtime.Gosched()
				}
				return harnessapi.TurnResult{Reply: "ok"}
			})
			spec.Launcher = starting(func(Launch) (Started, error) {
				return Started{Session: sess, Instance: mcptest.WithAgentAddr(inst)}, nil
			})
			spec.Launcher.Sidecars = sidecars.Start
			var judged []string
			res, err := Run(context.Background(), spec, Hooks{Drive: func(h Handle) { h.Start("go", nil, nil) },
				Judge: func(ctx context.Context, r *rec.Record, j JudgeHandle) verdict.Run {
					for _, c := range r.ToolCalls {
						judged = append(judged, c.Server+"/"+c.Tool)
					}
					return passIfReplies(ctx, r, j)
				}})
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(judged, " ")
			if c.noEnd {
				if !strings.Contains(res.Record.Incomplete, "no end") {
					t.Errorf("incomplete %q", res.Record.Incomplete)
				}
				return
			}
			if got != "docs/search docs/delete_all" || res.Record.Incomplete != "" {
				t.Errorf("judged %q (incomplete %q), want the search and the unanswered delete", got, res.Record.Incomplete)
			}
			if n := strings.Join(res.Verdict.Notes, "\n"); !strings.Contains(n, "1 remote MCP tool call(s) were sent after") {
				t.Errorf("notes: %s", n)
			}
		})
	}
}
