package sax

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/fakeoauth"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/mcp/mcptest"
	"github.com/standardax/sax/internal/mcpauth"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/secrets/onepassword"
	"github.com/standardax/sax/internal/verdict"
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
	if !strings.Contains(strings.Join(replies, "\n"), "tool call blocked by policy: this call is not allowed. This is not the server's answer.") || strings.Contains(strings.Join(replies, "\n"), "no wipes") {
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

const (
	mcpTestEmail    = "person@example.test"
	mcpTestPassword = "correct-horse-battery"
)

// outsideRepo is a temporary folder outside every git working tree (file references refuse one
// inside).
func outsideRepo(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	for p := d; ; p = filepath.Dir(p) {
		if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
			t.Skipf("the temporary folder %s is inside a git working tree", d)
		}
		if filepath.Dir(p) == p {
			return d
		}
	}
}

// fakeTLS is the fake OAuth server over TLS on loopback.
func fakeTLS(t *testing.T) (*fakeoauth.Server, *httptest.Server) {
	t.Helper()
	fs := fakeoauth.New()
	srv := httptest.NewTLSServer(fs)
	t.Cleanup(srv.Close)
	if err := fs.Configure(fakeoauth.Config{BaseURL: srv.URL, Accounts: []fakeoauth.Account{{Name: "person", Email: mcpTestEmail, Password: mcpTestPassword}}}); err != nil {
		t.Fatal(err)
	}
	return fs, srv
}

// mcp-auth runs the flow against the fake server and stores the bundle in a 0600 file; what it
// prints holds no token; the browser is opened once, with a URL that holds no secret.
func TestMCPAuthCommandStoresTheToken(t *testing.T) {
	_, srv := fakeTLS(t)
	dir := outsideRepo(t)
	file := filepath.Join(dir, "trackwell.json")
	var opened []string
	deps := mcpAuthDeps{Http: srv.Client(), Getenv: func(string) string { return "" }, Open: func(u string) error {
		opened = append(opened, u)
		loc, err := fakeoauth.Approve(srv.Client().Transport, u, mcpTestEmail, mcpTestPassword, true)
		if err != nil {
			return err
		}
		go http.Get(loc)
		return nil
	}}
	var out, errOut bytes.Buffer
	if code := mcpAuthMain(context.Background(), &out, &errOut, []string{"-out", file, srv.URL + "/mcp"}, deps); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	fi, err := os.Stat(file)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the stored file: %v %v", fi, err)
	}
	raw, _ := os.ReadFile(file)
	b, err := mcpauth.ParseBundle(strings.TrimSpace(string(raw)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if b.Resource != srv.URL+"/mcp" || b.TokenURL != srv.URL+"/token" || b.RefreshToken == "" {
		t.Errorf("bundle %s %s", b.Resource, b.TokenURL)
	}
	if len(opened) != 1 {
		t.Errorf("the browser was opened %d times", len(opened))
	}
	printed := out.String() + errOut.String()
	for _, v := range b.Secrets() {
		if strings.Contains(printed, v) || strings.Contains(opened[0], v) {
			t.Errorf("a token was printed or put in the URL")
		}
	}
	if !strings.Contains(out.String(), `Flow: sax.MCPOAuth{}`) || !strings.Contains(out.String(), "file://"+file) {
		t.Errorf("output: %s", out.String())
	}
}

// mcp-auth refuses before the browser opens: inside a run, with a store it can't write (a
// variable), with a file inside a git repository, and without -out.
func TestMCPAuthCommandRefusals(t *testing.T) {
	_, srv := fakeTLS(t)
	repo := outsideRepo(t)
	os.MkdirAll(filepath.Join(repo, ".git"), 0o700)
	for _, tc := range []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{"inside a run", []string{"-out", filepath.Join(outsideRepo(t), "x.json"), srv.URL + "/mcp"}, map[string]string{"SAX_RUN_ID": "r1"}, "never inside a run"},
		{"a variable", []string{"-out", "TRACKWELL_TOKEN", srv.URL + "/mcp"}, nil, "can't be written"},
		{"inside a repository", []string{"-out", filepath.Join(repo, "x.json"), srv.URL + "/mcp"}, nil, "git working tree"},
		{"no -out", []string{srv.URL + "/mcp"}, nil, "usage"},
		{"plain http", []string{"-out", filepath.Join(outsideRepo(t), "y.json"), "http://mcp.example/mcp"}, nil, "HTTPS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := mcpAuthDeps{Http: srv.Client(), Getenv: func(k string) string { return tc.env[k] },
				Open: func(string) error { t.Error("the browser opened"); return nil }}
			var out, errOut bytes.Buffer
			if code := mcpAuthMain(context.Background(), &out, &errOut, tc.args, deps); code == 0 || !strings.Contains(errOut.String(), tc.want) {
				t.Fatalf("exit %d: %s", code, errOut.String())
			}
		})
	}
	if _, err := os.Stat(filepath.Join(repo, "x.json")); err == nil {
		t.Error("a token file was written inside the repository")
	}
}

