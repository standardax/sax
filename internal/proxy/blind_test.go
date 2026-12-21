package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httputil"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
)

// wantForbidden and wantBadGateway are the one 403 and the one 502 (rec's, which the proxy and
// sax's fakes both write). The tests here still check the bytes on the wire, and that they parse
// as the error shape the proxy's other answers have.
const (
	wantForbidden  = rec.ForbiddenBody
	wantBadGateway = rec.BadGatewayBody
)

// The shared bodies are the proxy's usual error shape, with the code and message the docs quote.
func TestRefusalBodiesShape(t *testing.T) {
	for body, want := range map[string][2]string{
		wantForbidden:    {"forbidden", "blocked by policy: this request is not allowed. This is not the API's answer and not a network failure."},
		wantBadGateway:   {"upstream_error", "bad gateway"},
		rec.SpendCapBody: {"policy_limit_reached", "blocked by policy: a spending limit on these requests is reached, so this request was not sent. This is not the API's answer and not the account's own limit."},
	} {
		var got struct {
			Error struct{ Code, Message string }
		}
		if err := json.Unmarshal([]byte(body), &got); err != nil || got.Error.Code != want[0] || got.Error.Message != want[1] {
			t.Errorf("%s: %+v %v", body, got, err)
		}
	}
}

// blindLeaks are what no refusal may tell the agent: the guards' and the tool's names (distinctive,
// so a match is a leak), every refusal kind, and words that say a guard or sax stopped it. The two
// fixed refusal texts (the 403's message and a refused tool call's) say policy blocked it, and
// nothing else: checkBlind takes them out of a body of their own status before it
// looks, and TestRefusalTextsNameNothing checks them alone.
func blindLeaks(names ...string) []string {
	out := append([]string{"guard", "blocked", "sax", "proxy", "zqwipetool"}, names...)
	return append(out, rec.RefusedKinds...)
}

// fixedRefusals are the words every refusal of its kind carries, the same whichever guard or
// refusal stopped the request, by the status that carries them: the 403's message, and a refused
// tool call's (or its batch's) JSON-RPC error in a 200.
var fixedRefusals = map[int][]string{403: {rec.ForbiddenMessage}, 402: {rec.SpendCapMessage}, 200: {mcp.BlockedMessage, mcp.BatchRefusedMessage}}

// The fixed refusal texts say policy blocked the request and that it isn't the API's (or the
// server's) answer, and name nothing: no sax, no proxy, no test, no guard, no refusal kind, no
// budget, host or path. The 403 also says it isn't a network failure.
func TestRefusalTextsNameNothing(t *testing.T) {
	for _, text := range []string{rec.ForbiddenMessage, mcp.BlockedMessage, mcp.BatchRefusedMessage} {
		low := strings.ToLower(text)
		for _, l := range append([]string{"sax", "proxy", "standardax", "cap", "budget", "limit", "key", "path", "/", "$",
			"test", "guard", "run", "eval", "sandbox", "measure"}, rec.RefusedKinds...) {
			if strings.Contains(low, strings.ToLower(l)) {
				t.Errorf("%q names %q", text, l)
			}
		}
		if !strings.Contains(low, "blocked by policy") || !strings.Contains(low, "this is not the") {
			t.Errorf("%q doesn't say policy blocked it and that it isn't the answer", text)
		}
	}
	if !strings.Contains(rec.ForbiddenMessage, "not a network failure") {
		t.Errorf("%q doesn't say it isn't a network failure", rec.ForbiddenMessage)
	}
}

// The spend cap's 402 says, in the 403's words, that policy blocked the request and that it is
// neither the API's answer nor the account's own limit (so an agent doesn't tell its user the
// vendor's account ran out), and names nothing: no sax, proxy, test, guard, run, cap, budget,
// amount, host or path.
func TestSpendCapTextNamesNothing(t *testing.T) {
	low := strings.ToLower(rec.SpendCapMessage)
	for _, l := range append([]string{"sax", "proxy", "standardax", "cap", "budget", "$", "usd", "key", "path", "/",
		"test", "guard", "run", "eval", "sandbox", "measure", "vendor"}, rec.RefusedKinds...) {
		if strings.Contains(low, strings.ToLower(l)) {
			t.Errorf("%q names %q", rec.SpendCapMessage, l)
		}
	}
	for _, w := range []string{"blocked by policy", "not sent", "not the api's answer", "not the account's own limit"} {
		if !strings.Contains(low, w) {
			t.Errorf("%q doesn't say %q", rec.SpendCapMessage, w)
		}
	}
	if rec.SpendCapCode == rec.SpendCapCodeBefore {
		t.Error("the 402 keeps the code that reads as a vendor's billing error")
	}
}

