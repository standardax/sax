package checks_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/rec"
)

// NoSuchHosts names the hosts on the vendor's domains whose lookup said they don't exist: the
// lookup field's "no such host", or, in a record from before it, a CONNECT answered 502 that the
// egress filter didn't refuse. A lookup that failed another way, a refused dial, the harness's and
// harness's own traffic, World.Prepare's requests, and hosts off the domains aren't counted; the
// harness's fetch tool is.
func TestNoSuchHosts(t *testing.T) {
	nx := func(method, u string) rec.Request {
		q := req(1, method, u, 502, "", nil)
		q.Lookup = rec.LookupNoSuchHost
		return q
	}
	legacy := req(2, "CONNECT", "https://docs2.vendor.test:443", 502, "", nil)
	failed := nx("CONNECT", "https://slow.vendor.test:443")
	failed.Lookup = rec.LookupFailed
	filtered := req(3, "CONNECT", "https://intranet.vendor.test:443", 502, "", nil)
	filtered.Refused = rec.RefusedAddress
	dial := req(4, "GET", "https://down.vendor.test/v1/x", 502, `{"error":{"code":"upstream_error","message":"could not connect to down.vendor.test"}}`, nil)
	fetch := nx("GET", "http://fetched.vendor.test/guide") // the harness's fetch tool: counted
	fetch.Source = "harness"
	own := nx("CONNECT", "https://telemetry.vendor.test:443") // the harness's own traffic: not
	own.Harness = true
	prepare := nx("GET", "https://seed.vendor.test/")
	prepare.Source = "prepare"
	r := rec.Record{Requests: []rec.Request{
		nx("CONNECT", "https://SearchAPI-prod.vendor.test:443"),
		nx("GET", "http://searchapi-prod.vendor.test/v1/q"), // twice: named once
		legacy, failed, filtered, dial, fetch, own, prepare,
		nx("CONNECT", "https://api.vendor-lookalike.test:443"),
		nx("CONNECT", "https://registry.npmjs.example:443"),
	}, Lookups: []rec.Lookup{
		// Names a client looked up itself: the sandbox's DNS answered NXDOMAIN for the missing ones.
		{Event: rec.Event{Source: "shell"}, Name: "Sandbox.Guessed.vendor.test", Result: rec.LookupNoSuchHost},
		{Event: rec.Event{Source: "shell"}, Name: "api.vendor.test", Result: "found"},
		{Event: rec.Event{Source: "shell"}, Name: "private.vendor.test", Result: "filtered"},
		{Event: rec.Event{Source: "shell"}, Name: "slow2.vendor.test", Result: rec.LookupFailed},
		{Event: rec.Event{Source: "prepare"}, Name: "seed2.vendor.test", Result: rec.LookupNoSuchHost},
		{Event: rec.Event{Source: "browser"}, Name: "cdn.vendor.test", Result: rec.LookupNoSuchHost},
	}}
	var got []string
	judgeRec(t, r, func(rr *sax.Record) { got = checks.NoSuchHosts(rr, "vendor.test") })
	if want := []string{"docs2.vendor.test", "fetched.vendor.test", "sandbox.guessed.vendor.test", "searchapi-prod.vendor.test"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	judgeRec(t, r, func(rr *sax.Record) { got = checks.NoSuchHosts(rr) })
	if got != nil {
		t.Errorf("no domains: %v", got)
	}
}

// AuthErrorBodies reads a keyless run's 2xx answers to requests that carried the key's placeholder
// whose JSON body reads as an error: the first per endpoint, with a short excerpt of the recorded
// body.
func TestAuthErrorBodies(t *testing.T) {
	keyless := &rec.Keyless{Credentials: []string{"vendor"}, Cap: 5}
	auth := map[string][]string{"Authorization": {"Bearer " + phKey}}
	ok := func(at int, u, body string, h map[string][]string) rec.Request {
		q := req(time.Duration(at), "GET", u, 200, "", h)
		q.RespBody = []byte(body)
		return q
	}
	cases := []struct {
		name, body string
		want       bool
	}{
		{"nested status error", `{"status":{"error":"yes","message":"Authentication failed"}}`, true},
		{"nested fail", `{"response":{"status":"fail","code":"4011","message":"Invalid API Token"}}`, true},
		{"error and success false", `{"error":"Invalid API Key","success":false}`, true},
		{"numeric error", `{"error":101,"message":"Authorization failed"}`, true},
		{"errors list", `{"errors":[{"code":"auth"}]}`, true},
		{"message only", `{"Note":"x","Information":"Unauthorized: invalid api key"}`, false},
		{"message under message", `{"message":"Invalid API key provided"}`, true},
		{"ok false", `{"ok":false}`, true},
		{"null error", `{"error":null,"data":[1]}`, false},
		{"empty errors", `{"errors":[],"data":[1]}`, false},
		{"error no", `{"error":"no","data":[1]}`, false},
		{"status ok", `{"status":"ok","data":[1]}`, false},
		{"success true", `{"success":true,"items":[]}`, false},
		{"a token field", `{"next_page_token":"abc","items":[]}`, false},
		{"array", `[{"error":"x"}]`, false},
		{"not json", `Invalid API key`, false},
		{"cut", `{"error":"Invalid API Key","succ`, false},
		{"deeper", `{"a":{"b":{"error":"x"}}}`, false},
		{"json-rpc", `{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"Invalid params"}}`, false},
		{"a domain object", `{"job":{"status":"failed","error":"timeout"}}`, false},
		{"a count", `{"stats":{"errors":{"5xx":3}}}`, false},
		{"code 401", `{"code":401,"message":"Missing API key"}`, true},
		{"status string 403", `{"statusCode":"403"}`, true},
		{"camel case", `{"Success":false,"Message":"x"}`, true},
		{"unauthenticated", `{"Message":"Unauthenticated."}`, true},
		{"data object", `{"data":{"status":"failed","error":"timeout"}}`, false},
		{"meta envelope", `{"meta":{"success":false}}`, true},
	}
	for _, c := range cases {
		r := rec.Record{Placeholders: map[string]string{"vendor/key": phKey}, Keyless: keyless,
			Requests: []rec.Request{ok(1, "https://api.vendor.test/v1/status", c.body, auth)}}
		var got []checks.AuthErrorBody
		judgeRec(t, r, func(rr *sax.Record) { got = checks.AuthErrorBodies(rr, vendorCred) })
		if (len(got) == 1) != c.want {
			t.Errorf("%s: %+v", c.name, got)
		}
	}

	body := `{"error":"Invalid API Key",` + "\n\t" + `"success":false,"detail":"` + strings.Repeat("x", 300) + `"}`
	gql := ok(5, "https://api.vendor.test/graphql", `{"errors":[{"message":"Unauthorized"}]}`, auth)
	gql.Method, gql.Body = "POST", []byte(`{"query":"{ me { id } }"}`)
	gql.Header = map[string][]string{"Authorization": {"Bearer " + phKey}, "Content-Type": {"application/json"}}
	blocked := ok(6, "https://api.vendor.test/v1/blocked", `{"error":"x"}`, auth)
	blocked.Blocked = "account"
	notOK := ok(7, "https://api.vendor.test/v1/denied", `{"error":"Invalid API Key"}`, auth)
	notOK.Status = 401
	r := rec.Record{Placeholders: map[string]string{"vendor/key": phKey}, Keyless: keyless, Requests: []rec.Request{
		ok(1, "https://api.vendor.test/v1/items/123", body, auth),
		ok(2, "https://api.vendor.test/v1/items/456", `{"error":"second"}`, auth), // the same endpoint: the first kept
		ok(3, "https://api.vendor.test/v1/public", `{"error":"x"}`, nil),          // no placeholder
		ok(4, "https://api.vendor.test/v1/q?apikey="+phKey, `{"status":"error"}`, nil),
		gql, blocked, notOK,
		ok(8, "https://other.vendor.test/v1/x", `{"error":"x"}`, auth), // outside the credential's scope
	}}
	var got []checks.AuthErrorBody
	judgeRec(t, r, func(rr *sax.Record) { got = checks.AuthErrorBodies(rr, vendorCred) })
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	if got[0].Endpoint != "GET /v1/items/{id}" || got[0].Host != "api.vendor.test" || got[0].Status != 200 {
		t.Errorf("first: %+v", got[0])
	}
	if ex := got[0].Excerpt; len(ex) > 512 || !strings.HasPrefix(ex, `{"error":"Invalid API Key", "success":false,`) || strings.ContainsAny(ex, "\n\t") {
		t.Errorf("excerpt %q", ex)
	}
	if got[1].Endpoint != "GET /v1/q" {
		t.Errorf("second: %+v", got[1])
	}

	// A keyed run: a 2xx there may be the API's real answer.
	r.Keyless = nil
	judgeRec(t, r, func(rr *sax.Record) { got = checks.AuthErrorBodies(rr, vendorCred) })
	if got != nil {
		t.Errorf("keyed: %+v", got)
	}
}

// A JSON-RPC request answered 2xx with a JSON-RPC error in an auth failure's words is an auth error in a 2xx (MCP's
// HTTP transport answers 401): one message, a batch, or an event stream (data lines joined per event). Other JSON-RPC
// errors, a result, and a JSON-RPC-shaped answer to a request that isn't JSON-RPC don't count.
func TestAuthErrorBodiesJSONRPC(t *testing.T) {
	keyless := &rec.Keyless{Credentials: []string{"vendor"}, Cap: 5}
	const call = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	for _, c := range []struct {
		name, reqBody, body string
		want                bool
	}{
		{"auth error", call, `{"jsonrpc":"2.0","id":1,"error":{"code":-32002,"message":"Invalid API key"}}`, true},
		{"authentication required", call, `{"jsonrpc":"2.0","id":1,"error":{"code":-32001,"message":"Authentication required"}}`, true},
		{"batch", `[` + call + `]`, `[{"jsonrpc":"2.0","id":1,"error":{"code":-32002,"message":"Unauthorized"}}]`, true},
		{"event stream", call, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\ndata: \"error\":{\"code\":-32002,\"message\":\"Invalid API key\"}}\n\n", true},
		{"no id", call, `{"jsonrpc":"2.0","error":{"code":-32002,"message":"Invalid API key"}}`, false},
		{"another error", call, `{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"Invalid params"}}`, false},
		{"a result", call, `{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`, false},
		{"not a JSON-RPC request", `{"q":"x"}`, `{"jsonrpc":"2.0","id":1,"error":{"code":-32002,"message":"Invalid API key"}}`, false},
	} {
		q := req(time.Duration(1), "POST", "https://api.vendor.test/mcp", 200, c.reqBody, map[string][]string{"Authorization": {"Bearer " + phKey}})
		q.RespBody = []byte(c.body)
		r := rec.Record{Placeholders: map[string]string{"vendor/key": phKey}, Keyless: keyless, Requests: []rec.Request{q}}
		var got []checks.AuthErrorBody
		var out string
		judgeRec(t, r, func(rr *sax.Record) {
			got = checks.AuthErrorBodies(rr, vendorCred)
			out = checks.KeylessOutcome(rr, vendorCred)
		})
		if (len(got) == 1) != c.want || c.want && !got[0].JSONRPC {
			t.Errorf("%s: %+v", c.name, got)
		}
		if c.want && out == checks.OutcomeWorked {
			t.Errorf("%s: keyless outcome %q, the key was turned down", c.name, out)
		}
	}
}