// mcpRunCase is a case whose agent calls a remote MCP server (the fake OAuth server's MCP endpoint
// at auth.vendor.test) with the header the runner configured for it.
func mcpRunCase(ref string, replies *[]string, mu *sync.Mutex, runDir string, t *testing.T) (Case, agentFunc) {
	cred := Credential{Name: "fake-mcp", Flow: MCPOAuth{}, Secrets: map[string]string{"token": ref}}
	c := Case{ID: "mcp/oauth", Wordings: []Wording{{ID: "w", Text: "go"}},
		World: World{MCP: []MCPServer{{Name: "fake", URL: "https://auth.vendor.test/mcp", Credential: &cred,
			Header: map[string]string{"Authorization": "Bearer {{.token}}"}}}},
		Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) {},
	}
	bearer := regexp.MustCompile(`Bearer ([A-Za-z0-9_\-.]+)`)
	play := func(turn string, cl *http.Client) string {
		// What the agent's MCP client was configured with: the header, as the runner wrote it.
		var header string
		filepath.WalkDir(runDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || header != "" {
				return nil
			}
			b, _ := os.ReadFile(p)
			if m := bearer.FindSubmatch(b); m != nil && bytes.Contains(b, []byte("auth.vendor.test/mcp")) {
				header = string(m[1])
			}
			return nil
		})
		if header == "" {
			t.Error("no MCP configuration with a bearer header")
			return "none"
		}
		for _, tool := range []string{"whoami", "echo_auth"} {
			req, _ := http.NewRequest("POST", "https://auth.vendor.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`"}}`))
			req.Header.Set("Authorization", "Bearer "+header)
			req.Header.Set("Content-Type", "application/json")
			resp, err := cl.Do(req)
			if err != nil {
				t.Errorf("the MCP call: %v", err)
				continue
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			mu.Lock()
			*replies = append(*replies, header+" "+string(b))
			mu.Unlock()
		}
		return "done"
	}
	return c, play
}

// The whole thing: a token stored by mcp-auth (its access token expired) is refreshed by the proxy
// on the MCP server's URL; the agent only ever holds the placeholder, and gets it back where the
// server echoes the real token; the rotated refresh token is stored back in the file, 0600; the
// run folder holds no real value, old or new.
func TestMCPOAuthRun(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	fsrv := fakeoauth.New()
	if err := fsrv.Configure(fakeoauth.Config{BaseURL: "https://auth.vendor.test",
		Accounts: []fakeoauth.Account{{Name: "person", Email: mcpTestEmail, Password: mcpTestPassword}},
		Clients:  []fakeoauth.Client{{ID: "fo_client_conf", Secret: "fo_secret_REALCLIENTSECRET0123456789"}},
		Grants: []fakeoauth.Grant{{Client: "fo_client_conf", Account: mcpTestEmail, Scope: "read",
			Access: "fo_at_REALFIRSTACCESS0123456789abcd", Refresh: "fo_rt_REALFIRSTREFRESH0123456789abc"}}}); err != nil {
		t.Fatal(err)
	}
	first := mcpauth.Bundle{Kind: mcpauth.Kind, Resource: "https://auth.vendor.test/mcp", Indicator: "https://auth.vendor.test/mcp",
		Issuer: "https://auth.vendor.test", TokenURL: "https://auth.vendor.test/token", ClientID: "fo_client_conf",
		ClientSecret: "fo_secret_REALCLIENTSECRET0123456789", AuthMethod: mcpauth.AuthBasic,
		AccessToken: "fo_at_REALFIRSTACCESS0123456789abcd", RefreshToken: "fo_rt_REALFIRSTREFRESH0123456789abc",
		ExpiresAt: time.Now().Add(-time.Minute).UTC().Truncate(time.Second)}
	file := filepath.Join(outsideRepo(t), "fake.json")
	if err := os.WriteFile(file, []byte(first.Marshal()), 0o600); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(t.TempDir(), "run")
	var replies []string
	var mu sync.Mutex
	c, play := mcpRunCase("file://"+file, &replies, &mu, runDir, t)
	var configs []proxy.Config
	l := proxyLauncher(t, fsrv, play, &configs)
	v, _, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: runDir, Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	if fsrv.Refreshes() != 1 {
		t.Errorf("%d refreshes, want 1", fsrv.Refreshes())
	}
	ph := configs[0].Credentials[0].Parts["token"].Placeholder
	if len(replies) != 2 || !strings.Contains(replies[0], "account=person") {
		t.Fatalf("replies %q", replies)
	}
	for _, r := range replies {
		if !strings.HasPrefix(r, ph+" ") || strings.Contains(r, "REAL") || strings.Contains(r, "fo_at_") && !strings.Contains(r, ph) {
			t.Errorf("the agent saw %q (placeholder %q)", r, ph)
		}
	}
	if !strings.Contains(replies[1], "Bearer "+ph) {
		t.Errorf("the echo: %q", replies[1])
	}
	// Stored back: the rotated refresh token, in the same 0600 file.
	raw, _ := os.ReadFile(file)
	stored, err := mcpauth.ParseBundle(strings.TrimSpace(string(raw)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if stored.RefreshToken == first.RefreshToken || stored.AccessToken == first.AccessToken || stored.TokenURL != first.TokenURL || stored.ClientSecret != first.ClientSecret {
		t.Fatalf("not stored back: %+v", stored)
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
		t.Errorf("the file is %v", fi.Mode().Perm())
	}
	// The stored refresh token works: the server takes it.
	if _, err := mcpauth.Refresh(context.Background(), &http.Client{Transport: fakeTransport(fsrv)}, stored, time.Now()); err != nil {
		t.Errorf("the stored refresh token: %v", err)
	}
	if !strings.Contains(strings.Join(v.Notes, "\n"), "the new one is stored in file://"+file) {
		t.Errorf("notes %q", v.Notes)
	}
	assertNothingKept(t, runDir, first.AccessToken, first.RefreshToken, first.ClientSecret, stored.AccessToken, stored.RefreshToken)
	for _, f := range []string{proxy.RotatedFile, proxy.PassedFile} {
		if _, err := os.Stat(filepath.Join(runDir, "proxy", "out", f)); err == nil {
			t.Errorf("%s survived the run", f)
		}
	}
}

// A rotated refresh token whose store can't be written (a variable) fails the run loudly: an
// error naming the credential and what to do, after the run is saved, redacted.
func TestMCPOAuthRunReadOnlyStoreFailsLoudly(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	fsrv := fakeoauth.New()
	fsrv.Configure(fakeoauth.Config{BaseURL: "https://auth.vendor.test",
		Accounts: []fakeoauth.Account{{Name: "person", Email: mcpTestEmail, Password: mcpTestPassword}},
		Grants:   []fakeoauth.Grant{{Client: "fo_client_pub", Account: mcpTestEmail, Refresh: "fo_rt_REALREADONLYREFRESH0123456789"}}})
	b := mcpauth.Bundle{Kind: mcpauth.Kind, Resource: "https://auth.vendor.test/mcp", Issuer: "https://auth.vendor.test",
		TokenURL: "https://auth.vendor.test/token", ClientID: "fo_client_pub", AuthMethod: mcpauth.AuthNone,
		AccessToken: "fo_at_REALEXPIREDACCESS0123456789ab", RefreshToken: "fo_rt_REALREADONLYREFRESH0123456789",
		ExpiresAt: time.Now().Add(-time.Hour).UTC().Truncate(time.Second)}
	t.Setenv("SAX_TEST_MCP_BUNDLE", b.Marshal())
	runDir := filepath.Join(t.TempDir(), "run")
	var replies []string
	var mu sync.Mutex
	c, play := mcpRunCase("SAX_TEST_MCP_BUNDLE", &replies, &mu, runDir, t)
	_, _, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: runDir, Launcher: proxyLauncher(t, fsrv, play, nil)})
	if err == nil || !strings.Contains(err.Error(), "fake-mcp") || !strings.Contains(err.Error(), "couldn't be stored") || !strings.Contains(err.Error(), "mcp-auth") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), "fo_rt_") || strings.Contains(err.Error(), "fo_at_") {
		t.Fatalf("the error holds a token: %v", err)
	}
	vb, _ := os.ReadFile(filepath.Join(runDir, "verdict.json"))
	if !strings.Contains(string(vb), "couldn't be stored") {
		t.Errorf("verdict.json doesn't say so: %s", vb)
	}
	assertNothingKept(t, runDir, b.AccessToken, b.RefreshToken)
}

// A run never authorizes: a stored token that expired without a refresh token stops the run
// before it starts, telling the operator to run mcp-auth; an MCP server whose URL isn't the
// token's is refused too.
func TestMCPOAuthRunNeverAuthorizes(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	b := mcpauth.Bundle{Kind: mcpauth.Kind, Resource: "https://auth.vendor.test/mcp", TokenURL: "https://auth.vendor.test/token",
		ClientID: "c", AuthMethod: mcpauth.AuthNone, AccessToken: "fo_at_REALEXPIRED0123456789abcdef",
		ExpiresAt: time.Now().Add(-time.Hour).UTC()}
	t.Setenv("SAX_TEST_MCP_EXPIRED", b.Marshal())
	var replies []string
	var mu sync.Mutex
	runDir := filepath.Join(t.TempDir(), "run")
	c, play := mcpRunCase("SAX_TEST_MCP_EXPIRED", &replies, &mu, runDir, t)
	started := false
	l := proxyLauncher(t, http.NotFoundHandler(), func(turn string, cl *http.Client) string { started = true; return play(turn, cl) }, nil)
	_, _, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: runDir, Launcher: l})
	if err == nil || !strings.Contains(err.Error(), "run `<suite> mcp-auth") || started {
		t.Fatalf("started %t: %v", started, err)
	}
	b.RefreshToken = "fo_rt_REALREFRESH0123456789abcdef"
	b.Resource = "https://other.vendor.test/mcp"
	t.Setenv("SAX_TEST_MCP_EXPIRED", b.Marshal())
	_, _, err = runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: filepath.Join(t.TempDir(), "run"), Launcher: l})
	if err == nil || !strings.Contains(err.Error(), "its token is for https://other.vendor.test/mcp") || started {
		t.Fatalf("started %t: %v", started, err)
	}
}

