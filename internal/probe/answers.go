package probe

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/query"
)

// The summaries the probe writes when the tool list asks for sign-in: listing_keyless's, and
// mcp-resulttype's pass decided on server/discover alone. ListingAsksSignIn and
// ResultTypeSkippedList read them, so no caller matches the probe's wording itself.
const (
	listingSignInHandshake = "the server asks for sign-in before listing its tools"
	listingSignInList      = "the handshake completed without sign-in, and tools/list asks for sign-in: the tools list requires sign-in"
	resultTypeDiscoverOnly = "server/discover's result says resultType \"complete\"; tools/list asks for sign-in, so only server/discover was read"
)

// ListingAsksSignIn reports whether r is listing_keyless's result for a server that asked for
// sign-in before listing its tools (at the handshake, or at tools/list's first page): the probe
// read no tool list, and ran no tool checks.
func ListingAsksSignIn(r Result) bool {
	return r.ID == checkcatalog.ListingKeyless && (r.Summary == listingSignInHandshake || r.Summary == listingSignInList)
}

// ResultTypeSkippedList reports whether r is mcp-resulttype's pass decided on server/discover
// alone, on 2026-07-28, because tools/list asked for sign-in: the server confirmed it speaks
// 2026-07-28, and its tool list's pages weren't read.
func ResultTypeSkippedList(r Result) bool {
	return r.ID == checkcatalog.MCPResultType && r.Status == Pass && r.Summary == resultTypeDiscoverOnly
}

// RPCResult is the result of the JSON-RPC response to the request whose id is id, in a response
// body: one JSON message, or an SSE stream's events. id must be a string or a number, and the
// response's is the same type and value (a string "1" never answers the number 1). A response
// with an error, a null result, or none, gives no result; so do notifications and the server's
// own requests.
func RPCResult(body []byte, id json.RawMessage) (json.RawMessage, bool) {
	want, ok := rpcID(id)
	if !ok {
		return nil, false
	}
	m := rpcFind(body, func(data []byte) *rpcMsg {
		var m map[string]json.RawMessage
		if !query.JSONRPC20(data) || json.Unmarshal(data, &m) != nil || m == nil || m["method"] != nil {
			return nil
		}
		if got, ok := rpcID(m["id"]); !ok || got != want {
			return nil
		}
		if e := bytes.TrimSpace(m["error"]); len(e) > 0 && string(e) != "null" {
			return nil
		}
		res := bytes.TrimSpace(m["result"])
		if len(res) == 0 || string(res) == "null" {
			return nil
		}
		return &rpcMsg{raw: res}
	})
	if m == nil {
		return nil, false
	}
	return m.raw, true
}

// rpcID is a JSON-RPC id as a comparable key: "s:" and the string, or "n:" and the number's
// digits; ok is false for a missing, null, boolean, array or object id.
func rpcID(raw json.RawMessage) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return "", false
	}
	switch raw[0] {
	case '"':
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return "", false
		}
		return "s:" + s, true
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		var n json.Number // the whole value: nothing may follow the number
		if json.Unmarshal(raw, &n) != nil {
			return "", false
		}
		return "n:" + n.String(), true
	}
	return "", false
}

// ResultTypeProblem is why a 2026-07-28 tools/list result doesn't say resultType "complete"
// ("" when it does), its value cleaned for a report, as the probe's own pages are read.
func ResultTypeProblem(result json.RawMessage) string {
	var r map[string]any
	if json.Unmarshal(result, &r) != nil {
		return "a result that isn't an object"
	}
	if rt, _ := r["resultType"].(string); rt == "complete" {
		return ""
	}
	return fmt.Sprintf("resultType is %s", typeText(r["resultType"]))
}
