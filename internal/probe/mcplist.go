package probe

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/mcptool"
	"github.com/standardax/sax/internal/query"
)

// The tool list's bounds (docs/guarantees.md, "The static probe").
const (
	// MCPMaxRequests caps the MCP POSTs of one probe run: the handshake (server/discover, the
	// fallback initialize, the older initialize), notifications/initialized, the pages and one
	// page listed again.
	MCPMaxRequests = 16
	// MCPMaxPages is the most tools/list pages read from one server.
	MCPMaxPages = 10
	// MCPPageMaxBody is one tools/list answer's read cap, and MCPListMaxBytes all pages' together.
	MCPPageMaxBody  = 4 << 20
	MCPListMaxBytes = 8 << 20
	// MCPMaxCursor is the longest cursor sent back.
	MCPMaxCursor = 2 << 10
)

// rpcMsg is one JSON-RPC response.
type rpcMsg struct {
	Result map[string]any
	Error  map[string]any
	// raw is the result as sent.
	raw json.RawMessage
}

// rpcResponse is the JSON-RPC response to request id in a body: JSON, or an SSE stream's events
// (each event's data lines joined). Only a response counts: a message with no method, a result
// or an error, and the same numeric id. Notifications and the server's own requests are skipped.
func rpcResponse(b []byte, id int) *rpcMsg {
	want := fmt.Sprint(id)
	return rpcFind(b, func(data []byte) *rpcMsg { return rpcAnswer(data, want) })
}

// rpcAnswer is one message (a JSON body, or one SSE event's data) read as the JSON-RPC response
// to the request whose numeric id is want (its digits), or nil: a JSON-RPC 2.0 message as the
// bridge reads one (query.JSONRPC20) with no method, a result or an error, and that id; an error
// may carry a null id. Client.Do's SSE reader stops at
// the first event it accepts, and rpcResponse reads the answer with it.
func rpcAnswer(data []byte, want string) *rpcMsg {
	var m map[string]json.RawMessage
	if !query.JSONRPC20(data) || json.Unmarshal(data, &m) != nil || m == nil || m["method"] != nil {
		return nil
	}
	rawID := strings.TrimSpace(string(m["id"]))
	e := m["error"]
	isErr := e != nil && string(e) != "null"
	// An error may carry a null id (the server couldn't read the request's); a result must
	// carry the request's id, as a number.
	var got json.Number
	d := json.NewDecoder(strings.NewReader(rawID))
	d.UseNumber()
	switch {
	case isErr && (rawID == "" || rawID == "null"):
	case strings.HasPrefix(rawID, `"`) || d.Decode(&got) != nil || got.String() != want:
		return nil
	}
	msg := &rpcMsg{}
	if isErr {
		msg.Error = map[string]any{}
		_ = json.Unmarshal(e, &msg.Error)
		return msg
	}
	if res := m["result"]; res != nil {
		msg.raw = res
		if json.Unmarshal(res, &msg.Result) != nil || msg.Result == nil {
			msg.Result = map[string]any{} // a result that isn't an object
		}
		return msg
	}
	return nil
}

// rpcFind is the first message try accepts in a body: the body as one JSON message, or an SSE
// stream's events (each event's data lines joined).
func rpcFind(b []byte, try func(data []byte) *rpcMsg) *rpcMsg {
	if m := try(b); m != nil {
		return m
	}
	var data []string
	flush := func() *rpcMsg {
		defer func() { data = data[:0] }()
		if len(data) == 0 {
			return nil
		}
		return try([]byte(strings.Join(data, "\n")))
	}
	for _, line := range strings.Split(strings.ReplaceAll(strings.ReplaceAll(string(b), "\r\n", "\n"), "\r", "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			if m := flush(); m != nil {
				return m
			}
			continue
		}
		if d, ok := strings.CutPrefix(line, "data:"); ok {
			data = append(data, strings.TrimPrefix(d, " "))
		}
	}
	return flush()
}

// signInRE is wording of a JSON-RPC error that asks for sign-in (never a bare "token": parse and
// token-limit errors use it).
var signInRE = regexp.MustCompile(`(?i)\b(unauthori[sz]ed|unauthenticated|authentication|authorization required|not authori[sz]ed|sign[- ]?in|log[- ]?in|access token|bearer|api key|credentials?|forbidden|permission denied)\b`)

