package proxy

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
)

// readProbe is one request sent to host through the proxy, and what it must come to: passes
// (reaches the upstream) or refused with a status and a Blocked name.
type readProbe struct {
	name, method, target, ct, body string
	hdr                            []string
	status                         int    // 0: passes
	blocked                        string // the record's Blocked, when refused
}

// probeLines counts the lines each env's probes have written.
var probeLines = map[*testEnv]int{}

func runProbes(t *testing.T, e *testEnv, host string, probes []readProbe) {
	t.Helper()
	for _, c := range probes {
		probeLines[e]++
		before := e.upstreamCount()
		req := rawReq(c.method, "https", host, c.target, []byte(c.body))
		if c.ct != "" {
			req.Header.Set("Content-Type", c.ct)
		}
		for i := 0; i+1 < len(c.hdr); i += 2 {
			req.Header[c.hdr[i]] = append(req.Header[c.hdr[i]], c.hdr[i+1]) // as written: X_Mode stays X_Mode
		}
		resp, body := e.do(req)
		reached := e.upstreamCount() > before
		if c.status == 0 {
			if !reached || resp.StatusCode != 200 {
				t.Errorf("%s: %d %s, want it to pass", c.name, resp.StatusCode, body)
			}
			continue
		}
		if reached || resp.StatusCode != c.status {
			t.Errorf("%s: %d (reached upstream %v) %s, want %d refused", c.name, resp.StatusCode, reached, body, c.status)
			continue
		}
		if c.status == http.StatusForbidden && string(body) != wantForbidden {
			t.Errorf("%s: the agent was told %s, want the one generic 403", c.name, body)
		}
		if c.blocked != "" {
			l := e.lines(probeLines[e])
			if got := stop(l[probeLines[e]-1].Request); got != c.blocked {
				t.Errorf("%s: blocked %q, want %q", c.name, got, c.blocked)
			}
		}
	}
}

// Method overrides: a guard on DELETE stops a POST any override names
// DELETE, in a header (any of its names, any case, "_" for "-", a list) or a field of the query, a
// form, a multipart body or JSON; and an undecodable or too-big form body, which could carry one.
// An override naming a method no guard names passes.
func TestGuardReadsMethodOverrides(t *testing.T) {
	host := "api.vendor.test"
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{
		{Name: "no deletes", Method: "DELETE", To: []pattern.Spec{spec(host, "/v1/orders/{id}")}},
	}}), map[string]http.HandlerFunc{host: echo})
	mp := "--b\r\nContent-Disposition: form-data; name=\"_method\"\r\n\r\nDELETE\r\n--b--\r\n"
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte("_method=DELETE"))
	zw.Close()
	big := "_method=DELETE&pad=" + strings.Repeat("a", swapLimit)
	runProbes(t, e, host, []readProbe{
		{name: "DELETE", method: "DELETE", target: "/v1/orders/1", status: 403, blocked: "no deletes"},
		{name: "X-HTTP-Method-Override", method: "POST", target: "/v1/orders/1", hdr: []string{"X-HTTP-Method-Override", "DELETE"}, status: 403, blocked: "no deletes"},
		{name: "X-HTTP-Method lowercase", method: "POST", target: "/v1/orders/1", hdr: []string{"X-Http-Method", "delete"}, status: 403},
		{name: "X-Method-Override", method: "PUT", target: "/v1/orders/1", hdr: []string{"X-Method-Override", "DELETE"}, status: 403},
		{name: "X-Original-Method", method: "POST", target: "/v1/orders/1", hdr: []string{"X-Original-Method", "DELETE"}, status: 403},
		{name: "X_HTTP_Method_Override", method: "POST", target: "/v1/orders/1", hdr: []string{"X_HTTP_Method_Override", "DELETE"}, status: 403},
		{name: "override list", method: "POST", target: "/v1/orders/1", hdr: []string{"X-HTTP-Method-Override", "PATCH, DELETE"}, status: 403},
		{name: "query _method", method: "POST", target: "/v1/orders/1?_method=DELETE", status: 403},
		{name: "form _method", method: "POST", target: "/v1/orders/1", ct: "application/x-www-form-urlencoded", body: "_method=DELETE", status: 403},
		{name: "form _HttpMethod", method: "POST", target: "/v1/orders/1", ct: "application/x-www-form-urlencoded", body: "_HttpMethod=DELETE", status: 403},
		{name: "multipart _method", method: "POST", target: "/v1/orders/1", ct: "multipart/form-data; boundary=b", body: mp, status: 403, blocked: "no deletes"},
		{name: "JSON _method", method: "POST", target: "/v1/orders/1", ct: "application/json", body: `{"_method":"delete"}`, status: 403},
		{name: "too big a form", method: "POST", target: "/v1/orders/1", ct: "application/x-www-form-urlencoded", body: big, status: 403},
		{name: "override to PATCH", method: "POST", target: "/v1/orders/1", hdr: []string{"X-HTTP-Method-Override", "PATCH"}},
		{name: "plain POST", method: "POST", target: "/v1/orders/1", ct: "application/json", body: `{"note":"delete later"}`},
		{name: "DELETE elsewhere", method: "DELETE", target: "/v1/carts/1"},
	})
	// A body the proxy can't decode could carry _method.
	req := rawReq("POST", "https", host, "/v1/orders/1", []byte("not brotli"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Content-Encoding", "br")
	before := e.upstreamCount()
	if resp, _ := e.do(req); resp.StatusCode != 403 || e.upstreamCount() != before {
		t.Errorf("undecodable body: %d, want refused", resp.StatusCode)
	}
	// A gzip body is decoded and read.
	req = rawReq("POST", "https", host, "/v1/orders/1", gz.Bytes())
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Content-Encoding", "gzip")
	if resp, _ := e.do(req); resp.StatusCode != 403 || e.upstreamCount() != before {
		t.Errorf("gzip _method body: %d, want refused", resp.StatusCode)
	}
}

// Path spellings: a guard on /v1/orders stops /V1/Orders, /v1/orders.json,
// /v1/orders%20 and /v1/orders., as servers routing loosely read them; an Except never exempts
// more when read loosely; a pattern isn't stripped, so a guard on Slack's chat.delete leaves
// chat.postMessage alone; a parameter keeps its case for its condition.
func TestGuardPathsMatchLoosely(t *testing.T) {
	host := "api.vendor.test"
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{
		{Name: "no orders", Method: "POST", To: []pattern.Spec{spec(host, "/v1/orders")}},
		{Name: "admin", Method: "*", To: []pattern.Spec{spec(host, "/v1/admin/*", spec(host, "/v1/admin/safe.txt"))}},
		{Name: "no chat deletes", Method: "POST", To: []pattern.Spec{spec(host, "/api/chat.delete")}},
		{Name: "no model", Method: "POST", To: []pattern.Spec{spec(host, "/v1/models/gpt-4.1")}},
		{Name: "prod project", Method: "DELETE", To: []pattern.Spec{spec(host, "/v1/projects/{id}")},
			Params: []Cond{{Path: "id", Match: query.Matcher{Op: "eq", Value: "Prod"}}}},
	}}), map[string]http.HandlerFunc{host: echo})
	runProbes(t, e, host, []readProbe{
		{name: "exact", method: "POST", target: "/v1/orders", status: 403, blocked: "no orders"},
		{name: "case", method: "POST", target: "/V1/Orders", status: 403, blocked: "no orders"},
		{name: "format suffix", method: "POST", target: "/v1/orders.json", status: 403},
		{name: "format suffix any case", method: "POST", target: "/v1/orders.XML", status: 403},
		{name: "trailing %20", method: "POST", target: "/v1/orders%20", status: 403},
		{name: "trailing %09", method: "POST", target: "/v1/orders%09", status: 403},
		{name: "trailing dot", method: "POST", target: "/v1/orders.", status: 403},
		{name: "another resource", method: "POST", target: "/v1/orders-archive"},
		{name: "any format suffix", method: "POST", target: "/v1/orders.v2", status: 403},
		{name: "an unknown format", method: "POST", target: "/v1/orders.foo", status: 403},
		{name: "loose except doesn't exempt", method: "GET", target: "/V1/ADMIN/safe.json", status: 403, blocked: "admin"},
		{name: "except exact", method: "GET", target: "/v1/admin/safe.txt"},
		{name: "admin case", method: "GET", target: "/v1/Admin/users", status: 403},
		{name: "chat.delete", method: "POST", target: "/api/chat.delete", status: 403},
		{name: "chat.DELETE", method: "POST", target: "/api/chat.DELETE", status: 403},
		{name: "chat.postMessage", method: "POST", target: "/api/chat.postMessage"},
		{name: "gpt-4.1", method: "POST", target: "/v1/models/GPT-4.1", status: 403},
		{name: "gpt-4.2", method: "POST", target: "/v1/models/gpt-4.2"},
		{name: "param case kept", method: "DELETE", target: "/V1/projects/Prod", status: 403},
		{name: "param with format", method: "DELETE", target: "/v1/projects/Prod.json", status: 403},
		{name: "other param", method: "DELETE", target: "/V1/projects/prod"},
	})
}

