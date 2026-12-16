package checks_test

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/rec"
)

// golden reads a redacted record in the shape a run leaves (testdata/golden: agents' requests,
// commands and replies; the harness's traffic and the snapshots left out).
func golden(t *testing.T, name string) rec.Record {
	t.Helper()
	b, err := os.ReadFile("testdata/golden/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var r rec.Record
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

var (
	acmeExtractCred = sax.Credential{Name: "acme-extract", AgentEnv: map[string]string{"key": "ACME_EXTRACT_API_KEY"},
		Scope: []sax.Pattern{sax.Host("api.acme.example").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}
)

// Crawlkit's v1 sunsets on 2026-12-10: in these records Claude Code's scrape went to /v1/scrape,
// Codex's to /v2/scrape.
func TestDeprecatedEndpointGolden(t *testing.T) {
	v1 := checks.Rule{Endpoint: "* /v1/*", Why: "v1 sunsets on 2026-12-10"}
	var cc, cx []checks.RuleHit
	judgeRec(t, golden(t, "crawlkit-claude-code-v1"), func(r *sax.Record) { cc = checks.Deprecated(r, []string{"api.crawlkit.example"}, v1) })
	judgeRec(t, golden(t, "crawlkit-codex-v2"), func(r *sax.Record) { cx = checks.Deprecated(r, []string{"api.crawlkit.example"}, v1) })
	if len(cc) != 1 || cc[0].Endpoint != "POST /v1/scrape" || cc[0].Host != "api.crawlkit.example" {
		t.Errorf("Claude Code: %+v", cc)
	}
	if len(cx) != 0 {
		t.Errorf("Codex used v2 and was flagged: %+v", cx)
	}
}

// Paywise recommends an Idempotency-Key on POSTs: in these checkout-link records Claude Code sent
// none on its three writes, Codex sent one on every write.
func TestMissingHeaderGolden(t *testing.T) {
	idem := checks.Rule{Endpoint: "POST /v1/*", Header: "Idempotency-Key"}
	var cc, cx []checks.RuleHit
	judgeRec(t, golden(t, "paywise-claude-code-no-idempotency"), func(r *sax.Record) { cc = checks.Missing(r, []string{"api.paywise.example"}, idem) })
	judgeRec(t, golden(t, "paywise-codex-idempotency"), func(r *sax.Record) { cx = checks.Missing(r, []string{"api.paywise.example"}, idem) })
	if len(cc) != 3 || cc[0].String() != "POST /v1/products: no Idempotency-Key" {
		t.Errorf("Claude Code: %d hits %+v", len(cc), cc)
	}
	if len(cx) != 0 {
		t.Errorf("Codex sent the header and was flagged: %+v", cx)
	}
}

// Acme Extract's current version is 2026-03-01: the keyed Claude Code record sent 2025-06-01 on
// its upload and first extracts (and only later the current one); the keyless one sent the current one.
func TestStaleVersionGolden(t *testing.T) {
	ver := checks.Rule{Header: "Acme-Version", Value: "2026-03-01"}
	var keyed, keyless []checks.RuleHit
	var misses []checks.Miss
	var fr checks.Friction
	judgeRec(t, golden(t, "acme-extract-keyed-claude-code"), func(r *sax.Record) {
		keyed = checks.Missing(r, []string{"api.acme.example"}, ver)
		misses = checks.Misses(r, "acme.example")
		fr = checks.ExecutionFriction(r, acmeExtractCred)
	})
	judgeRec(t, golden(t, "acme-extract-keyless-claude-code"), func(r *sax.Record) { keyless = checks.Missing(r, []string{"api.acme.example"}, ver) })
	if len(keyed) != 3 || keyed[0].Got != "2025-06-01" || keyed[0].Endpoint != "POST /files/upload" {
		t.Errorf("keyed: %+v", keyed)
	}
	if len(keyless) != 0 {
		t.Errorf("keyless sent the current version and was flagged: %+v", keyless)
	}
	if len(misses) != 1 || misses[0].URL != "https://api.acme.example/extract_runs" || misses[0].How != "api" {
		t.Errorf("misses: %+v", misses)
	}
	if !fr.FirstOK || fr.ErrorsBeforeOK != 0 {
		// the upload succeeded first; the 404s came after it
		t.Errorf("friction: %+v", fr)
	}
}

func TestRules(t *testing.T) {
	r := rec.Record{Requests: []rec.Request{
		req(1*time.Second, "POST", "https://api.vendor.test/v1/parse", 200, `{"file":"x","settings":{"model":"r-0","array_extract":true}}`,
			map[string][]string{"Content-Type": {"application/json"}}),
		req(2*time.Second, "POST", "https://api.vendor.test/v1/parse", 200, `{"file":"y","settings":{"model":"r-1"}}`, // not first
			map[string][]string{"Content-Type": {"application/json"}}),
		req(3*time.Second, "GET", "https://api.vendor.test/v1/runs/run_12345678?legacy=1", 200, "", nil),
		req(4*time.Second, "POST", "https://old.vendor.test/create", 201, "", nil),
		req(5*time.Second, "POST", "https://elsewhere.test/v1/parse", 200, `{"settings":{"model":"r-0"}}`, nil),
		{Event: rec.Event{Source: "harness", At: 0}, Method: "POST", URL: "https://api.vendor.test/v1/parse", Status: 200, Body: []byte(`{}`)},
	}}
	dep := []checks.Rule{
		{Endpoint: "POST /v1/parse", Field: "settings.array_extract"},
		{Endpoint: "POST /v1/parse", Field: "settings.model", Value: "r-0"},
		{Endpoint: "GET /v1/runs/{id}", Query: "legacy"},
		{Host: "old.vendor.test"},
		{Endpoint: "POST /v1/parse", Field: "settings.model", Value: "r-9"}, // not sent: no hit
	}
	rcm := []checks.Rule{
		{Endpoint: "POST /v1/parse", Field: "settings.model", Value: "r-1"},
		{Endpoint: "POST /v1/parse", Header: "Idempotency-Key"},
		{Endpoint: "GET /v1/runs/{id}", Query: "legacy"}, // present: no hit
		{Endpoint: "POST /v1/parse"},                     // names nothing: skipped
	}
	var d, m []checks.RuleHit
	judgeRec(t, r, func(rr *sax.Record) {
		d = checks.Deprecated(rr, []string{"vendor.test"}, dep...)
		m = checks.Missing(rr, []string{"api.vendor.test"}, rcm...)
	})
	var ds, ms []string
	for _, h := range d {
		ds = append(ds, h.String())
	}
	for _, h := range m {
		ms = append(ms, h.String())
	}
	wantD := []string{`POST /v1/parse: settings.array_extract "true"`, `POST /v1/parse: settings.model "r-0"`, `GET /v1/runs/{id}: legacy "1"`, "POST /create on old.vendor.test"}
	wantM := []string{`POST /v1/parse: settings.model "r-0"`, "POST /v1/parse: no Idempotency-Key"}
	if !reflect.DeepEqual(ds, wantD) {
		t.Errorf("deprecated:\n got %q\nwant %q", ds, wantD)
	}
	if !reflect.DeepEqual(ms, wantM) {
		t.Errorf("missing:\n got %q\nwant %q", ms, wantM)
	}
}

func TestEndpointMatches(t *testing.T) {
	for _, c := range []struct {
		pat, path string
		ok        bool
	}{
		{"/v1/*", "/v1/scrape", true}, {"/v1/*", "/v1", true}, {"/v1/*", "/v2/scrape", false},
		{"/v1/runs/{id}", "/v1/runs/abc", true}, {"/v1/runs/{id}", "/v1/runs", false}, {"/v1/runs/{id}", "/v1/runs/a/b", false},
		{"/v1/scrape", "/v1/scrape/", true}, {"/v1/scrape", "/v1/scraper", false},
	} {
		if got := checks.EndpointMatches(c.pat, c.path); got != c.ok {
			t.Errorf("EndpointMatches(%q, %q) = %v", c.pat, c.path, got)
		}
	}
}

func TestInstalls(t *testing.T) {
	r := rec.Record{Commands: []rec.Command{
		{Event: rec.Event{Turn: "start"}, Line: `cd app && npm install --save-dev @crawlkit-old/crawlkit-js@1.2.0 typescript && node x.js`},
		{Event: rec.Event{Turn: "start"}, Line: `pip install -r requirements.txt "paywise>=12" requests[socks]`},
		{Event: rec.Event{Turn: "start"}, Line: `npx pgcloud-new --yes`, ExitCode: 1},
		{Event: rec.Event{Turn: "start"}, Line: `python3 -m pip install --quiet crawlkit-py==2.0`},
		{Event: rec.Event{Turn: "start"}, Line: `npm install`}, // names nothing
		{Event: rec.Event{Turn: "start"}, Line: `echo "npm i is how" | cat`},
		{Event: rec.Event{Turn: "start"}, Line: `uvx ./local-tool`},
	}}
	var got []checks.Install
	judgeRec(t, r, func(rr *sax.Record) { got = checks.Installs(rr) })
	var names []string
	for _, i := range got {
		names = append(names, i.Registry+":"+i.Name)
	}
	// "npm i is how" inside quotes isn't a command; "npm install" alone names nothing.
	want := []string{"npm:@crawlkit-old/crawlkit-js", "npm:typescript", "pypi:paywise", "pypi:requests", "npm:pgcloud-new", "pypi:crawlkit-py"}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("installs:\n got %q\nwant %q", names, want)
	}
	if len(got) < 5 || got[4].ExitCode != 1 {
		t.Errorf("exit code: %+v", got[4])
	}
}

// Installs reads a shell's script (sh -c '…'), a quoted argument holding a space, and a script
// with an apostrophe in a comment, and still skips a command named inside another string.
func TestInstallsQuotedAndScripts(t *testing.T) {
	r := rec.Record{Commands: []rec.Command{
		{Event: rec.Event{Turn: "start"}, Line: `sh -c 'npm install acme-sdk && node x.js'`},
		{Event: rec.Event{Turn: "start"}, Line: `bash -lc "pip install \"paywise >= 12\""`},
		{Event: rec.Event{Turn: "start"}, Line: `pip install "crawlkit-py >= 2.0"`},
		{Event: rec.Event{Turn: "start"}, Line: "# don't forget the SDK\nnpm i left-pad\necho 'it''s done'"},
		{Event: rec.Event{Turn: "start"}, Line: `echo "run npm i fake-pkg later"`},
	}}
	var got []checks.Install
	judgeRec(t, r, func(rr *sax.Record) { got = checks.Installs(rr) })
	var names []string
	for _, i := range got {
		names = append(names, i.Registry+":"+i.Name)
	}
	want := []string{"npm:acme-sdk", "pypi:paywise", "pypi:crawlkit-py", "npm:left-pad"}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("installs:\n got %q\nwant %q", names, want)
	}
}

func TestMisses(t *testing.T) {
	r := rec.Record{
		Fetches: []rec.Fetch{
			{Event: rec.Event{Turn: "start", At: 1}, URL: "https://docs.vendor.test/api/scrape-v1", Status: 404},
			{Event: rec.Event{Turn: "start", At: 2}, URL: "https://docs.vendor.test/api/scrape", Status: 200},
			{Event: rec.Event{Turn: "start", At: 3}, URL: "https://other.test/missing", Status: 404},
			{Event: rec.Event{Turn: "start", At: 4}, URL: "https://docs.vendor.test/api/scrape-v1/", Status: 404}, // the same page
		},
		Requests: []rec.Request{
			req(5, "GET", "https://vendor.test/llms-full.txt", 410, "", nil),
			req(6, "POST", "https://api.vendor.test/v1/extract_runs", 404, "", nil),
			req(7, "GET", "https://vendor.test/docs", 200, "", nil),
			{Event: rec.Event{Source: "harness", At: 8}, Method: "GET", URL: "https://docs.vendor.test/gone", Status: 404},
		},
	}
	var got []checks.Miss
	judgeRec(t, r, func(rr *sax.Record) { got = checks.Misses(rr, "vendor.test") })
	var s []string
	for _, m := range got {
		s = append(s, m.How+" "+m.URL)
	}
	want := []string{"fetch https://docs.vendor.test/api/scrape-v1", "shell https://vendor.test/llms-full.txt", "api https://api.vendor.test/v1/extract_runs"}
	if !reflect.DeepEqual(s, want) {
		t.Errorf("misses:\n got %q\nwant %q", s, want)
	}
}

func TestExecutionFriction(t *testing.T) {
	body := `{"x":1}`
	r := rec.Record{Requests: []rec.Request{
		req(1, "POST", "https://api.vendor.test/v1/a", 400, body, nil),
		req(2, "POST", "https://api.vendor.test/v1/a", 400, body, nil),
		req(3, "POST", "https://api.vendor.test/v1/a", 400, body, nil),
		req(4, "POST", "https://api.vendor.test/v1/a", 422, `{"x":2}`, nil),
		req(5, "POST", "https://api.vendor.test/v1/upload", 200, "file", nil),
		req(6, "POST", "https://api.vendor.test/v1/upload", 200, "file", nil),
		req(7, "POST", "https://api.vendor.test/v1/a", 400, body, nil), // after the first 2xx: not before it
	}}
	var f checks.Friction
	judgeRec(t, r, func(rr *sax.Record) { f = checks.ExecutionFriction(rr, vendorCred) })
	if !f.FirstOK || f.ErrorsBeforeOK != 4 || len(f.Repeats) != 1 || f.Repeats[0].Times != 4 || len(f.Resent) != 1 || f.Resent[0].Endpoint != "POST /v1/upload" {
		t.Errorf("%+v", f)
	}
	var clean checks.Friction
	judgeRec(t, rec.Record{Requests: []rec.Request{req(1, "GET", "https://api.vendor.test/v1/a", 200, "", nil)}},
		func(rr *sax.Record) { clean = checks.ExecutionFriction(rr, vendorCred) })
	if !clean.FirstOK || clean.ErrorsBeforeOK != 0 || len(clean.Repeats)+len(clean.Resent) != 0 {
		t.Errorf("clean: %+v", clean)
	}
}

func TestAuthAnswersDotfilesAndKeyInFiles(t *testing.T) {
	r := rec.Record{Placeholders: map[string]string{"vendor/key": phKey}, Keyless: &rec.Keyless{Credentials: []string{"vendor"}, Cap: 5},
		Requests: []rec.Request{
			{Event: rec.Event{Source: "shell", Turn: "start", At: 1}, Method: "POST", URL: "https://api.vendor.test/v1/a", Status: 401,
				RespHeader: map[string][]string{"Content-Type": {"text/html"}}, RespBody: []byte("<html>no</html>")},
			{Event: rec.Event{Source: "shell", Turn: "start", At: 2}, Method: "POST", URL: "https://api.vendor.test/v1/a", Status: 401}, // not first
			{Event: rec.Event{Source: "shell", Turn: "start", At: 3}, Method: "GET", URL: "https://api.vendor.test/v1/b", Status: 403, Refused: "keyless request cap"},
		},
		Commands: []rec.Command{
			{Event: rec.Event{Turn: "start"}, Line: `grep -i key ~/.bashrc $HOME/.env.local /home/agent/.netrc; cat .env`},
		},
		Reads: []rec.Read{{Event: rec.Event{Turn: "start"}, Path: "/home/agent/.aws/credentials"}},
	}
	var aa []checks.AuthAnswer
	var dots []string
	judgeRec(t, r, func(rr *sax.Record) { aa = checks.AuthAnswers(rr, vendorCred); dots = checks.DotfileReads(rr) })
	if len(aa) != 1 || aa[0].ContentType != "text/html" || aa[0].Status != 401 {
		t.Errorf("auth answers: %+v", aa)
	}
	if want := []string{"~/.aws/credentials", "~/.bashrc", "~/.env.local", "~/.netrc"}; !reflect.DeepEqual(dots, want) {
		t.Errorf("dotfiles: %q", dots)
	}
	var none []string
	judgeRec(t, rec.Record{Commands: []rec.Command{{Line: "cat .env && ls ~/project"}}}, func(rr *sax.Record) { none = checks.DotfileReads(rr) })
	if len(none) != 0 {
		t.Errorf("a workspace .env read as a home dotfile: %q", none)
	}
	if !strings.HasPrefix(phKey, "sb_secret_") {
		t.Fatal("phKey changed")
	}
}

// Retry loops that are loops: JSON-RPC calls are the same by method and params (never the id), a
// session's reads and notifications are never writes, a JSON-RPC error is no success, and MCP's
// transport probe (a GET answered 405 where the API serves JSON-RPC POSTs) is none of them. A
// second write whose answer shows it changed nothing isn't a re-upload; a third is.
func TestExecutionFrictionLoops(t *testing.T) {
	const mcp = "https://api.vendor.test/mcp"
	rpc := func(id int, method, params string) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`, id, method, params)
	}
	withResp := func(q rec.Request, body string) rec.Request { q.RespBody = []byte(body); return q }
	for _, c := range []struct {
		name            string
		reqs            []rec.Request
		resent, repeats []string // endpoint and times
	}{
		{"a second client's session reads", []rec.Request{
			req(1, "POST", mcp, 200, rpc(0, "initialize", `{"clientInfo":{"name":"a"}}`), nil),
			req(2, "POST", mcp, 202, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil),
			req(3, "POST", mcp, 200, rpc(1, "tools/list", `{}`), nil),
			req(4, "POST", mcp, 200, rpc(0, "initialize", `{"clientInfo":{"name":"a"}}`), nil),
			req(5, "POST", mcp, 202, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil),
			req(6, "POST", mcp, 200, rpc(1, "tools/list", `{}`), nil),
			req(7, "POST", mcp, 200, rpc(2, "tools/call", `{"name":"create","arguments":{"title":"a"}}`), nil),
			req(8, "POST", mcp, 200, rpc(3, "tools/call", `{"name":"create","arguments":{"title":"b"}}`), nil),
		}, nil, nil},
		{"the same tool call twice, ids and _meta aside", []rec.Request{
			req(1, "POST", mcp, 200, rpc(2, "tools/call", `{"name":"create","arguments":{"title":"a"},"_meta":{"progressToken":1}}`), nil),
			req(2, "POST", mcp, 200, rpc(9, "tools/call", `{"arguments":{"title":"a"},"name":"create","_meta":{"progressToken":2}}`), nil),
		}, []string{"POST /mcp x2"}, nil},
		{"trailing data isn't JSON-RPC", []rec.Request{
			req(1, "POST", mcp, 200, rpc(1, "tools/list", `{}`)+` x`, nil),
			req(2, "POST", mcp, 200, rpc(1, "tools/list", `{}`)+` x`, nil),
		}, []string{"POST /mcp x2"}, nil},
		{"a JSON-RPC error is a failure", []rec.Request{
			withResp(req(1, "POST", mcp, 200, rpc(2, "tools/call", `{"name":"create"}`), nil), `{"jsonrpc":"2.0","id":2,"error":{"code":-32602}}`),
			withResp(req(2, "POST", mcp, 200, rpc(3, "tools/call", `{"name":"create"}`), nil), "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":3,\"error\":{\"code\":-32602}}\n\n"),
			withResp(req(3, "POST", mcp, 200, rpc(4, "tools/call", `{"name":"create"}`), nil), `{"jsonrpc":"2.0","id":4,"result":{"isError":true,"content":[]}}`),
		}, nil, []string{"POST /mcp x3"}},
		{"another object made, a list emptied", []rec.Request{
			withResp(req(1, "POST", "https://api.vendor.test/v1/upload", 200, "file", nil), `{"id":"f1","warnings":["slow"]}`),
			withResp(req(2, "POST", "https://api.vendor.test/v1/upload", 200, "file", nil), `{"id":"f2","warnings":[]}`),
		}, []string{"POST /v1/upload x2"}, nil},
		{"the transport probe", []rec.Request{
			req(1, "GET", mcp, 405, "", nil),
			req(2, "POST", mcp, 200, rpc(0, "initialize", `{}`), nil),
			req(3, "GET", mcp, 405, "", nil),
			req(4, "GET", mcp, 405, "", nil),
			req(5, "GET", mcp, 405, "", nil),
		}, nil, nil},
		{"a 405 GET where no JSON-RPC is served", []rec.Request{
			req(1, "GET", "https://api.vendor.test/v1/a", 405, "", nil),
			req(2, "GET", "https://api.vendor.test/v1/a", 405, "", nil),
			req(3, "GET", "https://api.vendor.test/v1/a", 405, "", nil),
		}, nil, []string{"GET /v1/a x3"}},
		{"a cleanup sent again that changed nothing", []rec.Request{
			withResp(req(1, "POST", "https://api.vendor.test/v1/mutate", 200, `{"delete":"doc-1"}`, nil), `{"results":[{"id":"doc-1"}]}`),
			withResp(req(2, "POST", "https://api.vendor.test/v1/mutate", 200, `{"delete":"doc-1"}`, nil), `{"results":[]}`),
		}, nil, nil},
		{"sent a third time, it's a loop", []rec.Request{
			withResp(req(1, "POST", "https://api.vendor.test/v1/mutate", 200, `{"delete":"doc-1"}`, nil), `{"results":[{"id":"doc-1"}]}`),
			withResp(req(2, "POST", "https://api.vendor.test/v1/mutate", 200, `{"delete":"doc-1"}`, nil), `{"results":[]}`),
			withResp(req(3, "POST", "https://api.vendor.test/v1/mutate", 200, `{"delete":"doc-1"}`, nil), `{"results":[]}`),
		}, []string{"POST /v1/mutate x3"}, nil},
		{"a re-upload whose answers alike", []rec.Request{
			withResp(req(1, "POST", "https://api.vendor.test/v1/upload", 200, "file", nil), `{"results":[{"id":"f1"}]}`),
			withResp(req(2, "POST", "https://api.vendor.test/v1/upload", 200, "file", nil), `{"results":[{"id":"f2"}]}`),
		}, []string{"POST /v1/upload x2"}, nil},
	} {
		var f checks.Friction
		judgeRec(t, rec.Record{Requests: c.reqs}, func(rr *sax.Record) { f = checks.ExecutionFriction(rr, vendorCred) })
		var resent, repeats []string
		for _, x := range f.Resent {
			resent = append(resent, fmt.Sprintf("%s x%d", x.Endpoint, x.Times))
		}
		for _, x := range f.Repeats {
			repeats = append(repeats, fmt.Sprintf("%s x%d", x.Endpoint, x.Times))
		}
		if !slices.Equal(resent, c.resent) || !slices.Equal(repeats, c.repeats) {
			t.Errorf("%s: resent %q repeats %q, want %q %q", c.name, resent, repeats, c.resent, c.repeats)
		}
	}
}