// rpcSignIn reports a JSON-RPC error asking for sign-in.
func rpcSignIn(m *rpcMsg) bool {
	if m == nil || m.Error == nil {
		return false
	}
	msg, _ := m.Error["message"].(string)
	return signInRE.MatchString(msg)
}

// rpcCode is a JSON-RPC error's code (0 without one).
func rpcCode(m *rpcMsg) int {
	if m == nil || m.Error == nil {
		return 0
	}
	c, _ := m.Error["code"].(float64)
	return int(c)
}

// listedTools is what paging through tools/list read.
type listedTools struct {
	raw     []json.RawMessage
	pages   int
	first   int    // tools on the first page
	partial string // why the list is incomplete
	signIn  bool   // the first page asked for sign-in
	none    string // why there's no list at all (the first page's answer)
	authAt  *Response
	// badType is the first 2026-07-28 page whose resultType isn't "complete".
	badType string
	ev      []int
}

// listPages pages through tools/list on a's session (or statelessly, on 2026-07-28), within the
// page, cursor, size and request bounds.
func (r *run) listPages(a mcpAnswer, maxPages int) listedTools {
	var l listedTools
	cursor, seen, total := "", map[string]bool{}, 0
	for page := 1; ; page++ {
		if page > maxPages {
			l.partial = fmt.Sprintf("still more after %d pages", maxPages)
			return l
		}
		params := listParams{Cursor: cursor}
		if a.stateless {
			params.Meta = newMeta()
		}
		id := 1 + page
		resp := r.post(a.url, rpcBody(id, "tools/list", params), a.proto, a.session, int64(min(MCPPageMaxBody, max(MCPListMaxBytes-total, 1))))
		l.ev = appendN(l.ev, resp.N)
		kind, msg := classify(resp, id)
		var why string
		switch {
		case kind == "no_response":
			why = "no answer (" + firstOf(resp.Error, resp.Refused) + ")"
		case resp.Truncated:
			why = fmt.Sprintf("an answer over %d MiB (the page's cap, or what was left of %d MiB for the list)", MCPPageMaxBody>>20, MCPListMaxBytes>>20)
		case kind == "auth" || kind == "rpc_error" && rpcSignIn(msg):
			if page == 1 {
				l.signIn, l.authAt = true, resp
				return l
			}
			why = fmt.Sprintf("page %d asks for sign-in", page)
		case kind == "rpc_error" && rpcCode(msg) == -32601 && page == 1:
			l.none = "tools/list isn't a method this server has: it lists no tools"
			return l
		case kind != "result":
			why = fmt.Sprintf("tools/list answered %d without a tool list", resp.Status)
		}
		var tools []json.RawMessage
		if why == "" {
			raw, _ := json.Marshal(msg.Result["tools"])
			if json.Unmarshal(raw, &tools) != nil || msg.Result["tools"] == nil {
				why = fmt.Sprintf("tools/list answered %d without a tool list", resp.Status)
			}
		}
		if why != "" {
			if page == 1 {
				l.none = why
			} else {
				l.partial = fmt.Sprintf("page %d: %s", page, why)
			}
			return l
		}
		if a.stateless && l.badType == "" {
			if rt, _ := msg.Result["resultType"].(string); rt != "complete" {
				l.badType = fmt.Sprintf("tools/list page %d's resultType is %s", page, typeText(msg.Result["resultType"]))
			}
		}
		l.pages++
		if page == 1 {
			l.first = len(tools)
		}
		total += len(resp.Body)
		l.raw = append(l.raw, tools...)
		if total > MCPListMaxBytes {
			l.partial = fmt.Sprintf("the pages passed %d MiB", MCPListMaxBytes>>20)
			return l
		}
		var c string
		switch v := msg.Result["nextCursor"].(type) {
		case nil:
			return l // omitted or null: the list's end
		case string:
			c = v
		default:
			l.partial = "a nextCursor that isn't a string"
			return l
		}
		switch {
		case c == "":
			return l
		case len(c) > MCPMaxCursor || strings.IndexFunc(c, unicode.IsControl) >= 0:
			l.partial = fmt.Sprintf("a cursor over %d KiB or with control characters", MCPMaxCursor>>10)
			return l
		case seen[c]:
			l.partial = "the server sent a cursor again"
			return l
		}
		seen[c], cursor = true, c
	}
}