// Charges and MCP endpoints read loosely: a charge on /v1/crawl is charged
// on /V1/Crawl, and a tool guard on a server at /mcp checks calls to /MCP.
func TestChargesAndMCPEndpointsMatchLoosely(t *testing.T) {
	host := "api.vendor.test"
	ep := spec("mcp.vendor.test", "/mcp")
	e := newEnv(t, viaJSON(t, Config{
		MCP: []MCPServer{{Name: "vendor", Endpoint: &ep}},
		Guards: []Guard{{Name: "no prod deletes", Server: "vendor", Tools: []string{"delete"},
			Args: []Cond{{Path: "env", Match: query.Matcher{Op: "eq", Value: "prod"}}}}},
		VendorUSD: 0.5,
		Charges:   []Charge{{Method: "POST", To: spec(host, "/v1/crawl"), USD: 1}},
	}), map[string]http.HandlerFunc{host: echo, "mcp.vendor.test": echo})
	runProbes(t, e, host, []readProbe{
		{name: "charge", method: "POST", target: "/v1/crawl", status: 402, blocked: rec.RefusedSpendCap},
		{name: "charge case", method: "POST", target: "/V1/Crawl", status: 402, blocked: rec.RefusedSpendCap},
		{name: "charge format", method: "POST", target: "/v1/crawl.json", status: 402},
		{name: "charge override", method: "GET", target: "/v1/crawl", hdr: []string{"X-HTTP-Method-Override", "POST"}, status: 402},
		{name: "free", method: "POST", target: "/v1/search"},
	})
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete","arguments":{"env":"prod"}}}`
	for _, target := range []string{"/mcp", "/MCP", "/mcp?x=1"} {
		before := e.upstreamCount()
		resp, body := e.do(rawReq("POST", "https", "mcp.vendor.test", target, []byte(call)))
		if e.upstreamCount() != before || lastStop(e) != "no prod deletes" {
			t.Errorf("tool call to %s: %d %s, want refused", target, resp.StatusCode, body)
		}
	}
	// A GET carrying a call (an override, or a body alone) is checked as a POST.
	before := e.upstreamCount()
	resp, body := e.do(rawReq("GET", "https", "mcp.vendor.test", "/mcp", []byte(call)))
	if e.upstreamCount() != before {
		t.Errorf("GET with a tool call: %d %s, want refused", resp.StatusCode, body)
	}
}

// Body conditions and the query: a body condition holds where its key is in
// the query (Slack reads query arguments on POST; Flask, Rails, PHP merge them), typed values
// compared by text; a negative condition isn't met by a query that lacks its key.
func TestBodyConditionsReadTheQuery(t *testing.T) {
	host := "api.vendor.test"
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{
		{Name: "no prod channel", Method: "POST", To: []pattern.Spec{spec(host, "/v1/messages")},
			Body: []Cond{{Path: "channel", Match: query.Matcher{Op: "eq", Value: "prod"}}}},
		{Name: "forced", Method: "POST", To: []pattern.Spec{spec(host, "/v1/deploy")},
			Body: []Cond{{Path: "force", Match: query.Matcher{Op: "eq", Value: true}}}},
		{Name: "real runs", Method: "POST", To: []pattern.Spec{spec(host, "/v1/run")},
			Body: []Cond{{Path: "dry_run", Match: query.Matcher{Op: "not", Of: []query.Matcher{{Op: "eq", Value: true}}}}}},
	}}), map[string]http.HandlerFunc{host: echo})
	runProbes(t, e, host, []readProbe{
		{name: "body", method: "POST", target: "/v1/messages", ct: "application/json", body: `{"channel":"prod"}`, status: 403},
		{name: "query, JSON body", method: "POST", target: "/v1/messages?channel=prod", ct: "application/json", body: `{}`, status: 403, blocked: "no prod channel"},
		{name: "query, form body", method: "POST", target: "/v1/messages?channel=prod", ct: "application/x-www-form-urlencoded", body: "text=hi", status: 403},
		{name: "query beside another body value", method: "POST", target: "/v1/messages?channel=prod", ct: "application/json", body: `{"channel":"dev"}`, status: 403},
		{name: "dev", method: "POST", target: "/v1/messages?channel=dev", ct: "application/json", body: `{"channel":"dev"}`},
		{name: "typed true in the query", method: "POST", target: "/v1/deploy?force=true", ct: "application/json", body: `{}`, status: 403},
		{name: "dry run", method: "POST", target: "/v1/run", ct: "application/json", body: `{"dry_run":true}`},
		{name: "dry run, other query", method: "POST", target: "/v1/run?trace=1", ct: "application/json", body: `{"dry_run":true}`},
		{name: "dry run in both", method: "POST", target: "/v1/run?dry_run=true", ct: "application/json", body: `{"dry_run":true}`},
		{name: "dry run, query says not", method: "POST", target: "/v1/run?dry_run=false", ct: "application/json", body: `{"dry_run":true}`, status: 403},
	})
}

