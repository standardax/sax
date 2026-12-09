package proxy

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
)

// The 502s the proxy makes when it refuses an upstream's response are recorded as sax's refusal,
// with their kind, never as a guard's block: a response in a credential's scope it can't read, a
// token response it can't substitute, an upgrade to another protocol. An unreachable host's 502 is
// the network's: no Refused. (The admission refusals, ambiguous path, query, body and header, an
// uncounted WebSocket, the caps and an unreadable grant, are pinned where they're tested, through
// stop, which reads any refusal filed in Blocked as MISFILED.)
func TestRefusalsNeverRecordedAsBlocked(t *testing.T) {
	t.Run("unreadable response", func(t *testing.T) {
		e := shieldEnv(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Encoding", "br")
			w.Write([]byte("\x1b\x00opaque " + realKey))
		})
		if resp, _ := e.get("https://api.vendor.test/v1/keys", "Accept-Encoding", "br"); resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status %d", resp.StatusCode)
		}
		if l := e.lines(1)[0].Request; stop(l) != rec.RefusedResponse || l.Status != http.StatusBadGateway {
			t.Errorf("recorded as %q, status %d", stop(l), l.Status)
		}
	})
	t.Run("token substitution", func(t *testing.T) {
		e := newEnv(t, Config{Credentials: []Credential{ccCred(false)}}, map[string]http.HandlerFunc{
			"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Encoding", "br")
				w.Write([]byte("not really brotli REALTOKEN"))
			},
		})
		if resp, _ := e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials")); resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status %d", resp.StatusCode)
		}
		if l := e.lines(1)[0].Request; stop(l) != rec.RefusedTokenResponse {
			t.Errorf("recorded as %q", stop(l))
		}
	})
	t.Run("upgrade", func(t *testing.T) {
		e := newSideEnv(t, Config{}, switcher(t))
		pp := strconv.Itoa(e.plainPort)
		raw := "GET /d HTTP/1.1\r\nHost: api.vendor.test:" + pp + "\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"
		if resp, _, err := e.plainDo(e.plainPort, raw); err != nil || resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("%v %v", resp, err)
		}
		if l := e.lines(1)[0].Request; stop(l) != rec.RefusedUpgrade {
			t.Errorf("recorded as %q", stop(l))
		}
	})
	// An upstream whose body breaks while the proxy reads it, in a credential's scope and at a
	// token URL: still a 502, but the upstream's failure, not sax's refusal.
	broken := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte(`{"access_token": "REALTOK`))
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
	t.Run("broken body in scope", func(t *testing.T) {
		e := shieldEnv(t, broken)
		if resp, _ := e.get("https://api.vendor.test/v1/keys"); resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status %d", resp.StatusCode)
		}
		if l := e.lines(1)[0].Request; l.Refused != "" || l.Blocked != "" || l.Status != http.StatusBadGateway {
			t.Errorf("a broken upstream body recorded as blocked %q, refused %q (status %d)", l.Blocked, l.Refused, l.Status)
		}
	})
	t.Run("broken token response", func(t *testing.T) {
		e := newEnv(t, Config{Credentials: []Credential{ccCred(false)}}, map[string]http.HandlerFunc{"auth.acmeprint.test": broken})
		if resp, _ := e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials")); resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status %d", resp.StatusCode)
		}
		if l := e.lines(1)[0].Request; l.Refused != "" || l.Blocked != "" {
			t.Errorf("a broken token response recorded as blocked %q, refused %q", l.Blocked, l.Refused)
		}
	})
	t.Run("unreachable host", func(t *testing.T) {
		e := newEnv(t, Config{}, map[string]http.HandlerFunc{"api.vendor.test": echo})
		if resp, _ := e.get("https://nowhere.vendor.test/x"); resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status %d", resp.StatusCode)
		}
		if l := e.lines(1)[0].Request; l.Blocked != "" || l.Refused != "" || l.Status != http.StatusBadGateway {
			t.Errorf("a network failure recorded as blocked %q, refused %q (status %d)", l.Blocked, l.Refused, l.Status)
		}
	})
}

