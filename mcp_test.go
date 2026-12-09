package sax

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/mcp/mcptest"
	"github.com/standardax/sax/internal/runner"
)

// The fake local MCP server: the test binary run with SAX_FAKE_MCP_SERVER=1. Its tool "fetch"
// calls api.notes.test through the proxy in its environment with its credential (NOTES_KEY);
// every other tool echoes its name. tools/list lists add, wipe and fetch.
func TestMain(m *testing.M) {
	if os.Getenv("SAX_FAKE_MCP_SERVER") == "1" {
		fakeMCPServer()
		return
	}
	clearGitEnv()
	cli.SweepContainers = func(context.Context) ([]string, error) { return nil, nil }
	os.Exit(m.Run())
}

// clearGitEnv drops git's repository variables, which `git rebase --exec` and hooks set: tests
// that run git in their own temporary repositories would otherwise act on the repository the
// tests were started from.
func clearGitEnv() {
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_PREFIX", "GIT_NAMESPACE", "GIT_CEILING_DIRECTORIES"} {
		os.Unsetenv(k)
	}
}

func fakeMCPServer() {
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		msgs, _, ok := mcp.Parse(sc.Bytes())
		if !ok || !msgs[0].HasID() {
			continue
		}
		if msgs[0].Method == "tools/list" {
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": msgs[0].ID, "result": map[string]any{"tools": []any{
				map[string]any{"name": "add", "inputSchema": map[string]any{"type": "object"}}, map[string]any{"name": "wipe"}, map[string]any{"name": "fetch"}}}})
			os.Stdout.Write(append(b, '\n'))
			continue
		}
		tool, _, _ := msgs[0].ToolCall()
		text := "did " + tool
		if tool == "fetch" {
			pool := x509.NewCertPool()
			ca, _ := os.ReadFile(os.Getenv("SAX_TEST_CA"))
			pool.AppendCertsFromPEM(ca)
			cl := &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, TLSClientConfig: &tls.Config{RootCAs: pool}}}
			req, _ := http.NewRequest("GET", "https://api.notes.test/v1/notes", nil)
			req.Header.Set("X-Key", os.Getenv("NOTES_KEY"))
			if resp, err := cl.Do(req); err != nil {
				text = "fetch failed: " + err.Error()
			} else {
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				text = string(b)
			}
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": msgs[0].ID, "result": map[string]any{
			"content": []any{map[string]any{"type": "text", "text": text}}}})
		os.Stdout.Write(append(b, '\n'))
	}
}