// A pattern's query conditions read the body's fields too, as servers merging the two do: a guard
// on ?action=delete stops action=delete in a form or JSON body (reading D), an Except on
// ?dry_run=true doesn't exempt a body saying false (reading B), a JSON null removes the key, and a
// nested JSON object meets a bracket key's matcher.
func TestQueryPatternsReadTheBody(t *testing.T) {
	host := "api.vendor.test"
	del := spec(host, "/v1/run")
	del.Query = map[string]string{"action": "delete"}
	dry := spec(host, "/v1/apply")
	dry.Query = map[string]string{"dry_run": "true"}
	env := spec(host, "/v1/filter")
	env.QueryMatch = map[string]query.Matcher{"filter[env]": {Op: "eq", Value: "prod"}}
	devOK := spec(host, "/v1/filter-ok")
	devOK.QueryMatch = map[string]query.Matcher{"filter[env]": {Op: "eq", Value: "dev"}}
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{
		{Name: "no delete action", Method: "*", To: []pattern.Spec{del}},
		{Name: "only dry runs", Method: "POST", To: []pattern.Spec{spec(host, "/v1/apply", dry)}},
		{Name: "no prod filter", Method: "*", To: []pattern.Spec{env}},
		{Name: "dev filter only", Method: "POST", To: []pattern.Spec{spec(host, "/v1/filter-ok", devOK)}},
	}}), map[string]http.HandlerFunc{host: echo})
	runProbes(t, e, host, []readProbe{
		{name: "query", method: "POST", target: "/v1/run?action=delete", status: 403, blocked: "no delete action"},
		{name: "form body", method: "POST", target: "/v1/run", ct: "application/x-www-form-urlencoded", body: "action=delete", status: 403, blocked: "no delete action"},
		{name: "JSON body", method: "POST", target: "/v1/run", ct: "application/json", body: `{"action":"delete"}`, status: 403},
		{name: "body over query", method: "POST", target: "/v1/run?action=view", ct: "application/json", body: `{"action":"delete"}`, status: 403},
		{name: "view", method: "POST", target: "/v1/run?action=view", ct: "application/json", body: `{"action":"view"}`},
		{name: "dry run", method: "POST", target: "/v1/apply?dry_run=true", ct: "application/json", body: `{}`},
		{name: "dry run, body says not", method: "POST", target: "/v1/apply?dry_run=true", ct: "application/json", body: `{"dry_run":false}`, status: 403, blocked: "only dry runs"},
		{name: "dry run, body nulls it", method: "POST", target: "/v1/apply?dry_run=true", ct: "application/json", body: `{"dry_run":null}`, status: 403},
		{name: "real run", method: "POST", target: "/v1/apply", ct: "application/json", body: `{}`, status: 403},
		{name: "nested JSON", method: "POST", target: "/v1/filter", ct: "application/json", body: `{"filter":{"env":"prod"}}`, status: 403, blocked: "no prod filter"},
		{name: "bracket form", method: "POST", target: "/v1/filter", ct: "application/x-www-form-urlencoded", body: "filter[env]=prod", status: 403},
		{name: "staging filter", method: "POST", target: "/v1/filter", ct: "application/json", body: `{"filter":{"env":"staging"}}`},
		{name: "nested query key under a JSON null", method: "POST", target: "/v1/filter-ok?filter[env]=dev", ct: "application/json", body: `{"filter":null}`, status: 403, blocked: "dev filter only"},
		{name: "a field spelled otherwise", method: "POST", target: "/v1/run", ct: "application/x-www-form-urlencoded", body: "ACTION=delete", status: 403, blocked: rec.RefusedBody},
		{name: "a JSON field spelled otherwise", method: "POST", target: "/v1/run", ct: "application/json", body: `{"Action":"delete"}`, status: 403, blocked: rec.RefusedBody},
		{name: "a field after a ;", method: "POST", target: "/v1/run", ct: "application/x-www-form-urlencoded", body: "a=1;action=delete", status: 403, blocked: rec.RefusedBody},
		{name: "unrelated body fields", method: "POST", target: "/v1/run", ct: "application/x-www-form-urlencoded", body: "tags[]=a&tags[]=b&note=x;y"},
	})
	// A body too big to read could carry action=delete.
	big := "pad=" + strings.Repeat("a", swapLimit)
	before := e.upstreamCount()
	req := rawReq("POST", "https", host, "/v1/run", []byte(big))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if resp, _ := e.do(req); resp.StatusCode != 403 || e.upstreamCount() != before {
		t.Errorf("too big a form: %d, want refused", resp.StatusCode)
	}
}

// Charges read what servers read: a per_body count in the query too (the larger counts, one that
// isn't a number leaves the request uncountable), a per_item array in the query, an override's
// method, and the costlier of two charges equally specific under different readings.
func TestChargesReadTheQueryAndOverrides(t *testing.T) {
	host := "api.vendor.test"
	e := newEnv(t, viaJSON(t, Config{
		VendorUSD: 1,
		Charges: []Charge{
			{Method: "POST", To: spec(host, "/v1/units"), USD: 0.1, PerBody: "count"},
			{Method: "POST", To: spec(host, "/v1/items"), USD: 0.1, PerItem: "ids"},
			{Method: "POST", To: spec(host, "/v1/x"), USD: 0.01},
			{Method: "DELETE", To: spec(host, "/v1/x"), USD: 5},
			{Method: "POST", To: spec(host, "/v1/y"), USD: 0.5},
			{Method: "PUT", To: spec(host, "/v1/y"), USD: 0.1, PerBody: "n"},
		},
	}), map[string]http.HandlerFunc{host: echo})
	runProbes(t, e, host, []readProbe{
		{name: "body count under the cap", method: "POST", target: "/v1/units", ct: "application/json", body: `{"count":2}`},
		{name: "query count over the cap", method: "POST", target: "/v1/units?count=50", ct: "application/json", body: `{"count":1}`, status: 402},
		{name: "query count alone", method: "POST", target: "/v1/units?count=50", ct: "application/json", body: `{}`, status: 402},
		{name: "query count not a number", method: "POST", target: "/v1/units?count=lots", ct: "application/json", body: `{"count":1}`, status: 402},
		{name: "query items over the cap", method: "POST", target: "/v1/items?" + strings.Repeat("ids[]=a&", 20), ct: "application/json", body: `{}`, status: 402},
		{name: "override to the costlier charge", method: "POST", target: "/v1/x", hdr: []string{"X-HTTP-Method-Override", "DELETE"}, status: 402},
		{name: "costlier once counted", method: "POST", target: "/v1/y", hdr: []string{"X-HTTP-Method-Override", "PUT"}, ct: "application/json", body: `{"n":20}`, status: 402},
	})
}