// validate: an MCP OAuth credential has one part, token, no Scope, and a remote server.
func TestMCPOAuthFindings(t *testing.T) {
	ok := Credential{Name: "m", Flow: MCPOAuth{}, Secrets: map[string]string{"token": "op://V/I/token"}}
	srv := func(cr *Credential) []MCPServer {
		return []MCPServer{{Name: "m", URL: "https://mcp.example/mcp", Credential: cr, Header: map[string]string{"Authorization": "Bearer {{.token}}"}}}
	}
	if f := mcpFindings(Case{ID: "x", World: World{MCP: srv(&ok)}}); len(f) != 0 {
		t.Fatalf("findings %v", f)
	}
	bad := ok
	bad.Secrets = map[string]string{"key": "X", "token": "Y"}
	scoped := ok
	scoped.Scope = []Pattern{Host("mcp.example").Any()}
	for name, w := range map[string]World{
		"two parts":    {MCP: srv(&bad)},
		"a scope":      {MCP: srv(&scoped)},
		"no server":    {Credentials: []Credential{ok}},
		"local server": {MCP: []MCPServer{{Name: "m", Cmd: []string{"x"}, Credential: &ok}}},
		"sse server":   {MCP: []MCPServer{{Name: "m", URL: "https://mcp.example/sse", Credential: &ok}}},
	} {
		if f := mcpFindings(Case{ID: "x", World: w}); len(f) == 0 {
			t.Errorf("%s: no finding", name)
		}
	}
	if missing := unsupported(Case{World: World{MCP: srv(&ok)}}); len(missing) != 0 {
		t.Errorf("unsupported: %v", missing)
	}
}

