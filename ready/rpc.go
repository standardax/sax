package ready

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/sse"
)

// Reading JSON-RPC and MCP answers: whether every request of a call was answered with the key's
// refusal.

// rpcResponses are the JSON-RPC 2.0 responses in body (one, a batch, or an event stream's JSON
// events) that answer one of reqs (by id): notifications, other events and answers to other
// requests left out.
func rpcResponses(body []byte, reqs map[string]string) []map[string]any {
	var payloads [][]byte
	if t := bytes.TrimSpace(body); json.Valid(t) {
		payloads = [][]byte{t}
	} else {
		p := &sse.Parser{MaxEvent: 1 << 20}
		p.On = func(e sse.Event) { payloads = append(payloads, []byte(e.Data)) }
		p.Write(body)
		if e, ok := p.Pending(); ok {
			payloads = append(payloads, []byte(e.Data))
		}
	}
	var out []map[string]any
	for _, b := range payloads {
		for _, m := range jsonObjects(b) {
			if _, ok := reqs[idKey(m["id"])]; ok && m["jsonrpc"] == "2.0" {
				out = append(out, m)
			}
		}
	}
	return out
}

// rpcRequests are body's JSON-RPC 2.0 requests (one or a batch) by id (idKey), each its method;
// notifications (no id) left out. Empty when body isn't JSON-RPC.
func rpcRequests(body []byte) map[string]string {
	out := map[string]string{}
	for _, m := range jsonObjects(body) {
		id := idKey(m["id"])
		method, _ := m["method"].(string)
		if m["jsonrpc"] == "2.0" && id != "" && method != "" {
			out[id] = method
		}
	}
	return out
}

// rpcIDCount is how many of body's JSON-RPC 2.0 requests carry an id (rpcRequests counts each id once).
func rpcIDCount(body []byte) int {
	n := 0
	for _, m := range jsonObjects(body) {
		if _, ok := m["method"].(string); ok && m["jsonrpc"] == "2.0" && idKey(m["id"]) != "" {
			n++
		}
	}
	return n
}

// jsonObjects are b's JSON objects: b itself, or a batch's elements.
func jsonObjects(b []byte) []map[string]any {
	var one map[string]any
	if json.Unmarshal(b, &one) == nil {
		return []map[string]any{one}
	}
	var many []map[string]any
	if json.Unmarshal(b, &many) == nil {
		return many
	}
	return nil
}

// idKey is a JSON-RPC id as a map key ("" for none or null): a number and the same number as a
// string are different ids.
func idKey(id any) string {
	switch v := id.(type) {
	case string:
		return "s:" + v
	case float64:
		return "n:" + strconv.FormatFloat(v, 'g', -1, 64)
	}
	return ""
}

// allRPC reports whether every response in msgs (at least one) holds f.
func allRPC(msgs []map[string]any, f func(map[string]any) bool) bool {
	return len(msgs) > 0 && !slices.ContainsFunc(msgs, func(m map[string]any) bool { return !f(m) })
}

// rpcAuthErr reports a JSON-RPC response with no result and an error whose message (at most 200
// bytes) is the key's refusal (keyRefusalRE): the key named with what's wrong with it, or an
// authentication failure named as such. Codes say nothing here (-32001 and -32002 mean other things
// in other servers), and a token alone isn't the key ("pagination token is invalid").
func rpcAuthErr(m map[string]any) bool {
	if m["result"] != nil {
		return false
	}
	e, ok := m["error"].(map[string]any)
	if !ok {
		return false
	}
	msg, _ := e["message"].(string)
	return len(msg) <= 200 && keyRefusalRE.MatchString(strings.Join(strings.Fields(strings.ToLower(msg)), " "))
}

// mcpStatusRE is an MCP tool's error text naming a 401 or 403 as an HTTP status: "HTTP 401",
// "status 403", "statusCode: 401", "401 Unauthorized", "403 Forbidden".
var mcpStatusRE = regexp.MustCompile(`(?i)\b(?:http(?:/[0-9.]+)?|status(?:[ _]?code)?)["' :=]*(?:401|403)\b|\b401 unauthori[sz]ed\b|\b403 forbidden\b`)

// mcpAuthWordRE is the refusal's own word beside the status: a tool reporting another service's 403
// ("Slack returned HTTP 403 for channel C1") names none.
var mcpAuthWordRE = regexp.MustCompile(`(?i)\b(unauthori[sz]ed|unauthenticated|api[ _-]?key|key is not found|key not found|invalid key|invalid token|access token|credentials?)\b`)

// mcpAuthErr reports an MCP tools/call result marked isError whose text names a 401 or 403 as an
// HTTP status beside the refusal's own words (mcpAuthWordRE), or the key's refusal in words
// (keyRefusalRE): an MCP server answering 200 for the API it fronts, which turned the key down.
// Other tool errors ("Found 403 records", "missing field 'email'", another service's 403) aren't.
func mcpAuthErr(m map[string]any) bool {
	res, ok := m["result"].(map[string]any)
	if !ok || res["isError"] != true {
		return false
	}
	content, _ := res["content"].([]any)
	for _, c := range content {
		cm, _ := c.(map[string]any)
		text, _ := cm["text"].(string)
		if cm["type"] != "text" || len(text) > 2000 {
			continue
		}
		lower := strings.Join(strings.Fields(strings.ToLower(text)), " ")
		if mcpStatusRE.MatchString(text) && mcpAuthWordRE.MatchString(text) || keyRefusalRE.MatchString(lower) {
			return true
		}
	}
	return false
}