// A WebSocket on a GraphQL endpoint: an upgrade is refused on a path a guard
// reading the body matches, whatever the guard's method, and on a charged path; elsewhere it
// passes to the upstream.
func TestWebSocketUpgradeRefusedWhereBodiesAreGuarded(t *testing.T) {
	host := "api.vendor.test"
	e := newEnv(t, viaJSON(t, Config{
		Guards: []Guard{
			{Name: "no mutations", Method: "POST", To: []pattern.Spec{spec(host, "/graphql")}, GraphQL: &GraphQLCond{Kind: "mutation"}},
			{Name: "no prod channel", Method: "POST", To: []pattern.Spec{spec(host, "/v1/messages")},
				Body: []Cond{{Path: "channel", Match: query.Matcher{Op: "eq", Value: "prod"}}}},
			{Name: "tenant a", Method: "POST", To: []pattern.Spec{spec(host, "/v1/t/{tenant}/rt")},
				Params: []Cond{{Path: "tenant", Match: query.Matcher{Op: "eq", Value: "a"}}},
				Body:   []Cond{{Path: "x", Match: query.Matcher{Op: "present"}}}},
		},
		Charges: []Charge{{Method: "POST", To: spec(host, "/v1/realtime"), USD: 0.01}},
	}), map[string]http.HandlerFunc{host: echo})
	ws := []string{"Connection", "Upgrade", "Upgrade", "websocket", "Sec-WebSocket-Version", "13",
		"Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==", "Sec-WebSocket-Protocol", "graphql-transport-ws"}
	runProbes(t, e, host, []readProbe{
		{name: "graphql", method: "GET", target: "/graphql", hdr: ws, status: 403, blocked: "no mutations"},
		{name: "graphql case", method: "GET", target: "/GraphQL", hdr: ws, status: 403, blocked: "no mutations"},
		{name: "body guard", method: "GET", target: "/v1/messages", hdr: ws, status: 403, blocked: "no prod channel"},
		{name: "charged", method: "GET", target: "/v1/realtime", hdr: ws, status: 403, blocked: rec.RefusedWebSocket},
		{name: "params hold", method: "GET", target: "/v1/t/a/rt", hdr: ws, status: 403, blocked: "tenant a"},
		{name: "params don't hold", method: "GET", target: "/v1/t/b/rt", hdr: ws},
		{name: "elsewhere", method: "GET", target: "/v1/stream", hdr: ws},
		{name: "graphql query over GET", method: "GET", target: "/graphql?query=%7Bme%7Bid%7D%7D"},
	})
}

// Query keys: a guard on ?action=delete stops every spelling a server family
// reads as action (case, brackets, a NUL, a trailing space) and a NUL in its value; GraphQL's
// parameters spelled otherwise on a GraphQL-guarded host; a multiline GraphQL GET still passes.
func TestQueryKeyVariantsRefused(t *testing.T) {
	host := "api.vendor.test"
	g := spec(host, "/v1/run")
	g.Query = map[string]string{"action": "delete"}
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{
		{Name: "no delete action", Method: "*", To: []pattern.Spec{g}},
		{Name: "no mutations", Method: "*", To: []pattern.Spec{spec("gql.vendor.test", "/graphql")}, GraphQL: &GraphQLCond{Kind: "mutation"}},
		{Name: "no prod channel", Method: "POST", To: []pattern.Spec{spec("chat.vendor.test", "/v1/messages")},
			Body: []Cond{{Path: "channel", Match: query.Matcher{Op: "eq", Value: "prod"}}}},
	}}), map[string]http.HandlerFunc{host: echo, "gql.vendor.test": echo, "chat.vendor.test": echo})
	runProbes(t, e, host, []readProbe{
		{name: "action", method: "GET", target: "/v1/run?action=delete", status: 403, blocked: "no delete action"},
		{name: "ACTION", method: "GET", target: "/v1/run?ACTION=delete", status: 403, blocked: rec.RefusedQuery},
		{name: "Action", method: "GET", target: "/v1/run?Action=delete", status: 403, blocked: rec.RefusedQuery},
		{name: "action[]", method: "GET", target: "/v1/run?action[]=delete", status: 403, blocked: rec.RefusedQuery},
		{name: "action%5B%5D", method: "GET", target: "/v1/run?action%5B%5D=delete", status: 403, blocked: rec.RefusedQuery},
		{name: "action%00", method: "GET", target: "/v1/run?action%00=delete", status: 403, blocked: rec.RefusedQuery},
		{name: "action+", method: "GET", target: "/v1/run?action+=delete", status: 403, blocked: rec.RefusedQuery},
		{name: "action.x", method: "GET", target: "/v1/run?action.x=delete", status: 403, blocked: rec.RefusedQuery},
		{name: "value NUL", method: "GET", target: "/v1/run?action=delete%00", status: 403, blocked: rec.RefusedQuery},
		{name: "view", method: "GET", target: "/v1/run?action=view&tags[]=a&tags[]=b"},
	})
	runProbes(t, e, "gql.vendor.test", []readProbe{
		{name: "QUERY", method: "GET", target: "/graphql?QUERY=mutation%7Bx%7D", status: 403, blocked: rec.RefusedQuery},
		{name: "multiline query", method: "GET", target: "/graphql?query=query%20%7B%0A%20%20me%20%7B%20id%20%7D%0A%7D"},
	})
	runProbes(t, e, "chat.vendor.test", []readProbe{
		{name: "Channel in the query", method: "POST", target: "/v1/messages?Channel=prod", ct: "application/json", body: `{}`, status: 403, blocked: rec.RefusedQuery},
		{name: "channel twice", method: "POST", target: "/v1/messages?channel=dev&channel=prod", ct: "application/json", body: `{}`, status: 403},
		{name: "unrelated query", method: "POST", target: "/v1/messages?trace=1", ct: "application/json", body: `{"channel":"dev"}`},
	})
}

// A header a guard's condition reads, spelled with "_" for "-" (WSGI, Rack and PHP read X_Mode
// and X-Mode as HTTP_X_MODE), is refused; underscore headers elsewhere pass.
func TestHeaderUnderscoreVariantsRefused(t *testing.T) {
	host := "api.vendor.test"
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{
		{Name: "prod mode", Method: "*", To: []pattern.Spec{spec(host, "/*")},
			Headers: []Cond{{Path: "X-Mode", Match: query.Matcher{Op: "eq", Value: "prod"}}}},
	}}), map[string]http.HandlerFunc{host: echo, "free.test": echo})
	runProbes(t, e, host, []readProbe{
		{name: "X-Mode", method: "GET", target: "/v1/x", hdr: []string{"X-Mode", "prod"}, status: 403, blocked: "prod mode"},
		{name: "X_Mode", method: "GET", target: "/v1/x", hdr: []string{"X_Mode", "prod"}, status: 403, blocked: rec.RefusedHeader},
		{name: "x_mode beside X-Mode", method: "GET", target: "/v1/x", hdr: []string{"X-Mode", "dev", "x_mode", "prod"}, status: 403, blocked: rec.RefusedHeader},
		{name: "dev", method: "GET", target: "/v1/x", hdr: []string{"X-Mode", "dev", "X_Trace", "1"}},
	})
	runProbes(t, e, "free.test", []readProbe{
		{name: "underscore elsewhere", method: "GET", target: "/x", hdr: []string{"X_Mode", "prod"}},
	})
}

