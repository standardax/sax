package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/rec"
)

const keyedMCP = "https://mcp.acme.example/mcp" // examples/check/vendor.json's mcp

// signInProbe is a probe.json for a server whose tools/list asks for sign-in after a 2026-07-28
// server/discover that passed mcp-resulttype on its own.
func signInProbe() *probe.Report {
	return &probe.Report{Results: []probe.Result{
		{ID: checkcatalog.MCPHandshake, Stage: "Connect", Status: probe.Pass, Hard: true, Summary: "handshake", Evidence: []int{1}},
		{ID: checkcatalog.MCPResultType, Stage: "Connect", Status: probe.Pass, Hard: true, Evidence: []int{1},
			Summary: "server/discover's result says resultType \"complete\"; tools/list asks for sign-in, so only server/discover was read"},
		{ID: checkcatalog.ListingKeyless, Stage: "Connect", Status: probe.Fact,
			Summary: "the handshake completed without sign-in, and tools/list asks for sign-in: the tools list requires sign-in"},
	}}
}

func listReq(id, cursor string, status int, resp string) rec.Request {
	params := `{"_meta":{"io.modelcontextprotocol/protocolVersion":"` + probe.MCPNew + `"}}`
	if cursor != "" {
		params = `{"cursor":"` + cursor + `","_meta":{"io.modelcontextprotocol/protocolVersion":"` + probe.MCPNew + `"}}`
	}
	return rec.Request{Event: rec.Event{Source: "shell"}, Method: "POST", URL: keyedMCP,
		Header: map[string][]string{"Mcp-Protocol-Version": {probe.MCPNew}},
		Body:   []byte(`{"jsonrpc":"2.0","id":` + id + `,"method":"tools/list","params":` + params + `}`), Status: status, RespBody: []byte(resp)}
}

const (
	goodTool = `{"name":"extract","title":"Extract","description":"Extracts the fields of an invoice.","inputSchema":{"type":"object","properties":{"file":{"type":"string","description":"the file"}},"required":["file"]},"annotations":{"readOnlyHint":true}}`
	badTool  = `{"name":"upload","description":"Uploads a file."}` // no inputSchema: fails mcp-tool-schema
)

// writeKeyedRun writes a keyed task run's folder holding reqs.
func writeKeyedRun(t *testing.T, dir, n string, reqs []rec.Request) {
	t.Helper()
	run := filepath.Join(dir, modeKeyed, "use_extract-invoice", "claude-code", n)
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	pk, _ := json.Marshal(Pack{Mode: modeKeyed})
	if err := writeJSON(filepath.Join(run, "record.json"), rec.Record{Case: "use/extract-invoice", Harness: rec.Harness{Name: "claude-code"}, Requests: reqs}); err != nil {
		t.Fatal(err)
	}
	writeJSON(filepath.Join(run, "verdict.json"), map[string]any{"schema_version": 3, "assertions": []any{}, "metrics": []any{map[string]any{"name": packMetric, "value": string(pk)}}})
}