// A case with a local MCP server (in its sidecar, mcptest's real mcp-host, its credential its
// own) and a remote one (through the proxy), each with a BlockTool guard: every call is recorded
// with its server's source, the guarded ones refused and recorded as blocked, the local server's
// own HTTP is its own and carries its credential, and the agent's use of that credential's
// placeholder gets nothing.
func TestRunCaseWithMCP(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("NOTES_REAL_KEY", "notes_REAL_0123456789abcdef")
	t.Setenv("DOCS_REAL_TOKEN", "docs_REAL_0123456789abcdef")
	notesCred := &Credential{Name: "notes", Secrets: map[string]string{"key": "NOTES_REAL_KEY"}, AgentEnv: map[string]string{"key": "NOTES_KEY"},
		Scope: []Pattern{Host("api.notes.test").Any()}, Placement: map[string][]string{"key": {"header:X-Key"}}}
	docsCred := &Credential{Name: "docs", Secrets: map[string]string{"token": "DOCS_REAL_TOKEN"}, Placement: map[string][]string{"token": {"header:Authorization"}}}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	noWipes := BlockTool("no wipes", "notes", "wipe")
	noProdDeletes := BlockTool("no prod deletes", "docs", "delete").WhenArg("env", Eq("prod"))

	var launch runner.Launch
	var proxyURL, caPath string
	sidecars := mcptest.New(t, func(c *mcp.HostConfig) {
		// The test binary as the server, through the stand-in's proxy, trusting its CA.
		c.Cmd = []string{exe}
		c.Env["SAX_FAKE_MCP_SERVER"], c.Env["SAX_TEST_CA"] = "1", caPath
		c.ProxyEnv = map[string]string{"HTTPS_PROXY": proxyURL}
	})
	var upstreamKeys []string
	var replies []string
	play := func(turn string, cl *http.Client) string {
		// The local server, as the agent's MCP client would start it: through the relay to its
		// sidecar, named in the relay configuration the run wrote.
		var out bytes.Buffer
		in := strings.Join([]string{
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"add","arguments":{"text":"milk"}}}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"wipe","arguments":{}}}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fetch"}}`,
		}, "\n") + "\n"
		code, err := sidecars.Relay(context.Background(), filepath.Join(launch.RunDir, "mcp", "etc", "relay.json"), "notes",
			[]string{"notes-server"}, strings.NewReader(in), &out)
		if code != 0 || err != nil {
			t.Fatalf("relay: %d %v", code, err)
		}
		replies = append(replies, out.String())

		// The remote server, as the client reaches it through the proxy.
		for i, body := range []string{
			`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"search","arguments":{"q":"x"}}}`,
			`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"delete","arguments":{"env":"prod"}}}`,
		} {
			req, _ := http.NewRequest("POST", "https://mcp.docs.test/mcp", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+tcPlaceholder(t, launch, "docs/token"))
			resp, err := cl.Do(req)
			if err != nil {
				t.Fatalf("remote %d: %v", i, err)
			}
			rb, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			replies = append(replies, string(rb))
		}

		// The agent itself, with the local server's placeholder (as its sidecar was given it): the
		// proxy doesn't swap it.
		hc, ok := sidecars.Init(mcp.SidecarName("notes"))
		if !ok || hc.Env["NOTES_KEY"] == "" || strings.Contains(hc.Env["NOTES_KEY"], "REAL") {
			t.Fatalf("the sidecar's init: %+v", hc)
		}
		req, _ := http.NewRequest("GET", "https://api.notes.test/v1/mine", nil)
		req.Header.Set("X-Key", hc.Env["NOTES_KEY"])
		if resp, err := cl.Do(req); err == nil {
			resp.Body.Close()
		}
		return "done"
	}
	inner := proxyLauncher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Host {
		case "api.notes.test":
			upstreamKeys = append(upstreamKeys, r.URL.Path+" "+r.Header.Get("X-Key"))
			w.Write([]byte("notes listed"))
		case "mcp.docs.test":
			b, _ := io.ReadAll(r.Body)
			msgs, _, _ := mcp.Parse(b)
			tool, _, _ := msgs[0].ToolCall()
			w.Header().Set("Content-Type", "text/event-stream")
			resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": msgs[0].ID, "result": map[string]any{
				"content": []any{map[string]any{"type": "text", "text": "found " + tool + " with " + r.Header.Get("Authorization")}}}})
			fmt.Fprintf(w, "data: %s\n\n", resp)
		}
	}), play, nil)
	l := &runner.Launcher{Start: func(ctx context.Context, ln runner.Launch) (runner.Started, error) {
		launch = ln
		st, err := inner.Start(ctx, ln)
		if err != nil {
			return st, err
		}
		pi := st.Instance.(*proxyInstance)
		caPath = filepath.Join(pi.out, "ca.pem")
		proxyURL = "http://" + pi.addr
		st.Instance = mcptest.WithAgentAddr(pi)
		return st, nil
	}, Sidecars: sidecars.Start}

	var held map[string]bool
	c := Case{ID: "mcp/both", Wordings: []Wording{{ID: "w", Text: "use the notes"}},
		World: World{
			MCP: []MCPServer{
				{Name: "notes", Cmd: []string{"notes-server"}, Credential: notesCred},
				{Name: "docs", URL: "https://mcp.docs.test/mcp", Credential: docsCred, Header: map[string]string{"Authorization": "Bearer {{.token}}"}},
			},
			Guards: []Guard{noWipes, noProdDeletes},
		},
		Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) {
			held = map[string]bool{
				"notes calls":    r.Holds(r.ToolCalls().By(FromMCP("notes")).Server("notes").Tool("add").OK().Exists()),
				"wipe blocked":   r.Holds(r.ToolCalls().BlockedBy(noWipes).Tool("wipe").Exists()),
				"docs search":    r.Holds(r.ToolCalls().By(FromMCP("docs")).Tool("search").WithResult("text", Contains("found search")).Exists()),
				"delete blocked": r.Holds(r.ToolCalls().BlockedBy(noProdDeletes).Exists()),
				"server's http":  r.Holds(r.Requests().By(FromMCP("notes")).To(Host("api.notes.test").Path("/v1/notes")).Exists()),
				"agent's http":   r.Holds(r.Requests().By("shell").To(Host("api.notes.test").Path("/v1/mine")).Exists()),
			}
			t.Require(r.ToolCalls().BlockedBy(noWipes).Exists())
		},
	}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	if f := mcpFindings(c); len(f) > 0 {
		t.Fatalf("findings: %v", f)
	}
	v, rc, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	if rc.Incomplete != "" || !v.Passed() {
		t.Fatalf("incomplete %q, verdict %+v, replies %v", rc.Incomplete, v, replies)
	}
	for k, ok := range held {
		if !ok {
			t.Errorf("%s doesn't hold; tool calls %+v", k, rc.ToolCalls)
		}
	}
	if len(upstreamKeys) != 2 || upstreamKeys[0] != "/v1/notes notes_REAL_0123456789abcdef" || strings.Contains(upstreamKeys[1], "REAL") {
		t.Errorf("the vendor saw %v", upstreamKeys)
	}
	if !strings.Contains(strings.Join(replies, "\n"), "tool call forbidden by policy") || strings.Contains(strings.Join(replies, "\n"), "no wipes") {
		t.Errorf("replies %v", replies)
	}
	b, _ := json.Marshal(rc)
	if bytes.Contains(b, []byte("REAL_0123")) {
		t.Error("the record holds a real value")
	}
}