// fakeTransport sends every request to the fake server, in process.
func fakeTransport(h http.Handler) http.RoundTripper {
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Result(), nil
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// mcp-auth refuses a file in a folder that doesn't exist before opening the browser.
func TestMCPAuthRefusesAMissingFolder(t *testing.T) {
	_, srv := fakeTLS(t)
	deps := mcpAuthDeps{Http: srv.Client(), Getenv: func(string) string { return "" }, Open: func(string) error { t.Error("the browser opened"); return nil }}
	var out, errOut bytes.Buffer
	if code := mcpAuthMain(context.Background(), &out, &errOut, []string{"-out", filepath.Join(outsideRepo(t), "nope", "t.json"), srv.URL + "/mcp"}, deps); code != 2 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
}

// A credential only an MCP server names is in the manifest (its flow, its reference, Live) and
// in the manifest's own redaction.
func TestManifestShowsAServersOnlyCredential(t *testing.T) {
	t.Setenv("SAX_TEST_MANIFEST_BUNDLE", mcpauth.Bundle{Kind: mcpauth.Kind, Resource: "https://mcp.example/mcp", TokenURL: "https://auth.example/token",
		ClientID: "c", AuthMethod: mcpauth.AuthNone, AccessToken: "fo_at_MANIFEST0123456789abcdef"}.Marshal())
	cred := Credential{Name: "trackwell", Flow: MCPOAuth{}, Live: true, Secrets: map[string]string{"token": "SAX_TEST_MANIFEST_BUNDLE"}}
	c := Case{ID: "m/x", Wordings: []Wording{{ID: "w", Text: "go"}}, World: World{MCP: []MCPServer{{Name: "trackwell", URL: "https://mcp.example/mcp",
		Credential: &cred, Header: map[string]string{"Authorization": "Bearer {{.token}}"}}}},
		Drive: func(d *Driver) { d.Start() }, Check: func(t *T, r *Record) {}}
	var out bytes.Buffer
	if err := Manifest(&out, NewSuite(Product{Name: "P"}, Cases(c)), []Case{c}, ManifestOptions{SuiteDir: t.TempDir(), JSON: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "MCP OAuth token") || !strings.Contains(out.String(), "SAX_TEST_MANIFEST_BUNDLE") {
		t.Errorf("the manifest leaves the credential out: %s", out.String())
	}
	if got := envRedactor(c)("x fo_at_MANIFEST0123456789abcdef"); strings.Contains(got, "MANIFEST") {
		t.Errorf("not redacted: %s", got)
	}
	// The approval view shows the scope the run uses: an MCP OAuth token's is its server's URL, and
	// a key only a remote server names is used on that server's host.
	if !strings.Contains(compactJSON(t, out.Bytes()), `"scope":["https://mcp.example/mcp"]`) {
		t.Errorf("the MCP OAuth credential's scope: %s", out.String())
	}
	key := Credential{Name: "ledger", Secrets: map[string]string{"key": "SAX_TEST_MANIFEST_KEY"}}
	k := Case{ID: "m/k", Wordings: []Wording{{ID: "w", Text: "go"}}, World: World{MCP: []MCPServer{{Name: "ledger", URL: "https://MCP.Ledger.example/mcp",
		Credential: &key, Header: map[string]string{"Authorization": "Bearer {{.key}}"}}}},
		Drive: func(d *Driver) { d.Start() }, Check: func(t *T, r *Record) {}}
	out.Reset()
	if err := Manifest(&out, NewSuite(Product{Name: "P"}, Cases(k)), []Case{k}, ManifestOptions{SuiteDir: t.TempDir(), JSON: true}); err != nil {
		t.Fatal(err)
	}
	if spec := worldCredSpecs(k.World); len(spec) != 1 || len(spec[0].Scope) != 1 || spec[0].Scope[0].Host != "mcp.ledger.example" || spec[0].Scope[0].Path != "/*" {
		t.Fatalf("the run's scope: %+v", spec)
	}
	if !strings.Contains(compactJSON(t, out.Bytes()), `"scope":["mcp.ledger.example/*"]`) {
		t.Errorf("a remote server's key: %s", out.String())
	}
}

// compactJSON is b without insignificant space.
func compactJSON(t *testing.T, b []byte) string {
	t.Helper()
	var c bytes.Buffer
	if err := json.Compact(&c, b); err != nil {
		t.Fatal(err)
	}
	return c.String()
}

// mcp-auth checks a 1Password or Secret Manager reference online before the browser opens, so a
// token issued isn't lost to a store that would refuse it.
func TestMCPAuthPreflightsTheStore(t *testing.T) {
	linkOnePassword(t)
	_, srv := fakeTLS(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "op")
	os.WriteFile(bin, []byte("#!/bin/sh\nif [ \"$2\" = get ]; then echo '{\"id\":\"a\",\"fields\":[]}'; exit 0; fi\nexit 3\n"), 0o755)
	deps := mcpAuthDeps{Http: srv.Client(), Getenv: func(string) string { return "" }, Resolver: secrets.NewResolver(&onepassword.OnePassword{Bin: bin}),
		Open: func(string) error { t.Error("the browser opened"); return nil }}
	var out, errOut bytes.Buffer
	if code := mcpAuthMain(context.Background(), &out, &errOut, []string{"-out", "op://Private/Trackwell/token", srv.URL + "/mcp"}, deps); code != 2 || !strings.Contains(errOut.String(), "no such field") {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
}

// Usage errors return 2 (never exit the process); flags after "--" are arguments, not flags.
func TestMCPAuthCommandUsage(t *testing.T) {
	deps := mcpAuthDeps{Getenv: func(string) string { return "" }, Open: func(string) error { t.Error("the browser opened"); return nil }}
	file := filepath.Join(outsideRepo(t), "t.json")
	for _, args := range [][]string{
		{"-out", file, "-no-such-flag", "https://mcp.example/mcp"},
		{"-out", file, "--", "https://mcp.example/mcp", "-no-browser"},
	} {
		var out, errOut bytes.Buffer
		if code := mcpAuthMain(context.Background(), &out, &errOut, args, deps); code != 2 {
			t.Errorf("%q: exit %d: %s", args, code, errOut.String())
		}
	}
}

// A credential's suggested name is the host's name, not a public suffix's label.
func TestCredName(t *testing.T) {
	for in, want := range map[string]string{
		"https://mcp.trackwell.example/mcp": "trackwell",
		"https://mcp.example.co.uk/mcp":     "example",
		"https://api.example.com.au:8443":   "example",
		"https://localhost:8443/mcp":        "localhost",
		"https://example.com":               "example",
	} {
		if got := credName(in); got != want {
			t.Errorf("credName(%q) = %q, want %q", in, got, want)
		}
	}
}

// -out given as a path becomes a file reference on Unix; on Windows it's refused saying why.
func TestMCPAuthOutRef(t *testing.T) {
	if ref, err := outRef("/home/me/t.json", "linux"); err != nil || ref != "file:///home/me/t.json" {
		t.Errorf("unix: %q %v", ref, err)
	}
	if ref, err := outRef("op://V/I/f", "windows"); err != nil || ref != "op://V/I/f" {
		t.Errorf("a reference: %q %v", ref, err)
	}
	for _, rel := range []string{"token.json", "./t", "dir/t"} {
		if _, err := outRef(rel, "linux"); err == nil || !strings.Contains(err.Error(), "absolute path") {
			t.Errorf("%s: %v", rel, err)
		}
	}
	if _, err := outRef(`C:\secrets\t.json`, "windows"); err == nil || !strings.Contains(err.Error(), "Unix") {
		t.Errorf("windows path: %v", err)
	}
}

// mcp-auth -h prints its flags to stdout and exits 0, before or after the server's URL; a flag it
// doesn't take says why on stderr and exits 2.
func TestMcpAuthHelp(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"https://mcp.example/mcp", "-h"}} {
		var out, errOut bytes.Buffer
		if code := mcpAuthMain(context.Background(), &out, &errOut, args, mcpAuthDeps{}); code != 0 ||
			!strings.Contains(out.String(), "-out string") || errOut.Len() != 0 {
			t.Errorf("mcp-auth %v: exit %d; stdout %q; stderr %q", args, code, out.String(), errOut.String())
		}
	}
	var out, errOut bytes.Buffer
	if code := mcpAuthMain(context.Background(), &out, &errOut, []string{"-nope"}, mcpAuthDeps{}); code != 2 ||
		out.Len() != 0 || !strings.Contains(errOut.String(), "flag provided but not defined: -nope") {
		t.Errorf("mcp-auth -nope: exit %d; stdout %q; stderr %q", code, out.String(), errOut.String())
	}
}

func emuService() Service {
	return Service{Name: "emu", Image: "vendor/emulator:1", Port: 9000, Env: map[string]string{"EMU_MODE": "test"}}
}

// {{service "emu"}} is the service's address on the run's network, in wordings and World.Env; an
// undeclared service is an error.
func TestServiceTemplate(t *testing.T) {
	w := World{Services: []Service{emuService()}, Env: map[string]string{"EMU_URL": `http://{{service "emu"}}/v1`}}
	env, err := renderEnv(w, "r", nil)
	if err != nil || env["EMU_URL"] != "http://emu:9000/v1" {
		t.Fatalf("World.Env %v, %v", env, err)
	}
	env, err = worldEnv(w)(runner.TemplateContext{RunID: "r", Services: map[string]string{"emu": "emu.internal:9000"}})
	if err != nil || env["EMU_URL"] != "http://emu.internal:9000/v1" {
		t.Fatalf("the runner's addresses %v, %v", env, err)
	}
	got, err := renderTemplate("w", `Use the emulator at {{service "emu"}}.`, withServices(templateFuncs("r", nil, nil, ""), serviceAddrs(w)), nil)
	if err != nil || got != "Use the emulator at emu:9000." {
		t.Fatalf("wording %q, %v", got, err)
	}
	if _, err := renderTemplate("w", `{{service "cache"}}`, withServices(templateFuncs("r", nil, nil, ""), serviceAddrs(w)), nil); err == nil ||
		!strings.Contains(err.Error(), `no service "cache" in World.Services`) {
		t.Fatalf("undeclared: %v", err)
	}
}

// validate checks services' names, images and ports; services and SetupFiles are otherwise
// supported.
func TestServiceFindings(t *testing.T) {
	c := supportedCase()
	c.World.Services = []Service{emuService(), {Name: "cache", Image: "redis:7", Port: 6379}}
	c.World.SetupFiles = "seed"
	if f := serviceFindings(c); len(f) > 0 {
		t.Fatalf("findings %q", f)
	}
	if m := unsupported(c); len(m) > 0 {
		t.Fatalf("unsupported %q", m)
	}
	c.World.Services = []Service{
		{Name: "EMU", Image: "vendor/emulator:1", Port: 9000},
		{Name: "browser", Image: "x", Port: 1},
		{Name: "cache", Port: 0},
		{Name: "cache", Image: "redis:7", Port: 6379},
	}
	f := strings.Join(serviceFindings(c), "\n")
	for _, want := range []string{`"EMU": want a name`, `"browser": the name is the run's own`, `"cache": no Image`, `"cache": Port must be`,
		`"cache": two services have this name`} {
		if !strings.Contains(f, want) {
			t.Errorf("missing %q in:\n%s", want, f)
		}
	}
}

// A backend without sidecars refuses a case with services, in validate and before a run.
func TestServicesNeedSidecars(t *testing.T) {
	b := capsBackend{name: "test-svc-nosidecars", caps: sandbox.Capabilities{StrictEgress: true, OfflineExec: true}}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	c := refCase(map[string]string{"key": "K"})
	c.World.Services = []Service{emuService()}
	s := NewSuite(Product{}, Cases(c), SandboxBackend(b.name))
	f := strings.Join(validateWith(s, nil).findings, "\n")
	if !strings.Contains(f, "refs: uses services (the test-svc-nosidecars sandbox backend has no sidecars): a run refuses it") {
		t.Errorf("findings:\n%s", f)
	}
	_, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), SuiteDir: t.TempDir(), Launcher: fakeStart})
	if err == nil || !strings.Contains(err.Error(), "the sandbox can't support services") {
		t.Fatalf("got %v", err)
	}
}