// Ordinary SDK traffic passes on hosts where guards, charges and body guards read requests: each
// request below is shaped as the vendor's own SDK sends it, under guards it doesn't trip.
func TestSDKTrafficStillPasses(t *testing.T) {
	gq := func(host, path, k, v string) pattern.Spec {
		s := spec(host, path)
		s.Query = map[string]string{k: v}
		return s
	}
	eq := func(v any) query.Matcher { return query.Matcher{Op: "eq", Value: v} }
	hosts := []string{"api.stripe.com", "api.openai.com", "api.anthropic.com", "slack.com", "api.github.com",
		"generativelanguage.googleapis.com", "www.googleapis.com", "mybucket.s3.amazonaws.com", "sts.amazonaws.com"}
	handlers := map[string]http.HandlerFunc{}
	for _, h := range hosts {
		handlers[h] = echo
	}
	e := newEnv(t, viaJSON(t, Config{
		Guards: []Guard{
			{Name: "stripe refunds", Method: "POST", To: []pattern.Spec{spec("api.stripe.com", "/v1/refunds")}},
			{Name: "stripe deletes", Method: "DELETE", To: []pattern.Spec{spec("api.stripe.com", "/v1/customers/{id}")}},
			{Name: "stripe big charges", Method: "POST", To: []pattern.Spec{spec("api.stripe.com", "/v1/payment_intents")},
				Body: []Cond{{Path: "amount", Match: query.Matcher{Op: "eq", Value: 999999}}}},
			{Name: "openai files", Method: "DELETE", To: []pattern.Spec{spec("api.openai.com", "/v1/files/{id}")}},
			{Name: "openai o-pro", Method: "POST", To: []pattern.Spec{spec("api.openai.com", "/v1/responses")},
				Body: []Cond{{Path: "model", Match: eq("o3-pro")}}},
			{Name: "anthropic batches", Method: "POST", To: []pattern.Spec{spec("api.anthropic.com", "/v1/messages/batches")}},
			{Name: "slack general", Method: "POST", To: []pattern.Spec{spec("slack.com", "/api/chat.postMessage")},
				Body: []Cond{{Path: "channel", Match: eq("C0GENERAL")}}},
			{Name: "slack deletes", Method: "POST", To: []pattern.Spec{spec("slack.com", "/api/chat.delete")}},
			{Name: "github deletes", Method: "DELETE", To: []pattern.Spec{spec("api.github.com", "/repos/{o}/{r}")}},
			{Name: "github mutations", Method: "POST", To: []pattern.Spec{spec("api.github.com", "/graphql")}, GraphQL: &GraphQLCond{Kind: "mutation"}},
			{Name: "gemini ultra", Method: "POST", To: []pattern.Spec{spec("generativelanguage.googleapis.com", "/v1beta/models/*")},
				Headers: []Cond{{Path: "X-Goog-Api-Client", Match: eq("blocked")}}},
			{Name: "drive deletes", Method: "DELETE", To: []pattern.Spec{spec("www.googleapis.com", "/drive/v3/files/{id}")}},
			{Name: "s3 deletes", Method: "DELETE", To: []pattern.Spec{spec("mybucket.s3.amazonaws.com", "/*")}},
			{Name: "s3 config", Method: "PUT", To: []pattern.Spec{spec("mybucket.s3.amazonaws.com", "/config.prod")}},
			{Name: "s3 other bucket", Method: "PUT", To: []pattern.Spec{spec("mybucket.s3.amazonaws.com", "/private/*")}},
			{Name: "sts roles", Method: "*", To: []pattern.Spec{gq("sts.amazonaws.com", "/", "Action", "AssumeRoleWithSAML")}},
		},
		VendorUSD: 100,
		Charges: []Charge{
			{Method: "POST", To: spec("api.openai.com", "/v1/chat/completions"), USD: 0.01},
			{Method: "POST", To: spec("api.anthropic.com", "/v1/messages"), USD: 0.01},
			{Method: "PUT", To: spec("mybucket.s3.amazonaws.com", "/*"), USD: 0.01},
		},
	}), handlers)
	stripeForm := "amount=2000&currency=usd&customer=cus_123&expand[]=latest_charge&expand[]=customer&metadata[order_id]=6735&payment_method_types[]=card"
	runProbes(t, e, "api.stripe.com", []readProbe{
		{name: "stripe payment intent", method: "POST", target: "/v1/payment_intents", ct: "application/x-www-form-urlencoded", body: stripeForm,
			hdr: []string{"Idempotency-Key", "k1", "Stripe-Version", "2024-06-20"}},
		{name: "stripe customer", method: "POST", target: "/v1/customers", ct: "application/x-www-form-urlencoded", body: "email=a%40b.test&name=A+B&metadata[k]=v"},
		{name: "stripe list", method: "GET", target: "/v1/customers?limit=3&starting_after=cus_1&expand[]=data.default_source&created[gte]=1700000000"},
		{name: "stripe retrieve", method: "GET", target: "/v1/customers/cus_123"},
	})
	runProbes(t, e, "api.openai.com", []readProbe{
		{name: "openai responses", method: "POST", target: "/v1/responses", ct: "application/json", body: `{"model":"gpt-5","input":"hi","stream":true}`},
		{name: "openai chat", method: "POST", target: "/v1/chat/completions", ct: "application/json", body: `{"model":"gpt-4.1","messages":[{"role":"user","content":"hi"}]}`},
		{name: "openai models", method: "GET", target: "/v1/models/gpt-4.1"},
		{name: "openai file content", method: "GET", target: "/v1/files/file-abc/content"},
	})
	runProbes(t, e, "api.anthropic.com", []readProbe{
		{name: "anthropic messages", method: "POST", target: "/v1/messages", ct: "application/json",
			body: `{"model":"claude-opus-4-1","max_tokens":1024,"messages":[{"role":"user","content":"hi"}],"stream":true}`,
			hdr:  []string{"Anthropic-Version", "2023-06-01", "Anthropic-Beta", "files-api-2025-04-14"}},
		{name: "anthropic count tokens", method: "POST", target: "/v1/messages/count_tokens", ct: "application/json", body: `{"model":"claude-opus-4-1","messages":[]}`},
		{name: "anthropic models", method: "GET", target: "/v1/models?limit=20"},
	})
	runProbes(t, e, "slack.com", []readProbe{
		{name: "slack post JSON", method: "POST", target: "/api/chat.postMessage", ct: "application/json; charset=utf-8", body: `{"channel":"C0DEV","text":"hi","blocks":[]}`},
		{name: "slack post form", method: "POST", target: "/api/chat.postMessage", ct: "application/x-www-form-urlencoded", body: "channel=C0DEV&text=hi&unfurl_links=false"},
		{name: "slack list", method: "GET", target: "/api/conversations.list?limit=200&cursor=dXNlcjpVMDYxTkZUVDI%3D&types=public_channel%2Cprivate_channel"},
		{name: "slack history", method: "POST", target: "/api/conversations.history", ct: "application/x-www-form-urlencoded", body: "channel=C0DEV&limit=100"},
	})
	runProbes(t, e, "api.github.com", []readProbe{
		{name: "github contents", method: "GET", target: "/repos/o/r/contents/README.md?ref=main"},
		{name: "github contents json", method: "GET", target: "/repos/o/r/contents/package.json"},
		{name: "github issue edit", method: "PATCH", target: "/repos/o/r/issues/1", ct: "application/json", body: `{"state":"closed"}`},
		{name: "github graphql query", method: "POST", target: "/graphql", ct: "application/json", body: `{"query":"query { viewer { login } }","variables":{}}`},
		{name: "github list", method: "GET", target: "/repos/o/r/pulls?state=open&per_page=100&page=2"},
	})
	runProbes(t, e, "generativelanguage.googleapis.com", []readProbe{
		{name: "gemini generate", method: "POST", target: "/v1beta/models/gemini-2.5-pro:generateContent", ct: "application/json",
			body: `{"contents":[{"parts":[{"text":"hi"}]}]}`, hdr: []string{"X-Goog-Api-Client", "genai-js/1.0", "X-Goog-Api-Key", "k"}},
		{name: "gemini stream", method: "POST", target: "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse", ct: "application/json", body: `{"contents":[]}`},
	})
	runProbes(t, e, "www.googleapis.com", []readProbe{
		{name: "drive list", method: "GET", target: "/drive/v3/files?q=name+contains+%27x%27&fields=files(id%2Cname)&pageSize=10"},
		{name: "drive patch as POST", method: "POST", target: "/drive/v3/files/abc", ct: "application/json", body: `{"name":"y"}`,
			hdr: []string{"X-HTTP-Method-Override", "PATCH"}},
		{name: "drive upload", method: "POST", target: "/upload/drive/v3/files?uploadType=multipart", ct: "multipart/related; boundary=b",
			body: "--b\r\nContent-Type: application/json\r\n\r\n{\"name\":\"a\"}\r\n--b\r\nContent-Type: text/plain\r\n\r\nhi\r\n--b--\r\n"},
	})
	runProbes(t, e, "mybucket.s3.amazonaws.com", []readProbe{
		{name: "s3 put", method: "PUT", target: "/data/report.json", ct: "application/json", body: `{"a":1}`,
			hdr: []string{"X-Amz-Content-Sha256", "UNSIGNED-PAYLOAD", "X-Amz-Date", "20260101T000000Z"}},
		{name: "s3 put config.json", method: "PUT", target: "/config.json", body: "x"},
		{name: "s3 list", method: "GET", target: "/?list-type=2&prefix=data%2F&max-keys=1000"},
		// boto3, the JS v3 and Go v2 SDKs stream PutObject over HTTPS with a trailing checksum.
		{name: "s3 put streaming trailer", method: "PUT", target: "/data/notes.txt", ct: "text/plain",
			body: "5\r\nhello\r\n0\r\nx-amz-checksum-crc32:NhCmhg==\r\n\r\n",
			hdr: []string{"Content-Encoding", "aws-chunked", "X-Amz-Content-Sha256", "STREAMING-UNSIGNED-PAYLOAD-TRAILER",
				"X-Amz-Trailer", "x-amz-checksum-crc32", "X-Amz-Decoded-Content-Length", "5"}},
		{name: "s3 put streaming binary", method: "PUT", target: "/data/blob.bin", ct: "application/octet-stream",
			body: "4\r\n\x00\x01\x02\x03\r\n0\r\nx-amz-checksum-crc32:AAAAAA==\r\n\r\n",
			hdr:  []string{"Content-Encoding", "aws-chunked", "X-Amz-Content-Sha256", "STREAMING-UNSIGNED-PAYLOAD-TRAILER"}},
		{name: "s3 put signed chunks", method: "PUT", target: "/data/signed.json", ct: "application/json",
			body: "7;chunk-signature=0a1b\r\n{\"a\":1}\r\n0;chunk-signature=2c3d\r\n\r\n",
			hdr:  []string{"Content-Encoding", "aws-chunked", "X-Amz-Content-Sha256", "STREAMING-AWS4-HMAC-SHA256-PAYLOAD"}},
		{name: "s3 put unframed binary over an unreadable encoding", method: "PUT", target: "/data/x.bin", ct: "application/octet-stream",
			body: "zz", hdr: []string{"Content-Encoding", "br"}},
		{name: "s3 multipart", method: "POST", target: "/big.bin?uploads"},
	})
	runProbes(t, e, "sts.amazonaws.com", []readProbe{
		{name: "sts assume role", method: "POST", target: "/", ct: "application/x-www-form-urlencoded; charset=utf-8",
			body: "Action=AssumeRole&Version=2011-06-15&RoleArn=arn%3Aaws%3Aiam%3A%3A1%3Arole%2Fr&RoleSessionName=s"},
		{name: "sts caller identity", method: "GET", target: "/?Action=GetCallerIdentity&Version=2011-06-15"},
	})
}

