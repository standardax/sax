package sax

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/mcp"
)

// A tool call no JSON-RPC answer ended (as the MCP recorders write it) is an error and unanswered:
// OK leaves it out, Errors and Unanswered keep it, and the bundle says it got no answer.
func TestUnansweredToolCalls(t *testing.T) {
	f := newFake("")
	f.ToolCall("acme", "list", "{}", `{"ok": true}`)
	f.ToolCall("acme", "fail", "{}", `{"text": "bad id"}`)
	res, _ := json.Marshal(map[string]string{"text": mcp.NoResponseResult})
	f.ToolCall("acme", "create_map", `{"top_n": 5}`, string(res))
	f.r.ToolCalls[1].IsError = true
	f.r.ToolCalls[2].IsError, f.r.ToolCalls[2].Unanswered = true, true
	r := f.record()
	tc := r.ToolCalls()
	for name, c := range map[string]struct{ got, want int }{
		"OK":                    {tc.OK().Len(), 1},
		"Errors":                {tc.Errors().Len(), 2},
		"Unanswered":            {tc.Unanswered().Len(), 1},
		"Unanswered, its tool":  {tc.Tool("create_map").Unanswered().Len(), 1},
		"OK and Unanswered":     {tc.OK().Unanswered().Len(), 0},
		"Errors and Unanswered": {tc.Errors().Unanswered().Len(), 1},
	} {
		if c.got != c.want {
			t.Errorf("%s: %d, want %d", name, c.got, c.want)
		}
	}
	b := buildBundle(r)
	if !strings.Contains(b, "acme/create_map (no answer)") || strings.Contains(b, "acme/create_map (error)") {
		t.Errorf("the bundle's unanswered call:\n%s", b)
	}
}
