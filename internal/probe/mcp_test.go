package probe

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/mcptool"
)

// On 2026-07-28 the probe asks server/discover first, with the version and capabilities in _meta
// and the MCP-Protocol-Version and Mcp-Method headers, and lists the tools statelessly: no
// session, no initialize, no notifications/initialized.
func TestMCPDiscoverFirstStateless(t *testing.T) {
	s := &site{mcp: "ok"}
	rs, _ := probeSite(t, s, true)
	want(t, rs, "mcp-handshake", Pass)
	want(t, rs, "mcp-resulttype", Pass)
	want(t, rs, "mcp-tool-schema", Pass)
	for _, id := range []string{"mcp-tool-metadata", "mcp-tool-list", "mcp-tool-catch-all", "mcp-tool-injection"} {
		want(t, rs, id, Fact)
	}
	if !strings.Contains(rs["mcp-tool-list"].Summary, "3 tools on 1 page") || !strings.Contains(strings.Join(rs["mcp-tool-list"].Details, " "), "same order") {
		t.Errorf("list: %+v", rs["mcp-tool-list"])
	}
	first := s.mcpPosts[0]
	if first.method != "server/discover" || first.proto != MCPNew || first.mcpMethod != "server/discover" || !first.meta {
		t.Errorf("first MCP request: %+v", first)
	}
	var lists int
	for _, p := range s.mcpPosts {
		switch p.method {
		case "tools/list":
			lists++
			if p.proto != MCPNew || p.mcpMethod != "tools/list" || !p.meta || p.session != "" {
				t.Errorf("a 2026-07-28 tools/list: %+v", p)
			}
		case "notifications/initialized":
			t.Errorf("a stateless listing sent %+v", p)
		case "initialize":
			if p.mcpMethod != "" {
				t.Errorf("a handshake-era initialize carries Mcp-Method: %+v", p)
			}
		}
	}
	if lists != 2 {
		t.Errorf("%d tools/list requests: the list, then its first page again", lists)
	}
}

// A server without server/discover gets the handshake-era fallback, initialize offering
// 2025-11-25, and is listed on its session after notifications/initialized. mcp-resulttype
// doesn't apply.
func TestMCPLegacyFallback(t *testing.T) {
	s := &site{mcp: "legacy"}
	rs, _ := probeSite(t, s, true)
	want(t, rs, "mcp-handshake", Pass)
	want(t, rs, "mcp-tool-schema", Pass)
	if _, ok := rs["mcp-resulttype"]; ok {
		t.Error("mcp-resulttype judged on a server that doesn't speak 2026-07-28")
	}
	var methods []string
	for _, p := range s.mcpPosts {
		methods = append(methods, p.method+"@"+p.proto)
		if p.method == "tools/list" && (p.session != "s1" || p.meta) {
			t.Errorf("a handshake-era tools/list: %+v", p)
		}
	}
	if got := strings.Join(methods, " "); !strings.HasPrefix(got, "server/discover@2026-07-28 initialize@ initialize@ notifications/initialized@") {
		t.Errorf("requests: %s", got)
	}
	if !strings.Contains(rs["mcp-handshake"].Summary, "initialize offering 2025-11-25 → answers 2025-11-25") {
		t.Errorf("handshake: %s", rs["mcp-handshake"].Summary)
	}
}

// A 2026-07-28 result without resultType "complete" is a hard blocker: on server/discover, or on
// a tools/list page.
func TestMCPResultTypeMissing(t *testing.T) {
	rs, _ := probeSite(t, &site{mcp: "ok", mcpNoType: true}, true)
	r := want(t, rs, "mcp-resulttype", Fail)
	if !r.Hard || !strings.Contains(r.Summary, "server/discover") || len(r.Evidence) == 0 {
		t.Errorf("resulttype: %+v", r)
	}
}