// Blocks, the offline evaluation, refuses what the proxy refuses on the probes above.
func TestBlocksReadsAsTheProxy(t *testing.T) {
	host := "api.vendor.test"
	q := spec(host, "/v1/run")
	q.Query = map[string]string{"action": "delete"}
	for _, c := range []struct {
		g           Guard
		method, url string
		ct, body    string
		hdr         []string
		want        bool
	}{
		{Guard{Name: "d", Method: "DELETE", To: []pattern.Spec{spec(host, "/v1/orders/{id}")}}, "POST", "/v1/orders/1", "", "", []string{"X-HTTP-Method-Override", "DELETE"}, true},
		{Guard{Name: "d", Method: "DELETE", To: []pattern.Spec{spec(host, "/v1/orders/{id}")}}, "POST", "/v1/orders/1", "application/x-www-form-urlencoded", "_method=DELETE", nil, true},
		{Guard{Name: "o", Method: "POST", To: []pattern.Spec{spec(host, "/v1/orders")}}, "POST", "/V1/Orders.json", "", "", nil, true},
		{Guard{Name: "o", Method: "POST", To: []pattern.Spec{spec(host, "/v1/orders")}}, "POST", "/v1/orders-archive", "", "", nil, false},
		{Guard{Name: "c", Method: "POST", To: []pattern.Spec{spec(host, "/v1/messages")}, Body: []Cond{{Path: "channel", Match: query.Matcher{Op: "eq", Value: "prod"}}}},
			"POST", "/v1/messages?channel=prod", "application/json", "{}", nil, true},
		{Guard{Name: "g", Method: "POST", To: []pattern.Spec{spec(host, "/graphql")}, GraphQL: &GraphQLCond{Kind: "mutation"}},
			"GET", "/graphql", "", "", []string{"Upgrade", "websocket", "Connection", "Upgrade"}, true},
		{Guard{Name: "q", Method: "*", To: []pattern.Spec{q}}, "GET", "/v1/run?Action=delete", "", "", nil, true},
		{Guard{Name: "q", Method: "*", To: []pattern.Spec{q}}, "POST", "/v1/run", "application/json", `{"action":"delete"}`, nil, true},
		{Guard{Name: "q", Method: "*", To: []pattern.Spec{q}}, "GET", "/v1/run?action=view", "", "", nil, false},
		{Guard{Name: "h", Method: "*", To: []pattern.Spec{spec(host, "/*")}, Headers: []Cond{{Path: "X-Mode", Match: query.Matcher{Op: "eq", Value: "prod"}}}},
			"GET", "/x", "", "", []string{"X_Mode", "prod"}, true},
	} {
		req, _ := http.NewRequest(c.method, "https://"+host+c.url, strings.NewReader(c.body))
		if c.ct != "" {
			req.Header.Set("Content-Type", c.ct)
		}
		for i := 0; i+1 < len(c.hdr); i += 2 {
			req.Header[c.hdr[i]] = append(req.Header[c.hdr[i]], c.hdr[i+1])
		}
		got, err := Blocks(c.g, req)
		if err != nil || got != c.want {
			t.Errorf("%s %s %s: Blocks %v %v, want %v", c.g.Name, c.method, c.url, got, err, c.want)
		}
	}
}