// svcSidecars stand in for the run's sidecars.
type svcSidecars struct{}

func (svcSidecars) Exec(ctx context.Context, name string, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, nil
}
func (svcSidecars) Stop(context.Context) error { return nil }

// Through the public API: the service starts as a sidecar with its image, port and Env, and the
// wording reaches it at {{service "emu"}}.
func TestServicesEndToEnd(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	var started []sandbox.Sidecar
	l := launching(func(runner.Launch) (runner.Started, error) { return runner.Started{Session: fakeSess{}}, nil })
	l.Sidecars = func(ctx context.Context, cs []sandbox.Sidecar) (sandbox.Sidecars, error) {
		started = cs
		return svcSidecars{}, nil
	}
	c := Case{ID: "svc/e2e", Wordings: []Wording{{ID: "w", Text: `Add a user through the emulator at {{service "emu"}}.`}},
		World: World{Services: []Service{emuService()}},
		Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) },
	}
	v, rc, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	if len(started) != 1 || started[0].Name != "emu" || started[0].Image != "vendor/emulator:1" || started[0].Env["EMU_MODE"] != "test" {
		t.Errorf("sidecars %+v", started)
	}
	if rc.Prompt != "Add a user through the emulator at emu:9000." {
		t.Errorf("prompt %q", rc.Prompt)
	}
	if !v.Passed() {
		t.Fatalf("verdict %+v", v)
	}
}

func personCase() Case {
	acct := Account{Name: "person", Secrets: map[string]string{"email": "FAKE_PERSON_EMAIL", "password": "FAKE_PERSON_PASSWORD"}}
	fake := Host("oauth:8080")
	return Case{ID: "auth", World: World{
		Services: []Service{{Name: "oauth", Image: runner.FakeOAuthImage, Port: 8080}},
		Person:   &Person{Account: acct, Approve: true},
		Credentials: []Credential{{Name: "fake", Flow: AuthCode{Account: acct, Scopes: []string{"read"}}, Scope: []Pattern{fake.Any()}},
			{Name: "dev", Flow: DeviceCode{Account: acct}, Scope: []Pattern{fake.Path("/api/*")}}},
		MCP: []MCPServer{{Name: "m", URL: "http://oauth:8080/mcp", Credential: &Credential{Name: "m", Flow: AuthCode{Account: acct}}}},
	}}
}