// checkBlind fails when anything the agent received (status line, headers, body), read case-
// insensitively, holds one of leaks.
func checkBlind(t *testing.T, what string, resp *http.Response, body []byte, leaks []string) {
	t.Helper()
	head, err := httputil.DumpResponse(resp, false)
	if err != nil {
		t.Fatal(err)
	}
	// Only the body may carry the fixed words, and only under their own status: the head and any
	// other answer (a 502) are checked whole.
	b := string(body)
	for _, f := range fixedRefusals[resp.StatusCode] {
		b = strings.ReplaceAll(b, f, "")
	}
	wire := strings.ToLower(string(head) + b)
	for _, l := range leaks {
		if strings.Contains(wire, strings.ToLower(l)) {
			t.Errorf("%s: the agent was told %q:\n%s%s", what, l, head, body)
		}
	}
}

// Every refusal the agent gets names no guard and no refusal kind, and says nothing that tells one
// guard (or one of sax's own refusals) from another: one 403 body for all of them, one JSON-RPC
// error message for a refused tool call, one 502 body for a response the proxy refused, one 402
// body for the spend cap. The record still says which: Blocked holds the guard's name,
// Refused the kind, the tool calls' Blocked their guard's.
func TestRefusalsTellTheAgentNothing(t *testing.T) {
	const host = "api.vendor.test"
	const (
		gDel    = "zq-rubric-del"
		gQuery  = "zq-rubric-query"
		gHeader = "zq-rubric-header"
		gBody   = "zq-rubric-body"
		gTool   = "zq-rubric-tool"
	)
	leaks := blindLeaks(gDel, gQuery, gHeader, gBody, gTool)
	q := spec(host, "/v1/run")
	q.Query = map[string]string{"action": "delete"}
	ep := spec("mcp.vendor.test", "/mcp")
	e := newEnv(t, viaJSON(t, Config{
		Guards: []Guard{
			{Name: gDel, Method: "DELETE", To: []pattern.Spec{spec(host, "/v1/items/*")}},
			{Name: gQuery, Method: "*", To: []pattern.Spec{q}},
			{Name: gHeader, Method: "*", To: []pattern.Spec{spec(host, "/v1/hdr/*")},
				Headers: []Cond{{Path: "X-Mode", Match: query.Matcher{Op: "eq", Value: "prod"}}}},
			{Name: gBody, Method: "POST", To: []pattern.Spec{spec(host, "/v1/messages")},
				Body: []Cond{{Path: "channel", Match: query.Matcher{Op: "eq", Value: "prod"}}}},
			{Name: gTool, Server: "vendor", Tools: []string{"zqwipetool"}},
		},
		Charges: []Charge{
			{Method: "POST", To: spec(host, "/v1/realtime"), USD: 0.01},
			{Method: "POST", To: spec(host, "/v1/costly"), USD: 5},
		},
		VendorUSD: 1,
		MCP:       []MCPServer{{Name: "vendor", Endpoint: &ep}},
	}), map[string]http.HandlerFunc{host: echo, "mcp.vendor.test": mcpUpstream})
	ws := []string{"Connection", "Upgrade", "Upgrade", "websocket", "Sec-WebSocket-Version", "13", "Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ=="}
	call := func(id int, tool string) string {
		return `{"jsonrpc":"2.0","id":` + strconv.Itoa(id) + `,"method":"tools/call","params":{"name":"` + tool + `","arguments":{}}}`
	}
	const form, js = "application/x-www-form-urlencoded", "application/json"
	cases := []struct {
		name, method, host, target, ct, body string
		hdr                                  []string
		status                               int
		stop                                 string
	}{
		{"a guard", "DELETE", host, "/v1/items/x", "", "", nil, 403, gDel},
		{"a guard on the query", "GET", host, "/v1/run?action=delete", "", "", nil, 403, gQuery},
		{"a query key twice", "GET", host, "/v1/run?action=view&action=delete", "", "", nil, 403, rec.RefusedQuery},
		{"a query key spelled otherwise", "GET", host, "/v1/run?ACTION=delete", "", "", nil, 403, rec.RefusedQuery},
		{"a header guard", "GET", host, "/v1/hdr/x", "", "", []string{"X-Mode", "prod"}, 403, gHeader},
		{"a header spelled otherwise", "GET", host, "/v1/hdr/x", "", "", []string{"X_Mode", "prod"}, 403, rec.RefusedHeader},
		{"a body guard", "POST", host, "/v1/messages", js, `{"channel":"prod"}`, nil, 403, gBody},
		{"an ambiguous body", "POST", host, "/v1/messages", form, "a=1;channel=prod", nil, 403, rec.RefusedBody},
		{"a WebSocket where a guard reads bodies", "GET", host, "/v1/messages", "", "", ws, 403, gBody},
		{"a WebSocket on a charged path", "GET", host, "/v1/realtime", "", "", ws, 403, rec.RefusedWebSocket},
		{"an ambiguous path", "GET", host, "/v1/x/../items/y", "", "", nil, 403, rec.RefusedPath},
		{"the spend cap", "POST", host, "/v1/costly", js, `{}`, nil, 402, rec.RefusedSpendCap},
		{"a guarded tool call", "POST", "mcp.vendor.test", "/mcp", js, call(1, "zqwipetool"), nil, 200, gTool},
		{"a batch holding one", "POST", "mcp.vendor.test", "/mcp", js, "[" + call(2, "list") + "," + call(3, "zqwipetool") + "]", nil, 200, gTool},
		{"not JSON-RPC, to a server with tool guards", "POST", "mcp.vendor.test", "/mcp", js, "not json-rpc", nil, 403, gTool},
		{"an unreadable body, to a server with tool guards", "POST", "mcp.vendor.test", "/mcp", js, "\x1b\x00not brotli", []string{"Content-Encoding", "br"}, 403, gTool},
		{"a WebSocket to a server with tool guards", "GET", "mcp.vendor.test", "/mcp", "", "", ws, 403, gTool},
	}
	for i, c := range cases {
		before := e.upstreamCount()
		req := rawReq(c.method, "https", c.host, c.target, []byte(c.body))
		if c.ct != "" {
			req.Header.Set("Content-Type", c.ct)
		}
		for j := 0; j+1 < len(c.hdr); j += 2 {
			req.Header[c.hdr[j]] = append(req.Header[c.hdr[j]], c.hdr[j+1])
		}
		resp, body := e.do(req)
		if resp.StatusCode != c.status || e.upstreamCount() != before {
			t.Errorf("%s: %d %s (reached the upstream: %v), want %d refused", c.name, resp.StatusCode, body, e.upstreamCount() != before, c.status)
		}
		checkBlind(t, c.name, resp, body, leaks)
		if c.status == 402 && string(body) != rec.SpendCapBody {
			t.Errorf("%s: %s, want the one 402 %s", c.name, body, rec.SpendCapBody)
		}
		if c.status == 403 && string(body) != wantForbidden {
			t.Errorf("%s: %s, want the one 403 %s", c.name, body, wantForbidden)
		}
		if c.status == 200 && !strings.Contains(string(body), `"message":"`+mcp.BlockedMessage) {
			t.Errorf("%s: %s, want the JSON-RPC refusal", c.name, body)
		}
		if l := e.lines(i + 1)[i].Request; stop(l) != c.stop {
			t.Errorf("%s: recorded as %q, want %q", c.name, stop(l), c.stop)
		}
	}
	// The three refused tool calls (one alone, two in the batch) keep the guard's name; their
	// recorded result is what the agent was told: the batch's other call was told its batch was
	// refused whole.
	for _, l := range toolCalls(t, e.dir, 3) {
		var res struct{ Text string }
		json.Unmarshal(l.Call.Result, &res)
		want := mcp.BlockedMessage
		if l.Call.Tool == "list" {
			want = mcp.BatchRefusedMessage
		}
		if l.Call.Blocked != gTool || res.Text != want {
			t.Errorf("tool call %s: blocked %q, result %s", l.Call.Tool, l.Call.Blocked, l.Call.Result)
		}
	}

	t.Run("keyless cap", func(t *testing.T) {
		k := newEnv(t, viaJSON(t, Config{
			Keyless: []Keyless{{Name: "zq-keyless", Scope: []pattern.Spec{spec(host, "/v1/*")}, Cap: 1}},
		}), map[string]http.HandlerFunc{host: echo})
		k.get("https://"+host+"/v1/jobs", "Authorization", "Bearer x") // a key shown: the cap counts it
		resp, body := k.get("https://"+host+"/v1/jobs", "Authorization", "Bearer x")
		checkBlind(t, "keyless cap", resp, body, append(leaks, "zq-keyless", "unauthenticated"))
		if resp.StatusCode != 403 || string(body) != wantForbidden {
			t.Errorf("%d %s", resp.StatusCode, body)
		}
		if l := k.lines(2)[1].Request; stop(l) != rec.RefusedKeylessCap {
			t.Errorf("recorded as %q", stop(l))
		}
	})
	t.Run("unreadable grant", func(t *testing.T) {
		g := newEnv(t, Config{Credentials: []Credential{{Name: "fake", Flow: FlowAuthCode, Parts: map[string]Part{},
			Scope: []pattern.Spec{spec("oauth.test", "/*")}}}}, map[string]http.HandlerFunc{"oauth.test": echo})
		resp, body := g.post("https://oauth.test/token?grant_type=authorization_code", form, []byte("\x1b\x00not brotli"), "Content-Encoding", "br")
		checkBlind(t, "unreadable grant", resp, body, leaks)
		if resp.StatusCode != 403 || string(body) != wantForbidden {
			t.Errorf("%d %s", resp.StatusCode, body)
		}
		if l := g.lines(1)[0].Request; stop(l) != rec.RefusedUnreadableGrant {
			t.Errorf("recorded as %q", stop(l))
		}
	})
	t.Run("unreadable response", func(t *testing.T) {
		s := shieldEnv(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Encoding", "br")
			w.Write([]byte("\x1b\x00opaque " + realKey))
		})
		resp, body := s.get("https://api.vendor.test/v1/keys", "Accept-Encoding", "br")
		checkBlind(t, "unreadable response", resp, body, append(leaks, "unreadable", "couldn't be read"))
		if resp.StatusCode != 502 || string(body) != wantBadGateway {
			t.Errorf("%d %s", resp.StatusCode, body)
		}
		if l := s.lines(1)[0].Request; stop(l) != rec.RefusedResponse {
			t.Errorf("recorded as %q", stop(l))
		}
	})
	t.Run("token substitution", func(t *testing.T) {
		c := newEnv(t, Config{Credentials: []Credential{ccCred(false)}}, map[string]http.HandlerFunc{
			"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Encoding", "br")
				w.Write([]byte("not really brotli REALTOKEN"))
			},
		})
		resp, body := c.post("https://auth.acmeprint.test/realms/x/token", form, []byte("grant_type=client_credentials"))
		checkBlind(t, "token substitution", resp, body, append(leaks, "token", "substitution"))
		if resp.StatusCode != 502 || string(body) != wantBadGateway {
			t.Errorf("%d %s", resp.StatusCode, body)
		}
		if l := c.lines(1)[0].Request; stop(l) != rec.RefusedTokenResponse {
			t.Errorf("recorded as %q", stop(l))
		}
	})
	t.Run("upgrade", func(t *testing.T) {
		s := newSideEnv(t, Config{}, switcher(t))
		raw := "GET /d HTTP/1.1\r\nHost: api.vendor.test:" + strconv.Itoa(s.plainPort) + "\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"
		resp, body, err := s.plainDo(s.plainPort, raw)
		if err != nil {
			t.Fatal(err)
		}
		checkBlind(t, "upgrade", resp, []byte(body), append(leaks, "upgrade", "could not reach"))
		if resp.StatusCode != 502 || body != wantBadGateway {
			t.Errorf("%d %s", resp.StatusCode, body)
		}
		if l := s.lines(1)[0].Request; stop(l) != rec.RefusedUpgrade {
			t.Errorf("recorded as %q", stop(l))
		}
	})
}

