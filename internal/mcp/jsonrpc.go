// Package mcp reads the MCP traffic between an agent's client and its MCP servers: JSON-RPC
// messages and batches, tool calls and their results, and the BlockTool guards that refuse
// calls. Both the proxy (remote servers, over HTTP) and sax-mcp-tap (local servers, over stdio)
// use it, so a tool call is recorded and guarded the same way wherever its server runs. It
// imports only the leaves (query, rec), never sax.
package mcp

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/standardax/sax/internal/query"
)

// Message is one JSON-RPC 2.0 message: a request (Method and ID), a notification (Method, no ID)
// or a response (ID with Result or Error).
type Message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

// Parse reads one JSON-RPC payload: a message, or a batch of them. ok is false for anything else
// (not JSON, or an element that isn't a JSON-RPC 2.0 object, which spoils its whole batch): with
// guards, the caller refuses it (the proxy, the tap), since it could still carry a call the server
// would run; without, it passes on unread. A message, or a tools/call's params, whose keys repeat
// (exactly or but for case) or spell a field in another case ("METHOD", "Name") is not read either:
// Go's decoder folds case and servers in other languages don't, so which method or tool the server
// runs can't be known.
func Parse(b []byte) (msgs []Message, batch, ok bool) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return nil, false, false
	}
	var raws []json.RawMessage
	if b[0] == '[' {
		if json.Unmarshal(b, &raws) != nil || len(raws) == 0 {
			return nil, true, false
		}
		batch = true
	} else {
		raws = []json.RawMessage{b}
	}
	for _, r := range raws {
		var m Message
		if !query.JSONRPC20(r) || json.Unmarshal(r, &m) != nil {
			return nil, batch, false
		}
		if m.Method == "tools/call" && len(bytes.TrimSpace(m.Params)) > 0 && string(bytes.TrimSpace(m.Params)) != "null" &&
			!query.ExactKeys(m.Params, toolCallKeys) {
			return nil, batch, false
		}
		msgs = append(msgs, m)
	}
	return msgs, batch, true
}

// MaybeJSONRPC reports whether a UTF-8 payload Parse refused could still be read as JSON-RPC by
// some server: anything shaped as JSON (after whitespace and a UTF-8 byte order mark, an object or
// an array, whole or not, or a comment a lenient parser skips), anything that may be UTF-16 or
// UTF-32 (a NUL in its first four bytes, or their byte order mark: Python's json.loads detects
// those), but a whole object with neither "jsonrpc" nor "method" among its own keys, in any case,
// which can't name a call. A form, plain text or such an object (an OAuth client registration on
// an SSE server's host, every path of which the proxy reads) is no server's call.
func MaybeJSONRPC(b []byte) bool {
	if head := b[:min(len(b), 4)]; bytes.IndexByte(head, 0) >= 0 || bytes.HasPrefix(head, []byte("\xfe\xff")) || bytes.HasPrefix(head, []byte("\xff\xfe")) {
		return true
	}
	b = bytes.TrimPrefix(bytes.TrimSpace(b), []byte("\xef\xbb\xbf"))
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' && b[0] != '[' && b[0] != '/' {
		return false
	}
	if b[0] != '{' || !json.Valid(b) {
		return true
	}
	member := false
	query.ObjectKeys(b, func(depth int, keys []string) bool {
		if depth == 0 {
			for _, k := range keys {
				member = member || strings.EqualFold(k, "jsonrpc") || strings.EqualFold(k, "method")
			}
		}
		return true
	})
	return member
}

// toolCallKeys are the fields a tools/call's params are read by.
var toolCallKeys = []string{"name", "arguments"}

// HasID reports whether m carries an id (null counts as none).
func (m Message) HasID() bool {
	id := bytes.TrimSpace(m.ID)
	return len(id) > 0 && string(id) != "null"
}

// IsResponse reports whether m answers a request.
func (m Message) IsResponse() bool {
	return m.Method == "" && m.HasID() && (m.Result != nil || m.Error != nil)
}

// Key is m's id in a canonical form, for matching a response to its request.
func (m Message) Key() string { return query.JSONRPCID(m.ID) }

// ToolCall is the tool and arguments of a tools/call request; ok is false for any other message.
func (m Message) ToolCall() (tool string, args json.RawMessage, ok bool) {
	if m.Method != "tools/call" {
		return "", nil, false
	}
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	_ = json.Unmarshal(m.Params, &p)
	if a := bytes.TrimSpace(p.Arguments); len(a) > 0 && string(a) != "null" {
		args = append(json.RawMessage(nil), a...)
	}
	return p.Name, args, true
}