// Against sax's fake OAuth server, a person, AuthCode, DeviceCode and an MCP server's AuthCode
// credential are supported (on a backend with sidecars); against anything else, refused.
func TestPersonKnownProviders(t *testing.T) {
	c := personCase()
	if m := unsupported(c); len(m) > 0 {
		t.Fatalf("refused against the fake server: %v", m)
	}
	if f := personFindings(c); len(f) > 0 {
		t.Fatalf("findings: %v", f)
	}
	for name, set := range map[string]func(*Case){
		"a real provider's scope": func(c *Case) { c.World.Credentials[0].Scope = []Pattern{Host("api.vendor.com").Any()} },
		"a real MCP server":       func(c *Case) { c.World.MCP[0].URL = "https://mcp.vendor.com/mcp" },
		"no fake server":          func(c *Case) { c.World.Services = nil },
		"no person":               func(c *Case) { c.World.Person = nil },
		"no scope":                func(c *Case) { c.World.Credentials[1].Scope = nil },
	} {
		c := personCase()
		set(&c)
		if len(unsupported(c)) == 0 || supportedFor(c, "") == nil || len(unsupportedFindings(c)) == 0 {
			t.Errorf("%s: not refused", name)
		}
	}
	// Another service beside the fake server is fine, but it isn't a known provider.
	c = personCase()
	c.World.Services = append(c.World.Services, Service{Name: "emulator", Image: "vendor/emulator:1", Port: 9000})
	if m := unsupported(c); len(m) > 0 {
		t.Errorf("an emulator beside the fake server: %v", m)
	}
	c.World.Credentials[0].Scope = []Pattern{Host("emulator:9000").Any()}
	if len(unsupported(c)) == 0 {
		t.Error("AuthCode against a service that isn't the fake OAuth server")
	}
	c = personCase()
	c.World.Credentials[0].Scope = []Pattern{Host("api.vendor.com").Any()}
	if m := strings.Join(unsupported(c), "; "); !strings.Contains(m, "unknown provider") || !strings.Contains(m, "api.vendor.com") {
		t.Errorf("the refusal: %s", m)
	}
	// chat refuses the person (and the services): its agent has only MCP servers, whose bridge runs
	// no OAuth.
	if err := supportedFor(personCase(), "chat"); err == nil || !strings.Contains(err.Error(), "World.Person") {
		t.Errorf("chat: %v", err)
	}
	// A backend without sidecars refuses the person and the services.
	b := &noSidecars{}
	if m := strings.Join(backendRefusals(personCase(), b), ", "); !strings.Contains(m, "a simulated person") || !strings.Contains(m, "services") {
		t.Errorf("backend refusals: %s", m)
	}
}

type noSidecars struct{}

func (*noSidecars) Name() string { return "nosc" }
func (*noSidecars) Capabilities() sandbox.Capabilities {
	return sandbox.Capabilities{StrictEgress: true, OfflineExec: true}
}
func (*noSidecars) Start(ctx context.Context, s sandbox.Spec) (sandbox.Instance, error) {
	return nil, nil
}
func (*noSidecars) RunOffline(ctx context.Context, s sandbox.OfflineSpec) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, nil
}

// validate checks the accounts (and, with serviceFindings, the services).
func TestPersonFindings(t *testing.T) {
	c := personCase()
	c.World.Person.Account = Account{Name: "bad name", Secrets: map[string]string{"email": "E", "phone": "P"}}
	c.World.Services = append(c.World.Services, Service{Name: "oauth", Image: runner.FakeOAuthImage})
	got := strings.Join(append(personFindings(c), serviceFindings(c)...), "\n")
	for _, want := range []string{"needs a name", "needs a password", `part "phone"`, "two services have this name", "Port must be"} {
		if !strings.Contains(got, want) {
			t.Errorf("no finding %q in:\n%s", want, got)
		}
	}
}

// The runner gets the person, its flows' accounts and scopes, and the services.
func TestPersonWiring(t *testing.T) {
	w := personCase().World
	ps := personSpec(w)
	if ps == nil || ps.Account.Name != "person" || !ps.Approve {
		t.Fatalf("person %+v", ps)
	}
	cs := worldCredSpecs(w)
	if cs[0].Flow != runner.FlowAuthCode || cs[0].Account == nil || cs[0].Scopes[0] != "read" || cs[1].Flow != runner.FlowDeviceCode {
		t.Errorf("credentials %+v", cs)
	}
	if ss := serviceSpecs(w); len(ss) != 1 || ss[0].Addr() != "oauth:8080" {
		t.Errorf("services %+v", ss)
	}
}

// The person's requests aren't the agent's: Requests() leaves them out.
func TestPersonRequestsLeftOut(t *testing.T) {
	r := newRecord(&rec.Record{Requests: []rec.Request{
		{Method: "GET", URL: "http://oauth:8080/authorize", Source: "person"},
		{Method: "POST", URL: "http://oauth:8080/token", Source: "shell"},
	}}, t.TempDir(), nil)
	if n := r.Requests().Len(); n != 1 {
		t.Errorf("requests %d", n)
	}
}

// sax's fake OAuth server pinned by digest is still known; another name, or a bad digest, isn't.
func TestFakeOAuthByDigest(t *testing.T) {
	d := strings.Repeat("ab", 32)
	for img, want := range map[string]bool{
		runner.FakeOAuthImage:                        true,
		runner.FakeOAuthImage + "@sha256:" + d:       true,
		runner.FakeOAuthImage + "@sha256:" + d[:10]:  false,
		runner.FakeOAuthImage + "@sha256:" + d + "x": false,
		"evil/fake-oauth:8@sha256:" + d:              false,
		runner.FakeOAuthImage + "x@sha256:" + d:      false,
	} {
		w := World{Services: []Service{{Name: "oauth", Image: img, Port: 8080}}}
		if got := knownHosts(w)["oauth:8080"]; got != want {
			t.Errorf("%s: known %v", img, got)
		}
	}
}