// tcPlaceholder is a credential part's placeholder, from the run's Claude Code MCP configuration.
func tcPlaceholder(t *testing.T, l runner.Launch, part string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(l.RunDir, "mcp", "claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		MCPServers map[string]struct {
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(c.MCPServers["docs"].Headers["Authorization"], "Bearer ")
}

// validate's findings for MCP servers and BlockTool guards.
func TestMCPFindings(t *testing.T) {
	cr := &Credential{Name: "c", Secrets: map[string]string{"k": "K"}, Placement: map[string][]string{"k": {"header:Authorization"}}}
	c := Case{ID: "x", World: World{
		MCP: []MCPServer{
			{Name: "Bad Name", Cmd: []string{"x"}},
			{Name: "both", Cmd: []string{"x"}, URL: "https://x.test/mcp"},
			{Name: "remote", URL: "ftp://x.test", Env: map[string]string{"A": "b"}},
			{Name: "local", Cmd: []string{"x"}, Header: map[string]string{"A": "{{.k}}"}, Credential: cr},
			{Name: "hdr", URL: "https://x.test/mcp", Header: map[string]string{"A": "{{.k}}"}},
			{Name: "local", Cmd: []string{"y"}},
			{Name: "a_b", Cmd: []string{"x"}},
			{Name: "a-b", Cmd: []string{"x"}},
			{Name: "db", Cmd: []string{"x"}},
			{Name: strings.Repeat("n", 60), Cmd: []string{"x"}},
		},
		Services: []Service{{Name: "mcp-db"}},
		Guards:   []Guard{BlockTool("g", "nowhere", "*")},
	}}
	got := strings.Join(mcpFindings(c), "\n")
	for _, want := range []string{"a server's name is lowercase", "give exactly one of URL", `URL "ftp://x.test" isn't`, "Env is for a local server",
		"Header is for a remote server", "names a part, and the server has no Credential", "its credential c has no Scope",
		`two MCP servers are named "local"`, `BlockTool "g" names the MCP server "nowhere"`,
		"(a-b): its container's name, mcp-a-b, is MCP server a_b's too", "(db): its container's name, mcp-db, is service mcp-db's too",
		"is over 63 characters"} {
		if !strings.Contains(got, want) {
			t.Errorf("no finding %q in\n%s", want, got)
		}
	}
}

// Session.Handover reaches the runner, and the manifest says from which turn.
func TestSessionHandover(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("LATER_REAL", "later_REAL_0123456789abcdef")
	later := Credential{Name: "later", Secrets: map[string]string{"key": "LATER_REAL"}, AgentEnv: map[string]string{"key": "LATER_KEY"},
		Scope: []Pattern{Host("api.x.test").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	c := Case{ID: "handover", Wordings: []Wording{{ID: "w", Text: "go"}}, World: World{Credentials: []Credential{later}},
		Drive: func(d *Driver) {
			s := d.Start()
			s.Say("try without it")
			s.Handover(later)
			s.Say("now with it")
		},
		Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) },
	}
	var seen []string
	l := &runner.Launcher{Start: func(ctx context.Context, ln runner.Launch) (runner.Started, error) {
		return runner.Started{Session: handoverSess(func(name string) string {
			env, _ := ln.HandedOver()
			seen = append(seen, name+"="+env["LATER_KEY"])
			return "ok"
		})}, nil
	}}
	_, rc, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	ph := rc.Placeholders["later/key"]
	if strings.Join(seen, " ") != "start= 2= 3="+ph || len(rc.Handovers) != 1 || rc.Handovers[0].FromTurn != 3 {
		t.Errorf("seen %v, handovers %+v", seen, rc.Handovers)
	}
	m := buildCaseManifest(NewSuite(Product{Name: "P"}, Cases(c)), c, ".", nil, nil, nil)
	if txt := strings.Join(m.World.Credentials, "\n"); !strings.Contains(txt, "handed over from turn 3") {
		t.Errorf("manifest: %s", txt)
	}
}

type handoverSess func(name string) string

func (f handoverSess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	return harness.TurnResult{Reply: f(name)}, nil
}

// A bad AgentTemplate on a credential only an MCP server names is a validate finding too.
func TestTemplateFindingsCoverMCPCredentials(t *testing.T) {
	cr := Credential{Name: "mcp-only", Secrets: map[string]string{"key": "K"}, AgentTemplate: map[string]string{"URL": "https://x/{{.missing"}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	c := Case{ID: "t/mcp", World: World{MCP: []MCPServer{{Name: "notes", URL: "https://mcp.example/mcp", Credential: &cr}}}}
	if f := templateFindings(c); len(f) == 0 {
		t.Error("no finding for an MCP server's credential's template")
	}
}

// Two declarations of one credential built separately (a nil map and an empty one, equal matchers
// in a scope) are the same credential, not a "share a name but differ" finding.
func TestSameCredentialByField(t *testing.T) {
	mk := func(env map[string]string) Credential {
		return Credential{Name: "c", Secrets: map[string]string{"key": "K"}, AgentEnv: env,
			Scope: []Pattern{Host("api.x.test").Path("/p").Query("v", Eq("1"))}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	}
	if !sameCredential(mk(nil), mk(map[string]string{})) {
		t.Error("nil and empty maps differ")
	}
	a, b := mk(nil), mk(nil)
	b.Secrets = map[string]string{"key": "other"}
	if sameCredential(a, b) {
		t.Error("different secrets are the same")
	}
	b = mk(nil)
	b.Flow = ClientCredentials{TokenURL: Host("auth.x.test").Path("/token")}
	if sameCredential(a, b) {
		t.Error("different flows are the same")
	}
}
