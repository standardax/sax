package query

import (
	"bytes"
	"encoding/json"
	"strings"
)

// jsonrpcKeys are a JSON-RPC message's members.
var jsonrpcKeys = []string{"jsonrpc", "id", "method", "params", "result", "error"}

// ExactKeys reports whether b is one JSON object whose keys are distinct even when case-folded,
// and none of which differs only in case from one of fields. Go's decoder matches field names
// case-insensitively and keeps the last of repeated keys, while JavaScript's and Python's parsers
// match exactly: an object passing ExactKeys decodes to the same fields under all of them.
func ExactKeys(b []byte, fields []string) bool {
	if t := bytes.TrimSpace(b); len(t) == 0 || t[0] != '{' {
		return false
	}
	return ObjectKeys(b, func(depth int, keys []string) bool {
		if depth > 0 {
			return true
		}
		for i, k := range keys {
			for _, s := range keys[:i] {
				if strings.EqualFold(s, k) {
					return false
				}
			}
			for _, f := range fields {
				if f != k && strings.EqualFold(f, k) {
					return false
				}
			}
		}
		return true
	})
}

// JSONRPC20 reports whether b is one JSON-RPC 2.0 message as MCP's readers take it (internal/mcp's
// Parse, and the probe's answers): an object whose keys pass ExactKeys over a JSON-RPC message's members, and whose
// jsonrpc is "2.0".
func JSONRPC20(b []byte) bool {
	var m struct {
		JSONRPC string `json:"jsonrpc"`
	}
	return ExactKeys(b, jsonrpcKeys) && json.Unmarshal(b, &m) == nil && m.JSONRPC == "2.0"
}