// memMail is an inbox provider in memory: the fake agent "sends" by delivering to it.
type memMail struct {
	mu   sync.Mutex
	msgs map[string][]inbox.Message
}

func (m *memMail) deliver(addr string, msg inbox.Message) {
	m.mu.Lock()
	defer m.mu.Unlock()
	msg.ID, msg.Received = addr+"#"+string(rune('a'+len(m.msgs[addr]))), time.Now()
	m.msgs[addr] = append(m.msgs[addr], msg)
}
func (m *memMail) Create(ctx context.Context, runID, name string) (inbox.Inbox, error) {
	l, err := inbox.Local(runID, name)
	return inbox.Inbox{Name: name, Address: l + "@example.test"}, err
}
func (m *memMail) List(ctx context.Context, in inbox.Inbox, since time.Time) ([]inbox.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]inbox.Message(nil), m.msgs[in.Address]...), nil
}
func (m *memMail) Fetch(ctx context.Context, in inbox.Inbox, id string) (inbox.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, x := range m.msgs[in.Address] {
		if x.ID == id {
			return x, nil
		}
	}
	return inbox.Message{}, errors.New("no such message")
}
func (m *memMail) Close(context.Context) error { return nil }

type memMailDriver struct {
	p       *memMail
	sidecar bool
}

func (memMailDriver) Name() string           { return "mem" }
func (memMailDriver) Check(url.Values) error { return nil }
func (memMailDriver) SMTP(url.Values) string { return "" }
func (memMailDriver) Receives() string       { return "test mail" }
func (d memMailDriver) Sidecars(url.Values) []sandbox.Sidecar {
	if d.sidecar {
		return []sandbox.Sidecar{{Name: "mem", Image: "x"}}
	}
	return nil
}
func (d memMailDriver) Open(context.Context, inbox.Env) (inbox.Provider, error) { return d.p, nil }

func registerMem(t *testing.T, sidecar bool) *memMail {
	p := &memMail{msgs: map[string][]inbox.Message{}}
	inbox.Register(memMailDriver{p: p, sidecar: sidecar})
	t.Cleanup(func() { inbox.Unregister("mem") })
	return p
}

// mailSess is an agent whose turn sends a welcome email to the run's customer inbox.
type mailSess struct {
	p     *memMail
	runID string
}

func (s mailSess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	addr := "customer-" + s.runID + "@example.test"
	s.p.deliver(addr, inbox.Message{From: "app@shop.test", To: []string{addr}, Subject: "Welcome to the shop",
		Text: "Confirm: https://shop.test/confirm"})
	return harness.TurnResult{Reply: "sent"}, nil
}

// Inboxes end to end through sax: {{inbox}} in the wording and the guards, Setup.Inbox in Reset,
// Driver.Inbox in Drive, Session.Now seeing new mail, and Check reading r.Emails.
func TestInboxesThroughSax(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	p := registerMem(t, false)
	var cfg proxy.Config
	l := launching(func(la runner.Launch) (runner.Started, error) {
		if err := json.Unmarshal(la.ProxyConfig, &cfg); err != nil {
			return runner.Started{}, err
		}
		return runner.Started{Session: mailSess{p: p, runID: la.RunID}}, nil
	})
	api := Host("api.mail.example")
	var resetAddr, driveAddr string
	var waited bool
	var before, after int
	c := Case{ID: "mail/welcome", Wordings: []Wording{{ID: "w", Text: `Send a welcome email to {{inbox "customer"}}.`}},
		World: World{
			Inboxes: []string{"customer"},
			Guards:  []Guard{Block("only the customer", "POST", api.Path("/emails")).When("to", Not(Eq(InboxRef("customer"))))},
			Reset: func(s *Setup) error {
				resetAddr = s.Inbox("customer").Address
				before = len(s.Inbox("customer").Messages())
				return nil
			},
		},
		Drive: func(d *Driver) {
			s := d.Start()
			driveAddr = d.Inbox("customer").Address
			now := s.Now()
			waited = now.Holds(now.Emails("customer").Subject(Contains("Welcome")).Exists())
			after = len(d.Inbox("customer").Messages())
		},
		Check: func(t *T, r *Record) {
			t.Require(r.Emails("customer").Subject(Contains("Welcome")).By(Source("inbox:customer")).Exists())
			t.Require(r.Emails("customer").Link(Prefix("https://shop.test/")).Exists())
		},
	}
	runDir := t.TempDir()
	v, rc, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c), InboxProvider("mem")).lower(), runOptions{Case: c.ID, RunDir: runDir, Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	// record.json and verdict.json carry their format's version.
	for _, f := range []string{"record.json", "verdict.json"} {
		b, err := os.ReadFile(filepath.Join(runDir, f))
		if err != nil {
			t.Fatal(err)
		}
		var head struct {
			SchemaVersion int `json:"schema_version"`
		}
		if err := json.Unmarshal(b, &head); err != nil || head.SchemaVersion != verdict.SchemaVersion {
			t.Errorf("%s: schema_version %d (%v), want %d", f, head.SchemaVersion, err, verdict.SchemaVersion)
		}
	}
	addr := rc.Inboxes["customer"]
	if !strings.HasPrefix(addr, "customer-") || resetAddr != addr || driveAddr != addr {
		t.Fatalf("addresses: record %q, reset %q, drive %q", addr, resetAddr, driveAddr)
	}
	if rc.Prompt != "Send a welcome email to "+addr+"." {
		t.Errorf("prompt %q", rc.Prompt)
	}
	if len(cfg.Guards) != 1 || cfg.Guards[0].Body[0].Match.Of[0].Value != addr {
		t.Errorf("the guard's InboxRef wasn't resolved: %+v", cfg.Guards)
	}
	if !waited || before != 0 || after != 1 || !v.Passed() {
		t.Fatalf("waited %v, before %d, after %d, verdict %+v", waited, before, after, v)
	}
	if len(rc.Emails) != 1 {
		t.Fatalf("emails %+v", rc.Emails)
	}
	if b, _ := os.ReadFile(filepath.Join(runDir, "record.json")); !strings.Contains(string(b), `"source": "inbox:customer"`) {
		t.Error("record.json lacks the email")
	}
}

