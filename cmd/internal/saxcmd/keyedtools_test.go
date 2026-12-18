package saxcmd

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

// toolsPage is a tools/list result holding tools, naming next when it isn't "".
func toolsPage(next string, tools ...string) []byte {
	n := ""
	if next != "" {
		n = `,"nextCursor":"` + next + `"`
	}
	return []byte(`{"tools":[` + strings.Join(tools, ",") + `]` + n + `}`)
}

// writeKeyedRun writes a keyed task run's folder holding reqs and sax's own tools/list l.
func writeKeyedRun(t *testing.T, dir, n string, reqs []rec.Request, l *rec.ToolsList) {
	t.Helper()
	run := filepath.Join(dir, modeKeyed, "use_extract-invoice", "claude-code", n)
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	pk, _ := json.Marshal(Pack{Mode: modeKeyed})
	if err := writeJSON(filepath.Join(run, "record.json"), rec.Record{Case: "use/extract-invoice", Harness: rec.Harness{Name: "claude-code"}, Requests: reqs, ToolsList: l}); err != nil {
		t.Fatal(err)
	}
	writeJSON(filepath.Join(run, "verdict.json"), map[string]any{"schema_version": 4, "assertions": []any{}, "metrics": []any{map[string]any{"name": packMetric, "value": string(pk)}}})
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
// the pages sax listed itself in a keyed run (record.json's tools_list): each row and each check's
// detail say where the list came from and name the record; the first page listed again settles
// the order; mcp-resulttype stays the probe's.
func TestKeyedToolList(t *testing.T) {
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "probe.json"), signInProbe()); err != nil {
		t.Fatal(err)
	}
	writeKeyedRun(t, dir, "0", []rec.Request{{Method: "GET", URL: "https://docs.acme.example/", Status: 200}},
		&rec.ToolsList{URL: keyedMCP, Pages: [][]byte{toolsPage("p2", goodTool), toolsPage("", badTool)}, Relisted: toolsPage("p2", goodTool)})
	for _, args := range [][]string{{"-keyed"}, nil} { // -report on a keyed folder reads it either way
		rep := keyedToolsReport(t, dir, args...)
		for _, id := range []string{checkcatalog.MCPToolSchema, checkcatalog.MCPToolMetadata, checkcatalog.MCPToolList,
			checkcatalog.MCPToolCatchAll, checkcatalog.MCPToolInjection} {
			fs := findings(rep, id)
			if len(fs) != 1 || !strings.HasPrefix(fs[0].Text, keyedSource) {
				t.Fatalf("%v %s: rows %+v", args, id, fs)
			}
			if ev := strings.Join(fs[0].Evidence, " "); ev != "keyed/use_extract-invoice/claude-code/0/record.json#tools_list" {
				t.Errorf("%v %s: evidence %q", args, id, ev)
			}
			if r := checkOf(t, rep, id); r.Result == resNotTested || !strings.Contains(r.Detail, "keyed run") {
				t.Errorf("%v %s: %+v", args, id, r)
			}
		}
		if r := checkOf(t, rep, checkcatalog.MCPToolSchema); r.Result != resFail || !strings.Contains(r.Detail, "upload") {
			t.Errorf("mcp-tool-schema: %+v", r)
		}
		if r := checkOf(t, rep, checkcatalog.MCPToolList); !strings.Contains(r.Detail, "2 tools on 2 pages") || !strings.Contains(r.Detail, "same order") {
			t.Errorf("mcp-tool-list: %+v", r)
		}
		if fs := findings(rep, checkcatalog.MCPResultType); len(fs) != 1 || strings.HasPrefix(fs[0].Text, keyedSource) || fs[0].Status != stPass {
			t.Errorf("mcp-resulttype stays the probe's: %+v", fs)
		}
		if fs := findings(rep, checkcatalog.ListingKeyless); len(fs) != 1 || strings.HasPrefix(fs[0].Text, keyedSource) {
			t.Errorf("listing_keyless stays the probe's: %+v", fs)
		}
	}
	// A pass says where its list came from too.
	writeKeyedRun(t, dir, "0", nil, &rec.ToolsList{URL: keyedMCP, Pages: [][]byte{toolsPage("", goodTool)}, Relisted: toolsPage("", goodTool)})
	rep := keyedToolsReport(t, dir, "-keyed")
	if r := checkOf(t, rep, checkcatalog.MCPToolSchema); r.Result != resPass || !strings.HasPrefix(r.Detail, keyedSource) {
		t.Errorf("a keyed pass: %+v", r)
	}
}