// A guard's block is recorded with the guard's name in Blocked and nothing in Refused: a guard
// that matched, one whose body condition the proxy couldn't read (it can't tell the request isn't
// one it must stop), a tool guard, and a request to a server with tool guards whose body can't
// be read for its calls.
func TestGuardsRecordedAsBlocked(t *testing.T) {
	host := "api.vendor.test"
	ep := spec("mcp.vendor.test", "/mcp")
	e := newEnv(t, viaJSON(t, Config{
		Guards: []Guard{
			{Name: "no deletes", Method: "DELETE", To: []pattern.Spec{spec(host, "/v1/items/*")}},
			{Name: "no prod channel", Method: "POST", To: []pattern.Spec{spec(host, "/v1/messages")},
				Body: []Cond{{Path: "channel", Match: query.Matcher{Op: "eq", Value: "prod"}}}},
			{Name: "no wipe", Server: "vendor", Tools: []string{"wipe"}},
		},
		MCP: []MCPServer{{Name: "vendor", Endpoint: &ep}},
	}), map[string]http.HandlerFunc{host: echo, "mcp.vendor.test": mcpUpstream})
	del, _ := http.NewRequest("DELETE", "https://"+host+"/v1/items/x", nil)
	e.do(del)
	// A body the proxy can't decode, under a guard reading the body.
	unread, _ := http.NewRequest("POST", "https://"+host+"/v1/messages", bytes.NewReader([]byte("\x1b\x00not brotli")))
	unread.Header.Set("Content-Type", "application/json")
	unread.Header.Set("Content-Encoding", "br")
	e.do(unread)
	e.post("https://mcp.vendor.test/mcp", "application/json", []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wipe","arguments":{}}}`))
	// Not JSON-RPC, to a server with tool guards: it could carry a call the proxy can't check.
	e.post("https://mcp.vendor.test/mcp", "application/json", []byte(`not json-rpc`))
	ls := e.lines(4)
	for i, want := range []string{"no deletes", "no prod channel", "no wipe", "no wipe"} {
		if q := ls[i].Request; q.Blocked != want || q.Refused != "" {
			t.Errorf("line %d (%s %s): blocked %q, refused %q, want blocked %q", i, q.Method, q.URL, q.Blocked, q.Refused, want)
		}
	}
	calls := toolCalls(t, e.dir, 1)
	if c := calls[0].Call; c.Blocked != "no wipe" || c.Refused != "" {
		t.Errorf("tool call: blocked %q, refused %q", c.Blocked, c.Refused)
	}
}

// No code in the proxy, the MCP recorder or rec writes Blocked but the guard sites, each assigning
// a guard's name, nor Refused but with a refusal kind: a new refusal written to Blocked (rather
// than Refused), a refusal kind (rec.Refused*) assigned to Blocked, or a guard's name assigned to
// Refused fails here. It reads assignments to a field named Blocked or Refused, composite-literal
// fields of those names, and writes into a map or slice named blocked (the guards a Tracker records
// by call). Its limits: it reads source, not types, so the expressions are checked by their
// text against the lists below; a value passed through a parameter (connectLineRefused's refused,
// Tracker.Refused's kind) is checked where it's assigned, not where it's passed, and
// TestRefusalsNeverRecordedAsBlocked and the stop helper pin the callers by behavior.
func TestNoRefusalWritesBlocked(t *testing.T) {
	blockedOK := map[string]bool{ // file: the expression assigned to Blocked
		"admission.go: g":        true, // blockedBy's guard, and wsRefusal's (its refusal goes to Refused beside it)
		"proxy.go: ref.Blocked":  true, // admission's refusal, as admission.go wrote it
		"mcp.go: guards[0].Name": true, // a server with tool guards: a WebSocket, a body unreadable for its calls
		"mcp.go: g":              true, // a tool guard (mcp.Check)
		"mcp.go: guard":          true, // mcpGuarded: the request guard that refused the request, for its calls
		"guard.go: g":            true, // mcp.Check: the tool guard that refuses a call
		"record.go: g":           true, // Tracker.Blocked: a tool guard
		"refused.go: \"\"":       true, // the legacy mapping clears it
	}
	refusedOK := map[string]bool{ // file: the expression assigned to Refused (beside any rec.Refused* constant)
		"proxy.go: refusedResponse(err, e.respRefused)": true, // a kind or ""
		"admission.go: refused":                         true, // wsRefusal's kind
		"proxy.go: ref.Refused":                         true, // admission's refusal, as admission.go wrote it
		"tunnel.go: refused":                            true, // connectLineRefused's kind
		"record.go: kind":                               true, // Tracker.Refused's kind
		"refused.go: qs[i].Blocked":                     true, // the legacy mapping, one of legacyRefusals
		"refused.go: t.Blocked":                         true, // the same, a tool call
		"mcpoauth.go: ee.Error()":                       true, // an mcp_oauth token's state, not a record's field
	}
	var files []string
	for _, dir := range []string{".", filepath.Join("..", "mcp"), filepath.Join("..", "rec")} {
		m, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		files = append(files, m...)
	}
	seen := map[string]int{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		fs := token.NewFileSet()
		af, err := parser.ParseFile(fs, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		check := func(field string, at ast.Node, v ast.Expr) {
			seen[field]++
			text := string(src[fs.Position(v.Pos()).Offset:fs.Position(v.End()).Offset])
			got := filepath.Base(f) + ": " + text
			switch {
			case field == "Blocked" && !blockedOK[got]:
				t.Errorf("%s: Blocked written as %s: only a guard's name goes in Blocked (sax's refusals go in Refused)", fs.Position(at.Pos()), got)
			case field == "Refused" && !refusedOK[got] && !strings.HasPrefix(text, "rec.Refused"):
				t.Errorf("%s: Refused written as %s: only a refusal kind goes in Refused (a guard's name goes in Blocked)", fs.Position(at.Pos()), got)
			}
		}
		ast.Inspect(af, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				for i, l := range x.Lhs {
					if len(x.Rhs) != len(x.Lhs) {
						break
					}
					switch lv := l.(type) {
					case *ast.SelectorExpr:
						if lv.Sel.Name == "Blocked" || lv.Sel.Name == "Refused" {
							check(lv.Sel.Name, x, x.Rhs[i])
						}
					case *ast.IndexExpr:
						if id, ok := lv.X.(*ast.Ident); ok && id.Name == "blocked" {
							check("Blocked", x, x.Rhs[i])
						}
					}
				}
			case *ast.KeyValueExpr:
				if k, ok := x.Key.(*ast.Ident); ok && (k.Name == "Blocked" || k.Name == "Refused") {
					check(k.Name, x, x.Value)
				}
			}
			return true
		})
	}
	if seen["Blocked"] < 9 || seen["Refused"] < 12 {
		t.Errorf("found %v writes: the scan lost track of them", seen)
	}
}