// Paging: every page read by nextCursor; a repeated cursor and the page cap stop the list as
// partial, which passes nothing.
func TestMCPPaging(t *testing.T) {
	var many []string
	for i := range 12 {
		many = append(many, `{"name":"widget_`+string(rune('a'+i))+`","inputSchema":{"type":"object"}}`)
	}
	list := "[" + strings.Join(many, ",") + "]"
	rs, _ := probeSite(t, &site{mcp: "ok", mcpTools: list, mcpPageSize: 4}, true)
	want(t, rs, "mcp-tool-schema", Pass)
	if r := rs["mcp-tool-list"]; !strings.Contains(r.Summary, "12 tools on 3 pages") {
		t.Errorf("3 pages: %+v", r)
	}
	if !strings.Contains(rs["listing_keyless"].Summary, "12 tools") {
		t.Errorf("listing: %s", rs["listing_keyless"].Summary)
	}

	rs, _ = probeSite(t, &site{mcp: "ok", mcpTools: list, mcpPageSize: 4, mcpRepeat: true}, true)
	if r := want(t, rs, "mcp-tool-schema", NotSettled); !strings.Contains(r.Summary, "cursor again") {
		t.Errorf("repeated cursor: %+v", r)
	}

	s := &site{mcp: "ok", mcpTools: list, mcpPageSize: 1}
	rs, _ = probeSite(t, s, true)
	if r := want(t, rs, "mcp-tool-schema", NotSettled); !strings.Contains(r.Summary, "still more after 10 pages") {
		t.Errorf("page cap: %+v", r)
	}
	if s.mcpLists != mcptool.MaxPages {
		t.Errorf("%d pages read past the cap of %d", s.mcpLists, mcptool.MaxPages)
	}
	if r := rs["mcp-tool-list"]; !strings.Contains(strings.Join(r.Details, " "), "list truncated") {
		t.Errorf("truncation not said: %+v", r)
	}
}

// A sign-in wall reads as not tested, never a pass: on the first page no tool check is run (and
// OAuth discovery reads the 401); on a later page the list is partial.
func TestMCPToolsSignIn(t *testing.T) {
	rs, _ := probeSite(t, &site{mcp: "ok", mcpPageAuth: 1}, true)
	for _, id := range []string{"mcp-tool-schema", "mcp-tool-metadata", "mcp-tool-list", "mcp-tool-catch-all", "mcp-tool-injection"} {
		if _, ok := rs[id]; ok {
			t.Errorf("%s judged behind sign-in", id)
		}
	}
	if !strings.Contains(rs["listing_keyless"].Summary, "requires sign-in") {
		t.Errorf("listing: %s", rs["listing_keyless"].Summary)
	}
	want(t, rs, "mcp-oauth-metadata", Pass)
	if r := want(t, rs, "mcp-resulttype", Pass); !strings.Contains(r.Summary, "only server/discover") {
		t.Errorf("resulttype: %s", r.Summary)
	}
	// sax-check reads listing_keyless through ListingAsksSignIn, never by its wording.
	if !ListingAsksSignIn(rs["listing_keyless"]) {
		t.Errorf("ListingAsksSignIn misses %q", rs["listing_keyless"].Summary)
	}

	var many []string
	for i := range 6 {
		many = append(many, `{"name":"widget_`+string(rune('a'+i))+`","inputSchema":{"type":"object"}}`)
	}
	rs, _ = probeSite(t, &site{mcp: "ok", mcpTools: "[" + strings.Join(many, ",") + "]", mcpPageSize: 3, mcpPageAuth: 2}, true)
	if r := want(t, rs, "mcp-tool-schema", NotSettled); !strings.Contains(r.Summary, "page 2 asks for sign-in") {
		t.Errorf("sign-in on page 2: %+v", r)
	}
	if ListingAsksSignIn(rs["listing_keyless"]) {
		t.Errorf("a list read up to page 2's sign-in reads as no list: %q", rs["listing_keyless"].Summary)
	}
}

// A tool missing its required inputSchema fails the hard check; contradictory hints are a Fact.
func TestMCPBadToolsList(t *testing.T) {
	bad := `[{"name":"widget_get","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true,"destructiveHint":true}},{"name":"widget_create"}]`
	rs, _ := probeSite(t, &site{mcp: "ok", mcpTools: bad}, true)
	r := want(t, rs, "mcp-tool-schema", Fail)
	if !r.Hard || !strings.Contains(strings.Join(r.Details, " "), `"widget_create": no inputSchema`) {
		t.Errorf("schema: %+v", r)
	}
	m := want(t, rs, "mcp-tool-metadata", Fact)
	if !strings.Contains(strings.Join(m.Details, " "), "both readOnlyHint and destructiveHint true") {
		t.Errorf("metadata: %+v", m)
	}
}