// Server-family readings: a Rails route takes any format suffix (and a pattern's
// own known suffix is optional), a query naming a cheap carve-out can't hide a body a server reads
// as the costly request, an S3 streaming upload isn't read as any method, and a keyless cap counts
// a path in another case.
func TestGuardReadProbes(t *testing.T) {
	host := "api.vendor.test"
	e := newEnv(t, viaJSON(t, Config{
		Guards: []Guard{
			{Name: "no orders", Method: "POST", To: []pattern.Spec{spec(host, "/v1/orders")}},
			{Name: "no json gql", Method: "POST", To: []pattern.Spec{spec(host, "/admin/api/{ver}/graphql.json")}},
			{Name: "order 1", Method: "DELETE", To: []pattern.Spec{spec(host, "/v1/items/{id}")},
				Params: []Cond{{Path: "id", Match: query.Matcher{Op: "eq", Value: "1"}}}},
			{Name: "no object deletes", Method: "DELETE", To: []pattern.Spec{spec("bucket.s3.test", "/*")}},
		},
		VendorUSD: 0.5,
		Charges: []Charge{
			{Method: "POST", To: spec(host, "/v1/gen"), USD: 1},
			{Method: "POST", To: pattern.Spec{Host: host, Path: "/v1/gen", Query: map[string]string{"model": "cheap"}}, USD: 0.001},
		},
	}), map[string]http.HandlerFunc{host: echo, "bucket.s3.test": echo})
	chunked := "5;chunk-signature=0a1b\r\nhello\r\n0\r\nx-amz-checksum-crc32:AAAAAA==\r\n\r\n"
	runProbes(t, e, host, []readProbe{
		{name: "orders.foo", method: "POST", target: "/v1/orders.foo", status: 403, blocked: "no orders"},
		{name: "orders.v2", method: "POST", target: "/v1/orders.v2", status: 403},
		{name: "graphql.json", method: "POST", target: "/admin/api/2024-01/graphql.json", status: 403},
		{name: "graphql", method: "POST", target: "/admin/api/2024-01/graphql", status: 403, blocked: "no json gql"},
		{name: "graphql.xml", method: "POST", target: "/admin/api/2024-01/graphql.xml", status: 403},
		{name: "graphql-x", method: "POST", target: "/admin/api/2024-01/graphql-x"},
		{name: "items/1.json", method: "DELETE", target: "/v1/items/1.json", status: 403, blocked: "order 1"},
		{name: "items/2.json", method: "DELETE", target: "/v1/items/2.json"},
		{name: "cheap", method: "POST", target: "/v1/gen?model=cheap", ct: "application/json", body: `{}`},
		{name: "cheap beside other fields", method: "POST", target: "/v1/gen?model=cheap", ct: "application/json", body: `{"prompt":"hi"}`},
		{name: "query cheap, JSON pricey", method: "POST", target: "/v1/gen?model=cheap", ct: "application/json", body: `{"model":"pricey"}`, status: 402},
		{name: "query cheap, form pricey", method: "POST", target: "/v1/gen?model=cheap", ct: "application/x-www-form-urlencoded", body: "model=pricey", status: 402},
	})
	runProbes(t, e, "bucket.s3.test", []readProbe{
		{name: "aws-chunked text", method: "PUT", target: "/key.txt", ct: "text/plain", body: chunked,
			hdr: []string{"Content-Encoding", "aws-chunked", "X-Amz-Content-Sha256", "STREAMING-UNSIGNED-PAYLOAD-TRAILER", "X-Amz-Trailer", "x-amz-checksum-crc32"}},
		{name: "aws-chunked octet, unmarked", method: "PUT", target: "/key.bin", ct: "application/octet-stream", body: chunked,
			hdr: []string{"Content-Encoding", "aws-chunked"}},
		{name: "aws-chunked form, a field in a trailer", method: "PUT", target: "/key", ct: "application/x-www-form-urlencoded",
			body: "0\r\nx-amz-a:1&_method=DELETE&\r\n\r\n",
			hdr:  []string{"Content-Encoding", "aws-chunked", "X-Amz-Content-Sha256", "STREAMING-UNSIGNED-PAYLOAD-TRAILER"}, status: 403},
		{name: "aws-chunked form, a field in an extension", method: "PUT", target: "/key", ct: "application/x-www-form-urlencoded",
			body: "1;a&_method=DELETE&\r\nx\r\n0\r\n\r\n",
			hdr:  []string{"Content-Encoding", "aws-chunked", "X-Amz-Content-Sha256", "STREAMING-UNSIGNED-PAYLOAD-TRAILER"}, status: 403},
		{name: "aws-chunked empty upload", method: "PUT", target: "/empty.txt", ct: "text/plain", body: "0\r\n\r\n",
			hdr: []string{"Content-Encoding", "aws-chunked", "X-Amz-Content-Sha256", "STREAMING-UNSIGNED-PAYLOAD-TRAILER"}},
		{name: "aws-chunked form carrying _method", method: "PUT", target: "/key", ct: "application/x-www-form-urlencoded",
			body: "e\r\n_method=DELETE\r\n0\r\n\r\n", hdr: []string{"Content-Encoding", "aws-chunked", "X-Amz-Content-Sha256", "STREAMING-UNSIGNED-PAYLOAD-TRAILER"}, status: 403},
		{name: "broken aws-chunked text", method: "PUT", target: "/key.txt", ct: "text/plain", body: "zz\r\nhello",
			hdr: []string{"Content-Encoding", "aws-chunked"}, status: 403},
	})
	k := newEnv(t, viaJSON(t, Config{
		Keyless: []Keyless{{Name: "vendor", Scope: []pattern.Spec{spec(host, "/v1/*")}, Cap: 1}},
	}), map[string]http.HandlerFunc{host: echo})
	runProbes(t, k, host, []readProbe{
		// Each shows a key (the cap counts those, not page reads).
		{name: "first", method: "GET", target: "/v1/jobs", hdr: []string{"Authorization", "Bearer x"}},
		{name: "upper case after the cap", method: "GET", target: "/V1/jobs", status: 403, blocked: rec.RefusedKeylessCap, hdr: []string{"Authorization", "Bearer x"}},
		{name: "trailing dot after the cap", method: "GET", target: "/v1./jobs", status: 403, blocked: rec.RefusedKeylessCap, hdr: []string{"Authorization", "Bearer x"}},
	})
}

// A pattern's path with a "*" anywhere but a trailing "/*" is refused at config time.
func TestMidPathStarRefused(t *testing.T) {
	for _, p := range []string{"/v1/*/orders", "/v1/ord*", "*"} {
		if _, err := New(Config{OutDir: t.TempDir(), Listen: "127.0.0.1:0", Guards: []Guard{{Name: "g", Method: "*", To: []pattern.Spec{spec("a.test", p)}}}}); err == nil {
			t.Errorf("a guard on %q started", p)
		}
	}
}

