package harness

import (
	"reflect"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// A turn that reported no tokens has no usage, not 0 tokens.
func TestReported(t *testing.T) {
	if Reported(rec.Usage{}) != nil || Reported(rec.Usage{Output: 1}) == nil {
		t.Error("Reported")
	}
}

// A model with no price is named "(unknown)" when the harness didn't say, with its note once.
func TestNoPrice(t *testing.T) {
	var r TurnResult
	r.NoPrice("")
	if r.Unpriced != "(unknown)" || len(r.NoteOnce) != 1 || strings.Join(r.Notes, "") != r.NoteOnce[0] ||
		r.Notes[0] != "no price for model (unknown): the run's cost is left at $0 (give it in -prices)" {
		t.Errorf("%+v", r)
	}
}

// MergeMCP writes local and remote servers in a harness's shape and refuses, in each entry's
// order, a name already there (before its transport) and SSE where the harness has none.
func TestMergeMCP(t *testing.T) {
	local := MCPServer{Name: "notes", Command: "tap", Args: []string{"--server", "notes"}}
	remote := MCPServer{Name: "docs", URL: "https://mcp.example.test/mcp"}
	headed := MCPServer{Name: "shop", URL: "https://shop.example.test/sse", SSE: true, Header: map[string]string{"Authorization": "Bearer x"}}
	servers := map[string]any{"kept": map[string]any{"command": "old"}}
	if err := MergeMCP(servers, []MCPServer{local, remote, headed}, "X", "x.json", "serverUrl", true); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"kept": map[string]any{"command": "old"},
		"notes": map[string]any{"command": "tap", "args": []string{"--server", "notes"}},
		"docs":  map[string]any{"serverUrl": "https://mcp.example.test/mcp"},
		"shop":  map[string]any{"serverUrl": "https://shop.example.test/sse", "headers": map[string]string{"Authorization": "Bearer x"}}}
	if !reflect.DeepEqual(servers, want) {
		t.Fatalf("%v", servers)
	}
	for _, c := range []struct {
		entries []MCPServer
		want    string
	}{
		{[]MCPServer{{Name: "kept"}}, "X's x.json already names an MCP server kept"},
		{[]MCPServer{local, local}, "X's x.json already names an MCP server notes"},
		{[]MCPServer{{Name: "kept", URL: "https://k.test", SSE: true}}, "X's x.json already names an MCP server kept"},
		{[]MCPServer{headed}, "MCP server shop: X speaks stdio and streamable HTTP, not SSE"},
	} {
		err := MergeMCP(map[string]any{"kept": map[string]any{}}, c.entries, "X", "x.json", "url", false)
		if err == nil || err.Error() != c.want {
			t.Errorf("%v: %v, want %q", c.entries, err, c.want)
		}
	}
}