func firstOf(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// typeText is a resultType as a report names it.
func typeText(v any) string {
	if v == nil {
		return "missing"
	}
	b, _ := json.Marshal(v)
	return mcptool.Clean(string(b))
}

// mcpTools reads the tool list on a's session (notifications/initialized first, on a
// handshake-era session), runs the tool checks on it, and decides mcp-resulttype for a 2026-07-28
// server. It returns listing_keyless's summary and evidence.
func (r *run) mcpTools(a mcpAnswer, disc mcpAnswer) (string, []int) {
	ev := []int{a.resp.N}
	if !a.stateless {
		n := r.post(a.url, rpcBody(0, "notifications/initialized", nil), a.proto, a.session, 0)
		ev = appendN(ev, n.N)
	}
	l := r.listPages(a, MCPMaxPages)
	ev = append(ev, l.ev...)
	if disc.stateless {
		r.resultType(disc, &l)
	}
	switch {
	case l.signIn:
		auth := mcpAnswer{kind: "auth", resp: l.authAt}
		if l.authAt.Status == 401 || l.authAt.Status == 403 || l.authAt.Status == 400 {
			r.oauth(auth)
		}
		return listingSignInList, ev
	case l.none != "":
		return "the handshake completed without sign-in; " + l.none, ev
	}
	tools := mcptool.Parse(l.raw)
	info := mcptool.ListInfo{Pages: l.pages, Partial: l.partial, FirstPage: l.first}
	if l.partial == "" && r.mcpPosts < MCPMaxRequests {
		again := r.listPages(a, 1)
		ev = append(ev, again.ev...)
		switch {
		case again.signIn || again.none != "":
			info.RelistFailed = firstOf(again.none, "it asked for sign-in")
		default:
			info.Relisted = mcptool.Parse(again.raw)
		}
	}
	for _, res := range mcptool.Check(tools, info) {
		r.add(Result{ID: res.Check, Stage: "Connect", Status: string(res.Status), Hard: mcptool.Hard(res.Check),
			Summary: res.Summary, Details: res.Details, Evidence: l.ev})
	}
	s := fmt.Sprintf("agents can list the tools without signing in: %d tools", len(tools))
	if l.partial != "" {
		s += " read (" + l.partial + ")"
	}
	return s, ev
}

// resultType decides mcp-resulttype for a server whose server/discover answered on 2026-07-28:
// every 2026-07-28 result must say resultType "complete", or the official 2.x clients refuse it
// and show no tools. l is the tool list read (nil when tools/list wasn't tried).
func (r *run) resultType(disc mcpAnswer, l *listedTools) {
	res := Result{ID: checkcatalog.MCPResultType, Stage: "Connect", Hard: true, Evidence: []int{disc.resp.N}}
	switch {
	case disc.resultType != "complete":
		res.Status, res.Summary = Fail, fmt.Sprintf("server/discover's result on %s has resultType %s, not \"complete\": the official 2.x clients refuse a %s result without it, and load no tools",
			MCPNew, typeText(disc.result["resultType"]), MCPNew)
	case l != nil && l.badType != "":
		res.Status, res.Summary = Fail, l.badType+fmt.Sprintf(", not \"complete\": the official 2.x clients refuse a %s result without it, and load no tools", MCPNew)
		res.Evidence = append(res.Evidence, l.ev...)
	case l == nil || l.signIn:
		res.Status, res.Summary = Pass, resultTypeDiscoverOnly
	case l.pages == 0:
		res.Status, res.Summary = Pass, "server/discover's result says resultType \"complete\"; tools/list gave no list to read"
	default:
		res.Status, res.Summary = Pass, fmt.Sprintf("server/discover's and tools/list's results say resultType \"complete\" (%d pages)", l.pages)
		res.Evidence = append(res.Evidence, l.ev...)
	}
	r.add(res)
}