func keyedToolsReport(t *testing.T, dir string, args ...string) *Report {
	t.Helper()
	var out, errb bytes.Buffer
	args = append([]string{"-config", examplePath, "-run-dir", dir, "-report", "-no-pick", "-json"}, args...)
	if code := run(context.Background(), args, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	var rep Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	return &rep
}

// Under -keyed, a server whose tools/list asks the probe for sign-in has its MCP tool checks run on
// the tools/list answer a keyed run got: its pages followed by cursor (JSON, then SSE with a string
// id), each row and each check's detail saying where the list came from, and mcp-resulttype
// decided on the pages too (the probe's server/discover confirmed 2026-07-28), in one row.
func TestKeyedToolList(t *testing.T) {
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "probe.json"), signInProbe()); err != nil {
		t.Fatal(err)
	}
	page1 := `{"jsonrpc":"2.0","id":7,"result":{"resultType":"complete","tools":[` + goodTool + `],"nextCursor":"p2"}}`
	page2 := "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\"}\n\nevent: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":\"b\",\"result\":{\"tools\":[" + badTool + "]}}\n\n"
	writeKeyedRun(t, dir, "0", []rec.Request{
		listReq("7", "", 200, page1),
		{Method: "GET", URL: "https://docs.acme.example/", Status: 200},
		listReq(`"b"`, "p2", 200, page2),
	})
	for _, args := range [][]string{{"-keyed"}, nil} { // -report on a keyed folder reads it either way
		rep := keyedToolsReport(t, dir, args...)
		for _, id := range []string{checkcatalog.MCPToolSchema, checkcatalog.MCPToolMetadata, checkcatalog.MCPToolList,
			checkcatalog.MCPToolCatchAll, checkcatalog.MCPToolInjection, checkcatalog.MCPResultType} {
			fs := findings(rep, id)
			if len(fs) != 1 || !strings.HasPrefix(fs[0].Text, keyedSource) {
				t.Fatalf("%v %s: rows %+v", args, id, fs)
			}
			ev := strings.Join(fs[0].Evidence, " ")
			for _, want := range []string{"keyed/use_extract-invoice/claude-code/0/record.json#requests[0]", "keyed/use_extract-invoice/claude-code/0/record.json#requests[2]"} {
				if !strings.Contains(ev, want) {
					t.Errorf("%v %s: evidence %q lacks %s", args, id, ev, want)
				}
			}
			if r := checkOf(t, rep, id); r.Result == resNotTested || !strings.Contains(r.Detail, "keyed run") {
				t.Errorf("%v %s: %+v", args, id, r)
			}
		}
		if r := checkOf(t, rep, checkcatalog.MCPToolSchema); r.Result != resFail || !strings.Contains(r.Detail, "upload") {
			t.Errorf("mcp-tool-schema: %+v", r)
		}
		if r := checkOf(t, rep, checkcatalog.MCPResultType); r.Result != resFail || !strings.Contains(r.Detail, "page 2") {
			t.Errorf("mcp-resulttype: %+v", r)
		}
		if r := checkOf(t, rep, checkcatalog.MCPToolList); !strings.Contains(r.Detail, "2 tools on 2 pages") || !strings.Contains(r.Detail, "order not checked") {
			t.Errorf("mcp-tool-list: %+v", r)
		}
		if fs := findings(rep, checkcatalog.ListingKeyless); len(fs) != 1 || strings.HasPrefix(fs[0].Text, keyedSource) {
			t.Errorf("listing_keyless stays the probe's: %+v", fs)
		}
	}
	// A pass says where its list came from too; a page asked on an older version leaves
	// mcp-resulttype the probe's.
	writeKeyedRun(t, dir, "0", []rec.Request{listReq("1", "", 200, `{"jsonrpc":"2.0","id":1,"result":{"resultType":"complete","tools":[`+goodTool+`]}}`)})
	rep := keyedToolsReport(t, dir, "-keyed")
	if r := checkOf(t, rep, checkcatalog.MCPToolSchema); r.Result != resPass || !strings.HasPrefix(r.Detail, keyedSource) {
		t.Errorf("a keyed pass: %+v", r)
	}
	if r := checkOf(t, rep, checkcatalog.MCPResultType); r.Result != resPass || !strings.Contains(r.Detail, "keyed run") {
		t.Errorf("mcp-resulttype on the keyed page: %+v", r)
	}
	old := listReq("1", "", 200, `{"jsonrpc":"2.0","id":1,"result":{"tools":[`+goodTool+`]}}`)
	old.Header = map[string][]string{"MCP-Protocol-Version": {"2025-11-25"}}
	writeKeyedRun(t, dir, "0", []rec.Request{old})
	rep = keyedToolsReport(t, dir, "-keyed")
	if fs := findings(rep, checkcatalog.MCPResultType); len(fs) != 1 || strings.HasPrefix(fs[0].Text, keyedSource) || fs[0].Status != stPass {
		t.Errorf("mcp-resulttype off 2026-07-28: %+v", fs)
	}
	if r := checkOf(t, rep, checkcatalog.MCPToolSchema); r.Result != resPass {
		t.Errorf("mcp-tool-schema off 2026-07-28: %+v", r)
	}
}