// SSE answers are matched by id: a notification and a server request with the same id come
// first, and the response's data spans two lines.
func TestMCPSSEMatchedByID(t *testing.T) {
	rs, _ := probeSite(t, &site{mcp: "ok", mcpSSE: true}, true)
	want(t, rs, "mcp-handshake", Pass)
	want(t, rs, "mcp-resulttype", Pass)
	if r := want(t, rs, "mcp-tool-schema", Pass); !strings.Contains(r.Summary, "all 3 tools") {
		t.Errorf("schema: %+v", r)
	}
}

// A tools/list answer over the 4 MiB read cap is never parsed: there's no list to judge.
func TestMCPListOverReadCap(t *testing.T) {
	rs, _ := probeSite(t, &site{mcp: "ok", mcpBig: true}, true)
	if _, ok := rs["mcp-tool-schema"]; ok {
		t.Error("a list cut at the read cap was judged")
	}
	if !strings.Contains(rs["listing_keyless"].Summary, "over 4 MiB") {
		t.Errorf("listing: %s", rs["listing_keyless"].Summary)
	}
}

// A second listing in another order is reported.
func TestMCPOrder(t *testing.T) {
	rs, _ := probeSite(t, &site{mcp: "ok", mcpReorder: true}, true)
	if r := rs["mcp-tool-list"]; !strings.Contains(strings.Join(r.Details, " "), "another order") {
		t.Errorf("order: %+v", r)
	}
}

// A schema rejection of the newer versions next to sign-in on the older one stays Not settled,
// with the reason; sign-in on server/discover and on the older initialize passes.
func TestMixedHandshakeReason(t *testing.T) {
	rs, _ := probeSite(t, &site{mcp: "auth-old-error-new"}, true)
	r := want(t, rs, "mcp-handshake", NotSettled)
	for _, w := range []string{"server/discover offering 2026-07-28 → an error (422)", "initialize offering 2025-11-25 → an error (422)",
		"initialize offering 2025-06-18 → asks for sign-in (401)", "refused before sign-in", "can't be read without an account"} {
		if !strings.Contains(r.Summary, w) {
			t.Errorf("no %q in %s", w, r.Summary)
		}
	}
	rs, _ = probeSite(t, &site{mcp: "oauth"}, true)
	want(t, rs, "mcp-handshake", Pass)
}

// The probe sends at most MCPMaxRequests MCP POSTs in a run.
func TestMCPRequestCap(t *testing.T) {
	var many []string
	for i := range 30 {
		many = append(many, `{"name":"widget_`+string(rune('a'+i))+`","inputSchema":{"type":"object"}}`)
	}
	s := &site{mcp: "legacy", mcpTools: "[" + strings.Join(many, ",") + "]", mcpPageSize: 1}
	probeSite(t, s, true)
	if len(s.mcpPosts) > MCPMaxRequests {
		t.Errorf("%d MCP POSTs, over the cap of %d", len(s.mcpPosts), MCPMaxRequests)
	}
}

// The envelope sends only the MCP messages the probe needs: a known method with its own params,
// one object, no duplicate keys, no trailing data, a bounded body.
func TestEnvelopeMCPMessages(t *testing.T) {
	c := New(Options{PerHost: time.Millisecond})
	for name, body := range map[string]string{
		"tools/call":            `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"x"}}`,
		"an unknown params key": `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"cursor":"a","name":"x"}}`,
		"a foreign _meta key":   `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{"com.example/x":1}}}`,
		"a non-string cursor":   `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"cursor":{}}}`,
		"an unknown top key":    `{"jsonrpc":"2.0","id":1,"method":"tools/list","extra":1}`,
		"a duplicate key":       `{"jsonrpc":"2.0","id":1,"method":"tools/list","method":"tools/call"}`,
		"a nested duplicate":    `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"cursor":"a","cursor":"b"}}`,
		"trailing data":         `{"jsonrpc":"2.0","id":1,"method":"tools/list"}{"jsonrpc":"2.0","id":2,"method":"tools/call"}`,
		"a string id":           `{"jsonrpc":"2.0","id":"1","method":"tools/list"}`,
		"a null id":             `{"jsonrpc":"2.0","id":null,"method":"tools/list"}`,
		"a notification's id":   `{"jsonrpc":"2.0","id":1,"method":"notifications/initialized"}`,
		"params a list":         `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":[]}`,
		"a case-folded key":     `{"jsonrpc":"2.0","id":1,"Method":"tools/list"}`,
		"nested 17 deep":        `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/x":` + strings.Repeat(`{"a":`, 15) + `1` + strings.Repeat(`}`, 18),
		"a 17 KiB body":         `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"cursor":"` + strings.Repeat("a", 17<<10) + `"}}`,
	} {
		if r := c.Do(context.Background(), Request{Method: "POST", URL: "https://example.com/mcp", Body: []byte(body)}); r.Refused == "" {
			t.Errorf("%s: not refused", name)
		}
	}
	for _, body := range []string{
		string(rpcBody(1, "server/discover", map[string]any{"_meta": newMeta()})),
		string(rpcBody(2, "tools/list", map[string]any{"cursor": "c\"}\n", "_meta": newMeta()})),
		string(rpcBody(0, "notifications/initialized", nil)),
		string(rpcBody(1, "initialize", map[string]any{"protocolVersion": MCPOld, "capabilities": map[string]any{}, "clientInfo": clientInfo})),
	} {
		if _, err := mcpMessage([]byte(body)); err != nil {
			t.Errorf("%s refused: %v", body, err)
		}
	}
}