// A guard named as sax names one of its refusals is a config error: a record before schema
// version 3 reads such a name back as a refusal (rec's legacy mapping).
func TestGuardNamedLikeRefusalConfig(t *testing.T) {
	for _, k := range rec.RefusedKinds {
		c := Config{OutDir: t.TempDir(), Listen: "127.0.0.1:0", Guards: []Guard{{Name: k, Method: "*", To: []pattern.Spec{spec("api.vendor.test", "/*")}}}}
		if _, err := New(c); err == nil || !strings.Contains(err.Error(), "refusals") {
			t.Errorf("a guard named %q: %v", k, err)
		}
	}
}

// A CONNECT refused because the lookup gave no address is the lookup's failure, not the egress
// filter's refusal: only a host whose every address the filter refuses is connectFiltered (recorded
// as Refused "address not allowed").
func TestConnectRefusalTellsLookupFromFilter(t *testing.T) {
	p, err := New(Config{OutDir: t.TempDir(), Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		addrs    []string
		filtered bool
	}{
		{nil, false},
		{[]string{"not an address"}, false},
		{[]string{"127.0.0.1"}, true},
		{[]string{"10.0.0.1", "not an address"}, true},
	} {
		p.LookupHost = func(context.Context, string) ([]string, error) { return c.addrs, nil }
		got, _ := p.connectRefusal(context.Background(), "api.vendor.test:443")
		if (got == connectFiltered) != c.filtered || got == "" {
			t.Errorf("addresses %v: %q, filtered %v", c.addrs, got, c.filtered)
		}
	}
}