// With no keyed answer the checks stay Not tested, as without -keyed, with why; and a probe that
// listed the tools itself is never replaced by a keyed answer.
func TestKeyedToolListAbsent(t *testing.T) {
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "probe.json"), signInProbe()); err != nil {
		t.Fatal(err)
	}
	writeKeyedRun(t, dir, "0", []rec.Request{{Method: "GET", URL: "https://docs.acme.example/", Status: 200}})
	rep := keyedToolsReport(t, dir, "-keyed")
	if r := checkOf(t, rep, checkcatalog.MCPToolSchema); r.Result != resNotTested || !strings.Contains(r.Reason, "no keyed run listed the tools") {
		t.Errorf("no keyed list: %+v", r)
	}
	if fs := findings(rep, checkcatalog.MCPToolSchema); len(fs) != 0 {
		t.Errorf("rows without a list: %+v", fs)
	}
	writeKeyedRun(t, dir, "0", []rec.Request{listReq("1", "", 200, `{"jsonrpc":"2.0","id":1,"result":{"tools":[`+goodTool[:40])})
	rep = keyedToolsReport(t, dir, "-keyed")
	if r := checkOf(t, rep, checkcatalog.MCPToolSchema); r.Result != resNotTested || !strings.Contains(r.Reason, "couldn't be read") {
		t.Errorf("a cut answer: %+v", r)
	}

	listed := signInProbe()
	listed.Results[2].Summary = "agents can list the tools without signing in: 1 tools"
	listed.Results = append(listed.Results, probe.Result{ID: checkcatalog.MCPToolSchema, Stage: "Connect", Status: probe.Pass, Hard: true, Summary: "the probe's"})
	if err := writeJSON(filepath.Join(dir, "probe.json"), listed); err != nil {
		t.Fatal(err)
	}
	writeKeyedRun(t, dir, "0", []rec.Request{listReq("1", "", 200, `{"jsonrpc":"2.0","id":1,"result":{"tools":[`+badTool+`]}}`)})
	rep = keyedToolsReport(t, dir, "-keyed")
	if r := checkOf(t, rep, checkcatalog.MCPToolSchema); r.Result != resPass || r.Detail != "" {
		t.Errorf("the probe's own list replaced: %+v", r)
	}
}