// rpcResponse takes only the response to the request's id: not a notification, not the server's
// own request with the same id, not a string id.
func TestRPCResponseMatchesID(t *testing.T) {
	for name, body := range map[string]string{
		"server request": `{"jsonrpc":"2.0","id":2,"method":"roots/list"}`,
		"string id":      `{"jsonrpc":"2.0","id":"2","result":{}}`,
		"other id":       `{"jsonrpc":"2.0","id":3,"result":{}}`,
		"no result":      `{"jsonrpc":"2.0","id":2}`,
	} {
		if m := rpcResponse([]byte(body), "2"); m != nil {
			t.Errorf("%s: matched %+v", name, m)
		}
	}
	sse := "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"roots/list\"}\n\ndata: {\"jsonrpc\":\"2.0\",\r\ndata: \"id\":2,\"result\":{\"tools\":[]}}\r\n\r\n"
	if m := rpcResponse([]byte(sse), "2"); m == nil || m.Result == nil {
		t.Errorf("SSE: %+v", m)
	}
	if m := rpcResponse([]byte(strings.ReplaceAll(sse, "\r\n", "\r")), "2"); m == nil || m.Result == nil {
		t.Errorf("SSE with CR line ends: %+v", m)
	}
}

// A server's versions are cleaned and capped in the summary, and an initialize answer naming a
// version that isn't published isn't taken (it would go back out as a header).
func TestMCPServerVersionsCleaned(t *testing.T) {
	if got := versionList([]string{"2026-07-28", "x\x1b[31m\ny", "a", "b", "c", "d", "e"}); got != "[2026-07-28 x[31m y a b c and 2 more]" {
		t.Errorf("versionList = %q", got)
	}
	if slices.Contains(knownVersions, "2026-07-28\r\nX: y") {
		t.Error("an unknown version accepted")
	}
}

// A server whose 2026-07-28 discovery answers without sign-in is listed, though the older
// initialize asks for sign-in; OAuth discovery still reads that 401.
func TestMCPStatelessListedDespiteOldSignIn(t *testing.T) {
	rs, _ := probeSite(t, &site{mcp: "ok", mcpOldAuth: true}, true)
	want(t, rs, "mcp-handshake", Pass)
	want(t, rs, "mcp-tool-schema", Pass)
	want(t, rs, "mcp-resulttype", Pass)
	want(t, rs, "mcp-oauth-metadata", Pass)
	if !strings.Contains(rs["listing_keyless"].Summary, "agents can list the tools") {
		t.Errorf("listing: %s", rs["listing_keyless"].Summary)
	}
}

// An HTTP 5xx is never a working handshake, whatever its body says: the MCP clients refuse a
// non-2xx before reading it, as sax's own bridge does.
func TestMCP5xxResultIsntAHandshake(t *testing.T) {
	rs, _ := probeSite(t, &site{mcp: "ok", mcp5xx: "handshake"}, true)
	r := rs["mcp-handshake"]
	if r.Status == Pass || !strings.Contains(r.Summary, "503") {
		t.Fatalf("a 503 handshake: %+v", r)
	}
	for _, id := range []string{"mcp-tool-schema", "mcp-tool-list"} {
		if _, ok := rs[id]; ok {
			t.Errorf("%s judged on a 503 handshake", id)
		}
	}
}