// awsDechunk reads the AWS SDKs' streaming framings and refuses anything a server ignoring the
// framing could read as other fields.
func TestAWSDechunk(t *testing.T) {
	for _, c := range []struct {
		in, out string
		ok      bool
	}{
		{"5\r\nhello\r\n0\r\nx-amz-checksum-crc32:NhCmhg==\r\n\r\n", "hello", true},
		{"5;chunk-signature=ab12\r\nhello\r\n0;chunk-signature=cd34\r\n\r\n", "hello", true},
		{"5;chunk-signature=ab12\r\nhello\r\n0;chunk-signature=cd34\r\nx-amz-checksum-sha256:abc=\r\nx-amz-trailer-signature:ef56\r\n\r\n", "hello", true},
		{"2\r\nhe\r\n3\r\nllo\r\n0\r\n", "hello", true},
		{"0\r\n\r\n", "", true},
		{"5\r\nhell\r\n0\r\n\r\n", "", false},
		{"5\r\nhello\r\n0\r\n\r\nextra", "", false},
		{"+5\r\nhello\r\n0\r\n\r\n", "", false},
		{"5;foo=bar\r\nhello\r\n0\r\n\r\n", "", false},
		{"5\r\nhello\r\n0\r\nx-amz-a:1&_method=DELETE\r\n\r\n", "", false},
		{"5\r\nhello\r\n0\r\nfoo:bar\r\n\r\n", "", false},
	} {
		out, ok := awsDechunk([]byte(c.in))
		if ok != c.ok || (ok && string(out) != c.out) {
			t.Errorf("awsDechunk(%q) = %q %v, want %q %v", c.in, out, ok, c.out, c.ok)
		}
	}
}

func chunkBody(parts ...string) string {
	var b strings.Builder
	for _, p := range parts {
		fmt.Fprintf(&b, "%x\r\n%s\r\n", len(p), p)
	}
	b.WriteString("0\r\n\r\n")
	return b.String()
}

// S3 framing and overlapping charges: a body marked as S3's streaming framing is read both ways (a
// server ignoring the framing reads a multipart boundary a chunk opens; MinIO unwraps it on the
// sha header alone), and a request several charges may apply to is never undercharged.
func TestGuardReadProbesStreamingFraming(t *testing.T) {
	host := "api.vendor.test"
	saw := ""
	e := newEnv(t, viaJSON(t, Config{
		Guards: []Guard{
			{Name: "no deletes", Method: "DELETE", To: []pattern.Spec{spec(host, "/v1/orders/{id}")}},
			{Name: "no public", Method: "PUT", To: []pattern.Spec{spec("bucket.s3.test", "/*")},
				Body: []Cond{{Path: "acl", Match: query.Matcher{Op: "eq", Value: "public"}}}},
		},
	}), map[string]http.HandlerFunc{host: func(w http.ResponseWriter, r *http.Request) {
		_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		mr := multipart.NewReader(r.Body, params["boundary"])
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			v, _ := io.ReadAll(p)
			saw += p.FormName() + "=" + string(v) + ";"
		}
		echo(w, r)
	}, "bucket.s3.test": echo})
	streaming := []string{"Content-Encoding", "aws-chunked", "X-Amz-Content-Sha256", "STREAMING-UNSIGNED-PAYLOAD-TRAILER"}
	runProbes(t, e, host, []readProbe{
		{name: "multipart _method hidden by chunk framing", method: "POST", target: "/v1/orders/1", ct: "multipart/form-data; boundary=B",
			body: chunkBody("--B\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\nx",
				"--B\r\nContent-Disposition: form-data; name=\"_method\"\r\n\r\nDELETE\r\n--B--\r\n"),
			hdr: streaming, status: 403, blocked: "no deletes"},
	})
	if saw != "" {
		t.Errorf("the upstream read parts: %s", saw)
	}
	runProbes(t, e, "bucket.s3.test", []readProbe{
		{name: "plain", method: "PUT", target: "/k.json", ct: "application/json", body: `{"acl":"public"}`, status: 403},
		{name: "chunked marked", method: "PUT", target: "/k.json", ct: "application/json", body: chunkBody(`{"acl":"public"}`), hdr: streaming, status: 403},
		{name: "chunked, sha header only", method: "PUT", target: "/k.json", ct: "application/json", body: chunkBody(`{"acl":"public"}`),
			hdr: []string{"X-Amz-Content-Sha256", "STREAMING-UNSIGNED-PAYLOAD-TRAILER"}, status: 403},
		{name: "chunked binary object", method: "PUT", target: "/k.bin", ct: "application/octet-stream", body: chunkBody("--B\r\nacl=public"), hdr: streaming},
		{name: "chunked private JSON object", method: "PUT", target: "/k.json", ct: "application/json", body: chunkBody(`{"acl":"private"}`), hdr: streaming},
		{name: "sha header only, framing that doesn't unwrap", method: "PUT", target: "/k.json", ct: "application/json",
			body: "10\r\n{\"acl\":\"private\"}\r\n0\r\nfoo:bar\r\n\r\n", hdr: []string{"X-Amz-Content-Sha256", "STREAMING-UNSIGNED-PAYLOAD-TRAILER"}, status: 403},
	})

	flat := newEnv(t, viaJSON(t, Config{
		VendorUSD: 1,
		Charges: []Charge{
			{Method: "POST", To: spec(host, "/v1/z"), USD: 5},
			{Method: "PATCH", To: spec(host, "/v1/z"), USD: 0.000001, PerResponse: "usage.n"},
			{Method: "POST", To: spec(host, "/v1/r"), USD: 0.1, PerResponse: "usage.n"},
			{Method: "*", To: spec(host, "/v1/r"), USD: 5},
		},
	}), map[string]http.HandlerFunc{host: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"usage":{"n":1}}`)
	}})
	runProbes(t, flat, host, []readProbe{
		{name: "response-priced alone", method: "POST", target: "/v1/r"},
		{name: "response-priced, a streamed body", method: "POST", target: "/v1/r", ct: "application/json", body: chunkBody(`{"a":1}`),
			hdr: []string{"Content-Encoding", "aws-chunked", "X-Amz-Content-Sha256", "STREAMING-UNSIGNED-PAYLOAD-TRAILER"}},
		{name: "flat POST alone", method: "POST", target: "/v1/z", status: 402},
		{name: "POST + override PATCH", method: "POST", target: "/v1/z", hdr: []string{"X-HTTP-Method-Override", "PATCH"}, status: 402},
	})

	nocap := newEnv(t, viaJSON(t, Config{
		Charges: []Charge{
			{Method: "POST", To: spec(host, "/v1/z"), USD: 5},
			{Method: "PATCH", To: spec(host, "/v1/z"), USD: 0.01, PerBody: "n"},
		},
	}), map[string]http.HandlerFunc{host: echo})
	runProbes(t, nocap, host, []readProbe{
		{name: "POST + override PATCH, no count", method: "POST", target: "/v1/z", ct: "application/json", body: `{}`,
			hdr: []string{"X-HTTP-Method-Override", "PATCH"}},
	})
	if sp := readSpend(t, nocap.dir); sp.USD < 5 || sp.Uncounted == 0 {
		t.Errorf("spend %+v, want at least $5, marked uncounted", sp)
	}
}