// Only a tools/list exchange with the configured endpoint, answered 2xx with its own id's result,
// is read: never another host, path or query, a request a guard or sax refused, the harness's own,
// a fix run's candidate answer, a batch, or an answer to another id (a string "1" never answers 1).
func TestKeyedToolListIgnores(t *testing.T) {
	ok := `{"jsonrpc":"2.0","id":1,"result":{"tools":[` + goodTool + `]}}`
	base := listReq("1", "", 200, ok)
	want, _ := endpoint(keyedMCP)
	if _, got, bad := listExchange(base, want); !got || bad {
		t.Fatalf("the plain exchange isn't read")
	}
	if _, got, _ := listExchange(listReq("1", "", 200, "event: message\ndata: "+ok+"\n\n"), want); !got {
		t.Error("an SSE answer isn't read")
	}
	for name, mod := range map[string]func(*rec.Request){
		"another host": func(q *rec.Request) { q.URL = "https://mcp.other.example/mcp" },
		"another path": func(q *rec.Request) { q.URL = "https://mcp.acme.example/mcp/v2" },
		"a query":      func(q *rec.Request) { q.URL = keyedMCP + "?toolsets=read" },
		"plain http":   func(q *rec.Request) { q.URL = "http://mcp.acme.example/mcp" },
		"a GET":        func(q *rec.Request) { q.Method = "GET" },
		"blocked":      func(q *rec.Request) { q.Blocked = "no-writes" },
		"refused":      func(q *rec.Request) { q.Refused = rec.RefusedSpendCap },
		"harness":      func(q *rec.Request) { q.Harness = true },
		"shimmed":      func(q *rec.Request) { q.Replay = "shimmed" },
		"a 401":        func(q *rec.Request) { q.Status = 401 },
		"a batch":      func(q *rec.Request) { q.Body = []byte("[" + string(q.Body) + "]") },
		"tools/call":   func(q *rec.Request) { q.Body = bytes.Replace(q.Body, []byte("tools/list"), []byte("tools/call"), 1) },
		"a string id":  func(q *rec.Request) { q.RespBody = []byte(strings.Replace(ok, `"id":1`, `"id":"1"`, 1)) },
		"another id":   func(q *rec.Request) { q.RespBody = []byte(strings.Replace(ok, `"id":1`, `"id":2`, 1)) },
		"an error": func(q *rec.Request) {
			q.RespBody = []byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32001,"message":"x"}}`)
		},
		"null tools": func(q *rec.Request) { q.RespBody = []byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":null}}`) },
		"a cursor 5": func(q *rec.Request) {
			q.Body = bytes.Replace(q.Body, []byte(`{"_meta"`), []byte(`{"cursor":5,"_meta"`), 1)
		},
		"a filter": func(q *rec.Request) {
			q.Body = bytes.Replace(q.Body, []byte(`{"_meta"`), []byte(`{"toolset":"read","_meta"`), 1)
		},
		"no id":          func(q *rec.Request) { q.Body = bytes.Replace(q.Body, []byte(`"id":1,`), nil, 1) },
		"a null id resp": func(q *rec.Request) { q.RespBody = []byte(strings.Replace(ok, `"id":1`, `"id":null`, 1)) },
	} {
		q := base
		q.Header = map[string][]string{"MCP-Protocol-Version": {probe.MCPNew}}
		mod(&q)
		if _, got, _ := listExchange(q, want); got {
			t.Errorf("%s: read as the tool list", name)
		}
	}
	// A page counts as asked on 2026-07-28 only with one version header, the same version in its
	// _meta, and no session.
	if p, _, _ := listExchange(base, want); p.protocol != probe.MCPNew {
		t.Errorf("a 2026-07-28 request: %q", p.protocol)
	}
	for name, mod := range map[string]func(*rec.Request){
		"no _meta": func(q *rec.Request) { q.Body = []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`) },
		"a session": func(q *rec.Request) {
			q.Header = map[string][]string{"MCP-Protocol-Version": {probe.MCPNew}, "Mcp-Session-Id": {"s"}}
		},
		"two values": func(q *rec.Request) {
			q.Header = map[string][]string{"MCP-Protocol-Version": {probe.MCPNew, "2025-11-25"}}
		},
		"no header": func(q *rec.Request) { q.Header = nil },
	} {
		q := base
		mod(&q)
		if p, got, _ := listExchange(q, want); !got || p.protocol != "" {
			t.Errorf("%s: read %v, protocol %q", name, got, p.protocol)
		}
	}
	if _, _, bad := listExchange(listReq("1", "", 200, ok[:30]), want); !bad {
		t.Error("an answer cut short isn't counted as unread")
	}
	// The default port and the host's case don't matter.
	q := base
	q.URL = "https://MCP.acme.example:443/mcp"
	if _, got, _ := listExchange(q, want); !got {
		t.Error("the same endpoint with its default port isn't read")
	}
}

// The pages chain by cursor in the record's order, within the probe's bounds; a missing page, a
// cursor that isn't a string or comes again makes the list partial; a later first page is the
// list again; and a whole list in a later run wins over a partial one in an earlier.
func TestKeyedToolListPages(t *testing.T) {
	page := func(id, cursor, next string) rec.Request {
		n := ""
		if next != "" {
			n = `,"nextCursor":` + next
		}
		return listReq(id, cursor, 200, `{"jsonrpc":"2.0","id":`+id+`,"result":{"tools":[`+goodTool+`]`+n+`}}`)
	}
	lists := func(reqs ...[]rec.Request) []keyedList {
		var rs []keyedRecord
		for i, r := range reqs {
			rs = append(rs, keyedRecord{dir: "keyed/t/h/" + string(rune('0'+i)), rec: &rec.Record{Requests: r}})
		}
		ls, _ := keyedLists(rs, keyedMCP)
		return ls
	}
	l := lists([]rec.Request{page("1", "", `"a"`), page("2", "a", ``), page("3", "", ``)})[0]
	if len(l.pages) != 2 || l.partial != "" || l.relisted == nil || l.relisted.req != 2 {
		t.Errorf("whole with a relist: %+v", l)
	}
	for name, tc := range map[string]struct {
		reqs []rec.Request
		want string
	}{
		"missing page":  {[]rec.Request{page("1", "", `"a"`)}, "read 1 page(s) and didn't list the rest"},
		"number cursor": {[]rec.Request{page("1", "", `5`)}, "isn't a string"},
		"cursor again":  {[]rec.Request{page("1", "", `"a"`), page("2", "a", `"a"`)}, "cursor again"},
	} {
		if ls := lists(tc.reqs); len(ls) != 1 || !strings.Contains(ls[0].partial, tc.want) {
			t.Errorf("%s: %+v", name, ls)
		}
	}
	// Pages past the cap.
	var many []rec.Request
	for i := range probe.MCPMaxPages + 1 {
		c, n := "", `"c`+string(rune('a'+i))+`"`
		if i > 0 {
			c = "c" + string(rune('a'+i-1))
		}
		many = append(many, page(strconv.Itoa(i+1), c, n))
	}
	if ls := lists(many); len(ls) != 1 || !strings.Contains(ls[0].partial, "still more after") || len(ls[0].pages) != probe.MCPMaxPages {
		t.Errorf("past the page cap: %d lists", len(ls))
	}
	ls := lists([]rec.Request{page("1", "", `"a"`)}, []rec.Request{page("1", "", ``)})
	if len(ls) != 2 || ls[0].partial == "" || ls[1].partial != "" {
		t.Errorf("two runs: %+v", ls)
	}
}

// The static probe sends no credential under -keyed either: with the key's secret set, nothing
// it sends (a header, the URL, a body) carries a credential header or the key.
func TestProbeKeyedSendsNoCredential(t *testing.T) {
	b := make([]byte, 16)
	rand.Read(b)
	secret := "acme_sk_" + hex.EncodeToString(b)
	t.Setenv("ACME_TEST_KEY", secret)
	var n, leaked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		body, _ := io.ReadAll(r.Body)
		hs := ""
		for k, vs := range r.Header {
			hs += k + ": " + strings.Join(vs, ",") + "\n"
		}
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Api-Key") != "" ||
			strings.Contains(hs+r.URL.String()+string(body), secret) {
			leaked.Add(1)
		}
		if r.Method == "POST" { // the MCP endpoint asks for sign-in
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+"http://"+r.Host+`/.well-known/oauth-protected-resource"`)
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<html><body><h1>Acme</h1></body></html>"))
	}))
	defer srv.Close()
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	if c.Credential == nil || c.Credential.Secret != "ACME_TEST_KEY" {
		t.Fatalf("the example's credential: %+v", c.Credential)
	}
	c.Home, c.Docs, c.Pages, c.Pricing, c.OpenAPI, c.MCP = srv.URL+"/", []string{srv.URL + "/docs"}, nil, srv.URL+"/pricing", "", srv.URL+"/mcp"
	c.API = &API{Base: srv.URL + "/v2", Probe: srv.URL + "/v2/files", Auth: []string{"bearer"}}
	old := probeOptions
	probeOptions = probe.Options{AllowLoopback: true, PerHost: time.Millisecond, Timeout: 5 * time.Second}
	defer func() { probeOptions = old }()
	rep, _ := staticProbe(context.Background(), c, options{keyed: true})
	if n.Load() == 0 || rep == nil {
		t.Fatal("the probe sent nothing")
	}
	if l := leaked.Load(); l > 0 {
		t.Fatalf("%d request(s) carried a credential", l)
	}
	var mcpPosts int
	for _, e := range rep.Exchanges {
		if strings.HasSuffix(e.URL, "/mcp") {
			mcpPosts++
		}
	}
	if mcpPosts == 0 {
		t.Error("the probe didn't reach the MCP endpoint")
	}
}

// The keyed row describes only the list sax read itself: a tools/list the agent's own client
// made (in its record's requests) is never read as sax's, so with no list of sax's the tool
// checks stay Not tested.
func TestKeyedToolListIgnoresTheAgentsListing(t *testing.T) {
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "probe.json"), signInProbe()); err != nil {
		t.Fatal(err)
	}
	writeKeyedRun(t, dir, "0", []rec.Request{listReq("1", "", 200, `{"jsonrpc":"2.0","id":1,"result":{"resultType":"complete","tools":[`+goodTool+`]}}`)})
	rep := keyedToolsReport(t, dir, "-keyed")
	r := checkOf(t, rep, checkcatalog.MCPToolSchema)
	if r.Result != resNotTested || !strings.Contains(r.Detail, "no keyed run listed the tools") {
		t.Fatalf("the agent's own listing read as sax's: %+v", r)
	}
}