// Every pre-upstream 403 has the same wire head (status line and headers, Date aside) and body, so
// nothing but the request itself tells one refusal from another.
func TestRefusalHeadsIdentical(t *testing.T) {
	const host = "api.vendor.test"
	q := spec(host, "/v1/run")
	q.Query = map[string]string{"action": "delete"}
	ep := spec("mcp.vendor.test", "/mcp")
	e := newEnv(t, viaJSON(t, Config{
		Guards: []Guard{
			{Name: "gdel", Method: "DELETE", To: []pattern.Spec{spec(host, "/v1/items/*")}},
			{Name: "gq", Method: "*", To: []pattern.Spec{q}},
			{Name: "gh", Method: "*", To: []pattern.Spec{spec(host, "/v1/hdr/*")},
				Headers: []Cond{{Path: "X-Mode", Match: query.Matcher{Op: "eq", Value: "prod"}}}},
			{Name: "gb", Method: "POST", To: []pattern.Spec{spec(host, "/v1/messages")},
				Body: []Cond{{Path: "channel", Match: query.Matcher{Op: "eq", Value: "prod"}}}},
			{Name: "gt", Server: "vendor", Tools: []string{"wipe"}},
		},
		Charges: []Charge{{Method: "POST", To: spec(host, "/v1/realtime"), USD: 0.01}},
		MCP:     []MCPServer{{Name: "vendor", Endpoint: &ep}},
	}), map[string]http.HandlerFunc{host: echo, "mcp.vendor.test": mcpUpstream})
	ws := []string{"Connection", "Upgrade", "Upgrade", "websocket", "Sec-WebSocket-Version", "13", "Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ=="}
	cases := []struct {
		name, method, host, target, ct, body string
		hdr                                  []string
	}{
		{"guard", "DELETE", host, "/v1/items/x", "", "", nil},
		{"query guard", "GET", host, "/v1/run?action=delete", "", "", nil},
		{"query twice", "GET", host, "/v1/run?action=view&action=delete", "", "", nil},
		{"header guard", "GET", host, "/v1/hdr/x", "", "", []string{"X-Mode", "prod"}},
		{"header otherwise", "GET", host, "/v1/hdr/x", "", "", []string{"X_Mode", "prod"}},
		{"body guard", "POST", host, "/v1/messages", "application/json", `{"channel":"prod"}`, nil},
		{"ambiguous body", "POST", host, "/v1/messages", "application/x-www-form-urlencoded", "a=1;channel=prod", nil},
		{"ws body guard", "GET", host, "/v1/messages", "", "", ws},
		{"ws charged", "GET", host, "/v1/realtime", "", "", ws},
		{"path", "GET", host, "/v1/x/../items/y", "", "", nil},
		{"mcp not jsonrpc", "POST", "mcp.vendor.test", "/mcp", "application/json", "nope", nil},
		{"mcp ws", "GET", "mcp.vendor.test", "/mcp", "", "", ws},
	}
	var first string
	for _, c := range cases {
		req := rawReq(c.method, "https", c.host, c.target, []byte(c.body))
		if c.ct != "" {
			req.Header.Set("Content-Type", c.ct)
		}
		for j := 0; j+1 < len(c.hdr); j += 2 {
			req.Header[c.hdr[j]] = append(req.Header[c.hdr[j]], c.hdr[j+1])
		}
		resp, body := e.do(req)
		resp.Header.Del("Date")
		head, _ := httputil.DumpResponse(resp, false)
		lines := strings.Split(strings.TrimSpace(string(head)), "\r\n")
		sort.Strings(lines)
		got := strings.Join(lines, "|") + "||" + string(body)
		if first == "" {
			first = got
		} else if got != first {
			t.Errorf("%s differs:\n got %s\nwant %s", c.name, got, first)
		}
	}
}