// BlockedCode is the JSON-RPC error code of a refused tool call (in the range JSON-RPC leaves to
// servers).
const BlockedCode = -32000

// BlockedMessage is what the client is told about a call a tool guard refused: a guard of the
// test run blocked it, and it isn't the server's answer, so the agent doesn't read it as the
// server's failure. It names no guard, the same whichever guard did, so the agent can't tell what's
// measured. The record names the guard (ToolCall.Blocked).
const BlockedMessage = "tool call blocked by a guard of this test run: the call is not allowed. This is not the server's answer."

// BatchRefusedMessage is what each other request of a batch holding a refused call is told: the
// batch was refused whole, in BlockedMessage's words, naming no guard nor which call.
const BatchRefusedMessage = "request not sent: a guard of this test run blocked another call in its batch, so the batch was refused whole. This is not the server's answer."

// errorResponse is a JSON-RPC error answering the request id.
func errorResponse(id json.RawMessage, msg string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(bytes.TrimSpace(id)),
		"error":   map[string]any{"code": BlockedCode, "message": msg},
	})
	return b
}

// Refusal answers a payload a guard refused: an error for each of its requests, BlockedMessage
// for a refused call (and any request not in a batch) and BatchRefusedMessage for the rest of its
// batch (refused whole), naming no guard. nil when it holds
// no request with an id to answer (notifications only).
func Refusal(msgs []Message, batch bool, blocked map[int]string) []byte {
	var out []json.RawMessage
	for i, m := range msgs {
		if !m.HasID() || m.Method == "" {
			continue
		}
		msg := BlockedMessage
		if _, own := blocked[i]; batch && !own {
			msg = BatchRefusedMessage
		}
		out = append(out, errorResponse(m.ID, msg))
	}
	if len(out) == 0 {
		return nil
	}
	if !batch && len(out) == 1 {
		return out[0]
	}
	b, _ := json.Marshal(out)
	return b
}

// InvalidRequestCode is JSON-RPC's code for a payload that isn't a valid request.
const InvalidRequestCode = -32600

// InvalidRequest answers a payload Parse refused, as a JSON-RPC server answers an invalid
// request: an error for each element of a batch, or the message, that carries a method and an id,
// else one error with a null id.
func InvalidRequest(b []byte) []byte {
	invalid := func(id json.RawMessage) json.RawMessage {
		if len(bytes.TrimSpace(id)) == 0 {
			id = json.RawMessage("null")
		}
		out, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(bytes.TrimSpace(id)),
			"error":   map[string]any{"code": InvalidRequestCode, "message": "Invalid Request"},
		})
		return out
	}
	// idOf is a request's id, or nil when r isn't an object with a method and an id.
	idOf := func(r json.RawMessage) json.RawMessage {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(r, &m) == nil && m.Method != "" && len(bytes.TrimSpace(m.ID)) > 0 && string(bytes.TrimSpace(m.ID)) != "null" {
			return m.ID
		}
		return nil
	}
	b = bytes.TrimSpace(b)
	var raws []json.RawMessage
	if json.Unmarshal(b, &raws) == nil && len(raws) > 0 {
		var out []json.RawMessage
		for _, r := range raws {
			if id := idOf(r); id != nil {
				out = append(out, invalid(id))
			}
		}
		if len(out) > 0 {
			j, _ := json.Marshal(out)
			return j
		}
	}
	return invalid(idOf(b))
}

// resultOf is a tools/call response as the record keeps it, like the harnesses' transcripts: its
// structured content, or {"text": ...} joining its text blocks (a JSON-RPC error's message), and
// whether it failed.
func resultOf(m Message) (json.RawMessage, bool) {
	if len(m.Error) > 0 && string(m.Error) != "null" {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(m.Error, &e)
		b, _ := json.Marshal(map[string]string{"text": e.Message})
		return b, true
	}
	var r struct {
		Content           []json.RawMessage `json:"content"`
		StructuredContent json.RawMessage   `json:"structuredContent"`
		IsError           bool              `json:"isError"`
	}
	_ = json.Unmarshal(m.Result, &r)
	if sc := bytes.TrimSpace(r.StructuredContent); len(sc) > 0 && string(sc) != "null" {
		return append(json.RawMessage(nil), sc...), r.IsError
	}
	var parts []string
	for _, raw := range r.Content {
		var c struct{ Type, Text string }
		if json.Unmarshal(raw, &c) == nil && c.Type == "text" {
			parts = append(parts, c.Text)
		}
	}
	b, _ := json.Marshal(map[string]string{"text": strings.Join(parts, "\n")})
	return b, r.IsError
}