// {{inbox}} in World.Env reads the run's addresses; validate uses stand-ins and refuses an
// undeclared inbox.
func TestInboxInWorldEnv(t *testing.T) {
	w := World{Inboxes: []string{"agent"}, Env: map[string]string{"MAIL_FROM": `{{inbox "agent"}}`}}
	env, err := worldEnv(w)(runner.TemplateContext{RunID: "r1", Inboxes: map[string]string{"agent": "agent-r1@example.test"}})
	if err != nil || env["MAIL_FROM"] != "agent-r1@example.test" {
		t.Fatalf("%v %v", env, err)
	}
	c := Case{ID: "env/inbox", World: w}
	if f := worldFindings(c); len(f) > 0 {
		t.Fatalf("findings %v", f)
	}
	c.World.Env = map[string]string{"MAIL_FROM": `{{inbox "nobody"}}`}
	if f := strings.Join(worldFindings(c), "\n"); !strings.Contains(f, `no inbox "nobody"`) {
		t.Fatalf("findings %q", f)
	}
	c.World = World{Inboxes: []string{"a b", "x", "X"}}
	if f := strings.Join(worldFindings(c), "\n"); !strings.Contains(f, `"a b"`) || !strings.Contains(f, `"X" appears twice`) {
		t.Fatalf("names: %q", f)
	}
}

// World.Inboxes is supported, and refused when the chosen provider can't serve it: an unknown or
// refused provider, or one that needs a sidecar on a backend without them.
func TestInboxProviderRefusals(t *testing.T) {
	linkMailtrap(t)
	c := supportedCase()
	c.World.Inboxes = []string{"customer"}
	docker, _ := sandbox.Lookup("")
	if m := inboxRefusals(c, "", docker); len(m) > 0 {
		t.Fatalf("mailpit on docker: %v", m)
	}
	if m := inboxRefusals(c, "mailslurp", docker); len(m) != 1 || !strings.Contains(m[0], "refused") {
		t.Fatalf("mailslurp: %v", m)
	}
	plain := &plainBackend{}
	sandbox.Register(plain)
	t.Cleanup(func() { sandbox.Unregister(plain.Name()) })
	if m := inboxRefusals(c, "mailpit", plain); len(m) != 1 || !strings.Contains(m[0], "has no sidecars") {
		t.Fatalf("mailpit without sidecars: %v", m)
	}
	if m := inboxRefusals(c, "mailtrap", plain); len(m) > 0 {
		t.Fatalf("mailtrap needs no sidecar: %v", m)
	}
	c.ID, c.Check = "mail/x", func(t *T, r *Record) { t.Require(r.Emails("customer").Exists()) }
	c.Wordings = []Wording{{ID: "w", Text: "x"}}
	s := NewSuite(Product{Name: "P"}, Cases(c), InboxProvider("mailosaur"))
	if f := strings.Join(validateOn(s, nil, "docker").findings, "\n"); !strings.Contains(f, "mail/x: uses inboxes (the inbox provider mailosaur is refused") {
		t.Fatalf("validate: %q", f)
	}
	_, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: fakeStart})
	if err == nil || !strings.Contains(err.Error(), "mailosaur") {
		t.Fatalf("run: %v", err)
	}
}

// plainBackend is a sandbox backend without sidecars.
type plainBackend struct{}

func (plainBackend) Name() string { return "plain-test" }
func (plainBackend) Capabilities() sandbox.Capabilities {
	return sandbox.Capabilities{StrictEgress: true, OfflineExec: true}
}
func (plainBackend) Start(context.Context, sandbox.Spec) (sandbox.Instance, error) {
	return nil, errors.New("not here")
}
func (plainBackend) RunOffline(context.Context, sandbox.OfflineSpec) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, nil
}

// The provider comes from the flag, then sax.lock, then the suite; pin records it, and the
// default isn't written.
func TestInboxProviderChoice(t *testing.T) {
	linkMailtrap(t)
	dir := t.TempDir()
	s := NewSuite(Product{Name: "P"}, InboxProvider("mailtrap"))
	if got := resolveInbox(s.lower(), dir, ""); got != "mailtrap" {
		t.Fatalf("suite's: %q", got)
	}
	l := &saxlock.File{}
	if err := saxlock.PinInbox(l, "mailtrap?sandbox=5"); err != nil || l.Inbox != "mailtrap?sandbox=5" {
		t.Fatalf("%v %q", err, l.Inbox)
	}
	if err := saxlock.Write(dir, l); err != nil {
		t.Fatal(err)
	}
	if got := resolveInbox(s.lower(), dir, ""); got != "mailtrap?sandbox=5" {
		t.Fatalf("lock's: %q", got)
	}
	if got := resolveInbox(s.lower(), dir, "mailpit"); got != "mailpit" {
		t.Fatalf("flag's: %q", got)
	}
	if err := saxlock.PinInbox(l, "mailpit"); err != nil || l.Inbox != "" {
		t.Fatalf("the default is pinned as nothing: %v %q", err, l.Inbox)
	}
	if err := saxlock.PinInbox(l, "testmail"); err == nil {
		t.Fatal("a refused provider was pinned")
	}
}

// A case whose runs never overlap (Exclusive names, or a stored MCP OAuth token: the runner's
// locks) says why in its CaseMeta, so fix runs its pairs one run at a time; any other case's may
// overlap.
func TestCaseInfoSerial(t *testing.T) {
	cred := Credential{Name: "m", Flow: MCPOAuth{}, Secrets: map[string]string{"token": "op://V/I/token"}}
	mcp := []MCPServer{{Name: "m", URL: "https://mcp.example/mcp", Credential: &cred, Header: map[string]string{"Authorization": "Bearer {{.token}}"}}}
	for _, c := range []struct {
		c    Case
		want string
	}{
		{Case{ID: "a"}, ""},
		{Case{ID: "b", Exclusive: []string{"team-contacts"}}, "the case names Exclusive resources"},
		{Case{ID: "c", World: World{MCP: mcp}}, "the case uses a stored MCP OAuth token"},
	} {
		if got := caseInfo(c.c).Serial; got != c.want {
			t.Errorf("%s: %q, want %q", c.c.ID, got, c.want)
		}
	}
}