// A tools/list page answered 500 is no tool list, whatever its body holds.
func TestMCP5xxToolsPage(t *testing.T) {
	rs, _ := probeSite(t, &site{mcp: "ok", mcp5xx: "list"}, true)
	want(t, rs, "mcp-handshake", Pass)
	if _, ok := rs["mcp-tool-schema"]; ok {
		t.Error("a tool list read off a 500")
	}
	if !strings.Contains(rs["listing_keyless"].Summary, "answered 500 without a tool list") {
		t.Errorf("listing: %s", rs["listing_keyless"].Summary)
	}
}

// An answer is a JSON-RPC 2.0 message as the recorder and the bridge read it: "jsonrpc":"2.0", and
// no keys that collide case-folded.
func TestRPCAnswerNeedsJSONRPC20(t *testing.T) {
	for name, body := range map[string]string{
		"no jsonrpc":     `{"id":1,"result":{}}`,
		"jsonrpc 1.0":    `{"jsonrpc":"1.0","id":1,"result":{}}`,
		"case-folded id": `{"jsonrpc":"2.0","ID":2,"id":1,"result":{}}`,
	} {
		if m := rpcAnswer([]byte(body), "1"); m != nil {
			t.Errorf("%s: read as an answer: %+v", name, m)
		}
	}
	if m := rpcAnswer([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`), "1"); m == nil {
		t.Error("a proper answer wasn't read")
	}
	rs, _ := probeSite(t, &site{mcp: "ok", mcpNoVersion: true}, true)
	if r := rs["mcp-handshake"]; r.Status == Pass {
		t.Errorf("answers without jsonrpc passed the handshake: %+v", r)
	}
}

// The envelope's JSON reading: one object, no key twice in any object, nothing after it, and
// objects nested at most 16 deep (arrays count toward an object's depth).
func TestOneObjectNoDuplicates(t *testing.T) {
	nest := func(n int) string { return strings.Repeat(`{"a":`, n) + `1` + strings.Repeat(`}`, n) }
	for body, want := range map[string]string{
		`{"a":1}`:                          "",
		nest(17):                           "",
		nest(18):                           "nested too deep",
		`{"a":[[{"b":` + nest(15) + `}]]}`: "nested too deep",
		`{"a":1,"a":2}`:                    `the key "a" twice`,
		`{"a":{"b":1,"b":2}}`:              `the key "b" twice`,
		`{"a":1}{"b":2}`:                   "not one JSON object",
		`{"a":`:                            "not one JSON object",
		`[1]`:                              "not a JSON object",
		` `:                                "not a JSON object",
		`{"a":[[` + nest(14) + `]]}`:       "",
		`{"a":[[` + nest(15) + `]]}`:       "nested too deep",
		`{"a":` + strings.Repeat(`[`, 30) + strings.Repeat(`]`, 30) + `}`: "",
		"\f{}": "not a JSON object",
		"{}\f": "not one JSON object",
	} {
		err := oneObjectNoDuplicates([]byte(body))
		if got := ""; err != nil {
			got = err.Error()
			if got != want {
				t.Errorf("%.40s: %q, want %q", body, got, want)
			}
		} else if want != "" {
			t.Errorf("%.40s: accepted, want %q", body, want)
		}
	}
}

// A message nested exactly 16 deep under its object is sent; one deeper is refused by its depth
// alone (its _meta keys are the protocol's).
func TestEnvelopeDepthBoundary(t *testing.T) {
	meta := func(n int) []byte {
		return []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/x":` +
			strings.Repeat(`{"a":`, n) + `1` + strings.Repeat(`}`, n+3))
	}
	if _, err := mcpMessage(meta(14)); err != nil {
		t.Errorf("16 deep refused: %v", err)
	}
	if _, err := mcpMessage(meta(15)); err == nil || !strings.Contains(err.Error(), "nested too deep") {
		t.Errorf("17 deep: %v", err)
	}
}

// A number past float64's range is valid JSON: inside a _meta value it's sent; as the id it isn't.
func TestEnvelopeNumberRange(t *testing.T) {
	if _, err := mcpMessage([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/x":1e400}}}`)); err != nil {
		t.Errorf("1e400 in _meta: %v", err)
	}
	if _, err := mcpMessage([]byte(`{"jsonrpc":"2.0","id":1e400,"method":"tools/list"}`)); err == nil {
		t.Error("an id of 1e400 was accepted")
	}
}
