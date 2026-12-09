package sax

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/suite"
)

// relayProxyInstance is the in-process proxy's stand-in sandbox whose Exec runs the relay
// (sandbox.MCPTapPath --remote) as sax-mcp-tap does, through the run's proxy.
type relayProxyInstance struct {
	*proxyInstance
	client *http.Client
}

func (i relayProxyInstance) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if len(argv) > 0 && argv[0] == "/bin/date" { // the in-process proxy's clock is the host's
		now := time.Now()
		return sandbox.ExecResult{Stdout: []byte(fmt.Sprintf("%d.%09d\n", now.Unix(), now.Nanosecond()))}, nil
	}
	if len(argv) < 5 || argv[0] != sandbox.MCPTapPath || argv[3] != "--remote" {
		return i.proxyInstance.Exec(ctx, argv, opt)
	}
	h := map[string]string{}
	for _, a := range argv[5:] {
		k, v, _ := strings.Cut(strings.TrimPrefix(a, "--header="), ": ")
		h[k] = v
	}
	b := &mcp.Bridge{URL: argv[4], Header: h, Client: i.client, Stdin: opt.StdinStream, Stdout: opt.Stdout}
	return sandbox.ExecResult{}, b.Run(ctx)
}

// listToolsSuite has its engine set Spec.ListTools on every run, as sax-check's keyed runs do.
type listToolsEngine struct {
	suite.Engine
	list runner.MCPServerSpec
}

func (e listToolsEngine) RunSpec(ref suite.CaseRef, base runner.Spec, in suite.RunInput) (runner.Spec, runner.Hooks, error) {
	spec, hooks, err := e.Engine.RunSpec(ref, base, in)
	l := e.list
	spec.ListTools = &l
	return spec, hooks, err
}

// sax's own tools/list goes through the run's proxy holding only the placeholder: the MCP server
// gets the real key, swapped in by the proxy where the credential's scope and placement allow;
// the record holds the exchange in the turn "prepare" (never the agent's), and never the real
// key; the agent's own request after it is the first turn's.
func TestListToolsThroughTheProxy(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	const real = "acme_sk_0f1e2d3c4b5a69788796a5b4c3d2e1f0"
	t.Setenv("SAX_TEST_ACME_KEY", real)
	mcpHost := Host("mcp.acme.example")
	cred := Credential{Name: "key", Secrets: map[string]string{"key": "SAX_TEST_ACME_KEY"},
		AgentEnv: map[string]string{"key": "ACME_API_KEY"}, Scope: []Pattern{mcpHost.Any()},
		Placement: map[string][]string{"key": {"header:Authorization"}}}
	var mu sync.Mutex
	var auths []string
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Method+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &m)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Header.Get("Authorization") != "Bearer "+real:
			w.WriteHeader(401)
		case m.Method == "initialize":
			w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"protocolVersion":"2025-11-25","capabilities":{},"serverInfo":{"name":"acme","version":"1"}}}`))
		case m.Method == "tools/list":
			w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"tools":[{"name":"extract","inputSchema":{"type":"object"}}]}}`))
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	})
	var configs []proxy.Config
	play := func(turn string, cl *http.Client) string {
		req, _ := http.NewRequest("GET", "https://mcp.acme.example/agent", nil)
		if resp, err := cl.Do(req); err == nil {
			resp.Body.Close()
		}
		return "done"
	}
	base := proxyLauncher(t, upstream, play, &configs)
	l := &runner.Launcher{Start: func(ctx context.Context, la runner.Launch) (runner.Started, error) {
		st, err := base.Start(ctx, la)
		if err != nil {
			return st, err
		}
		st.Instance = relayProxyInstance{proxyInstance: st.Instance.(*proxyInstance), client: st.Session.(proxySess).client}
		return st, nil
	}}
	c := Case{ID: "use/list", Wordings: []Wording{{ID: "w", Text: "go"}},
		World: World{Credentials: []Credential{cred}},
		Drive: func(d *Driver) { d.Start(Give(cred)) },
		Check: func(t *T, r *Record) {},
	}
	s := NewSuite(Product{Name: "P"}, Cases(c)).lower()
	s.Engine = listToolsEngine{Engine: s.Engine, list: runner.MCPServerSpec{Name: "vendor", URL: "https://mcp.acme.example/mcp",
		Credential: "key", Header: map[string]string{"Authorization": "Bearer {{.key}}"}}}
	_, rc, err := runSuiteCase(context.Background(), s, runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	ph := configs[0].Credentials[0].Parts["key"].Placeholder
	if ph == "" || ph == real {
		t.Fatalf("placeholder %q", ph)
	}
	mu.Lock()
	defer mu.Unlock()
	posts := 0
	for _, a := range auths {
		if strings.HasPrefix(a, "POST ") {
			posts++
			if a != "POST Bearer "+real {
				t.Errorf("the MCP server got %q: the proxy didn't swap the placeholder", a)
			}
		}
	}
	if posts < 4 { // initialize, notifications/initialized, tools/list, tools/list again
		t.Fatalf("the MCP server got %d POSTs: %q", posts, auths)
	}
	var list, agent int
	for _, q := range rc.Requests {
		switch {
		case strings.HasSuffix(q.URL, "/mcp") && strings.Contains(string(q.Body), `"tools/list"`):
			list++
			if q.Source != "prepare" || q.Turn != "prepare" {
				t.Errorf("sax's tools/list is in turn %q, source %q", q.Turn, q.Source)
			}
			if !strings.Contains(string(q.RespBody), `"extract"`) || q.Status != 200 {
				t.Errorf("the recorded answer: %d %s", q.Status, q.RespBody)
			}
		case strings.HasSuffix(q.URL, "/agent"):
			agent++
			if q.Source == "prepare" {
				t.Errorf("the agent's request is attributed to prepare")
			}
		}
	}
	if list != 2 || agent != 1 {
		t.Fatalf("recorded %d tools/list and %d agent requests", list, agent)
	}
	if l := rc.ToolsList; l == nil || len(l.Pages) != 1 || !strings.Contains(string(l.Pages[0]), `"extract"`) || l.Relisted == nil {
		t.Fatalf("tools_list %+v", l)
	}
	b, _ := json.Marshal(rc)
	if strings.Contains(string(b), real) {
		t.Fatal("the record holds the real key")
	}
}