// With no list of sax's the checks stay Not tested, as without -keyed, with why; and a probe that
// listed the tools itself is never replaced by a keyed list.
func TestKeyedToolListAbsent(t *testing.T) {
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "probe.json"), signInProbe()); err != nil {
		t.Fatal(err)
	}
	writeKeyedRun(t, dir, "0", []rec.Request{{Method: "GET", URL: "https://docs.acme.example/", Status: 200}}, nil)
	rep := keyedToolsReport(t, dir, "-keyed")
	if r := checkOf(t, rep, checkcatalog.MCPToolSchema); r.Result != resNotTested || !strings.Contains(r.Reason, "no keyed run listed the tools") {
		t.Errorf("no keyed list: %+v", r)
	}
	if fs := findings(rep, checkcatalog.MCPToolSchema); len(fs) != 0 {
		t.Errorf("rows without a list: %+v", fs)
	}
	writeKeyedRun(t, dir, "0", nil, &rec.ToolsList{URL: keyedMCP, Partial: "initialize: JSON-RPC error -32001"})
	rep = keyedToolsReport(t, dir, "-keyed")
	if r := checkOf(t, rep, checkcatalog.MCPToolSchema); r.Result != resNotTested || !strings.Contains(r.Reason, "read no page (initialize: JSON-RPC error -32001)") {
		t.Errorf("a list with no page: %+v", r)
	}
	writeKeyedRun(t, dir, "0", nil, &rec.ToolsList{URL: "https://mcp.other.example/mcp", Pages: [][]byte{toolsPage("", goodTool)}})
	rep = keyedToolsReport(t, dir, "-keyed")
	if r := checkOf(t, rep, checkcatalog.MCPToolSchema); r.Result != resNotTested {
		t.Errorf("another server's list was read: %+v", r)
	}

	listed := signInProbe()
	listed.Results[2].Summary = "agents can list the tools without signing in: 1 tools"
	listed.Results = append(listed.Results, probe.Result{ID: checkcatalog.MCPToolSchema, Stage: "Connect", Status: probe.Pass, Hard: true, Summary: "the probe's"})
	if err := writeJSON(filepath.Join(dir, "probe.json"), listed); err != nil {
		t.Fatal(err)
	}
	writeKeyedRun(t, dir, "0", nil, &rec.ToolsList{URL: keyedMCP, Pages: [][]byte{toolsPage("", badTool)}})
	rep = keyedToolsReport(t, dir, "-keyed")
	if r := checkOf(t, rep, checkcatalog.MCPToolSchema); r.Result != resPass || r.Detail != "" {
		t.Errorf("the probe's own list replaced: %+v", r)
	}
}

// A whole list in a later run wins over a partial one in an earlier; a partial list says why, and
// a failed relist leaves the order unsettled.
func TestKeyedToolListPick(t *testing.T) {
	partial := &rec.ToolsList{URL: keyedMCP, Pages: [][]byte{toolsPage("a", goodTool)}, Partial: "tools/list: no answer within 20s"}
	whole := &rec.ToolsList{URL: keyedMCP, Pages: [][]byte{toolsPage("", goodTool)}, RelistFailed: "tools/list: no answer within 20s"}
	l, _ := keyedPick([]keyedList{{dir: "keyed/t/h/1", list: whole}, {dir: "keyed/t/h/0", list: partial}}, keyedMCP)
	if l.list != whole {
		t.Errorf("picked %+v", l)
	}
	if l, _ = keyedPick([]keyedList{{dir: "keyed/t/h/0", list: partial}}, keyedMCP); l.list != partial {
		t.Errorf("the partial list alone: %+v", l)
	}
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "probe.json"), signInProbe()); err != nil {
		t.Fatal(err)
	}
	writeKeyedRun(t, dir, "0", nil, partial)
	rep := keyedToolsReport(t, dir, "-keyed")
	if r := checkOf(t, rep, checkcatalog.MCPToolList); !strings.Contains(r.Detail, "list truncated: tools/list: no answer within 20s") {
		t.Errorf("partial: %+v", r)
	}
	writeKeyedRun(t, dir, "0", nil, whole)
	rep = keyedToolsReport(t, dir, "-keyed")
	if r := checkOf(t, rep, checkcatalog.MCPToolList); !strings.Contains(r.Detail, "order not settled") {
		t.Errorf("a failed relist: %+v", r)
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
	writeKeyedRun(t, dir, "0", []rec.Request{listReq("1", "", 200, `{"jsonrpc":"2.0","id":1,"result":{"resultType":"complete","tools":[`+goodTool+`]}}`)}, nil)
	rep := keyedToolsReport(t, dir, "-keyed")
	r := checkOf(t, rep, checkcatalog.MCPToolSchema)
	if r.Result != resNotTested || !strings.Contains(r.Reason, "no keyed run listed the tools") {
		t.Fatalf("the agent's own listing read as sax's: %+v", r)
	}
}
