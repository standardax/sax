package runner

import (
	"encoding/json"
	"github.com/standardax/sax/internal/detect"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
)

// A secret the agent obtained (as a bearer it chose) is redacted from what the run keeps, but
// never from a URL's scheme, host or path, nor from a tool's, a server's or a path's name: the
// final pass over requests.jsonl and tool-calls.jsonl, and record.json, keep them, and still read.
func TestLearnedValueKeepsURLAndToolName(t *testing.T) {
	const path, tool = "/v1/customers", "delete_customer"
	r := secretRun(t)
	r.store.addPassed([]byte(`[{"credential":"obtained","field":"bearer","real":"`+path+`"},{"credential":"obtained","field":"bearer","real":"`+tool+`"}]`), nil)
	red := r.redactor()
	url := "https://api.vendor.test/v1/customers/cus_1?next=/v1/customers"
	reqLine, _ := json.Marshal(proxy.Line{T: time.Now(), Request: rec.Request{Method: "DELETE", URL: url, Body: []byte(`{"see":"/v1/customers"}`)}})
	callLine, _ := json.Marshal(mcp.Line{T: time.Now(), Call: rec.ToolCall{Event: rec.Event{Source: "mcp:notes"}, Server: "notes", Tool: tool,
		Args: []byte(`{"name":"delete_customer","id":"cus_1"}`)}})
	out := filepath.Join(r.runDir, "proxy", "out")
	os.MkdirAll(out, 0o700)
	os.WriteFile(filepath.Join(out, "requests.jsonl"), append(reqLine, '\n'), 0o600)
	os.WriteFile(filepath.Join(out, mcp.ToolCallsFile), append(callLine, '\n'), 0o600)
	r.redactSnapshots()

	b, _ := os.ReadFile(filepath.Join(out, "requests.jsonl"))
	var l proxy.Line
	if err := json.Unmarshal(b, &l); err != nil {
		t.Fatalf("requests.jsonl doesn't read: %v", err)
	}
	if !strings.HasPrefix(l.Request.URL, "https://api.vendor.test/v1/customers/cus_1?next=[redacted obtained/bearer]") {
		t.Errorf("URL %q", l.Request.URL)
	}
	if strings.Contains(string(l.Request.Body), path) {
		t.Errorf("body kept the value: %s", l.Request.Body)
	}
	b, _ = os.ReadFile(filepath.Join(out, mcp.ToolCallsFile))
	var c mcp.Line
	if err := json.Unmarshal(b, &c); err != nil || c.Call.Tool != tool || c.Call.Source != "mcp:notes" {
		t.Errorf("tool-calls.jsonl: %v %+v", err, c.Call)
	}
	if !json.Valid(c.Call.Args) || strings.Contains(string(c.Call.Args), tool) {
		t.Errorf("args %s", c.Call.Args)
	}

	recd := &rec.Record{Requests: []rec.Request{{Method: "DELETE", URL: url}},
		ToolCalls: []rec.ToolCall{{Server: "notes", Tool: tool, Args: []byte(`{"q":"x"}`)}},
		Edits:     []rec.Edit{{Path: tool + ".txt", Op: "create"}}}
	var back *rec.Record
	if err := WriteRedactedJSON(red, filepath.Join(r.runDir, "record.json"), recd, &back); err != nil {
		t.Fatal(err)
	}
	if back.Requests[0].URL != "https://api.vendor.test/v1/customers/cus_1?next=[redacted obtained/bearer]" || back.ToolCalls[0].Tool != tool || back.Edits[0].Path != tool+".txt" {
		t.Errorf("record.json: %q %q %q", back.Requests[0].URL, back.ToolCalls[0].Tool, back.Edits[0].Path)
	}
}

// A registered format never breaks a tool call's arguments in record.json: they stay JSON
// (embedded, not base64), the key is gone, the other arguments stay.
func TestRecordToolArgsStayJSON(t *testing.T) {
	r := secretRun(t)
	r.store.formats = detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `sk-[A-Za-z0-9_-]{8,}`}}}
	recd := &rec.Record{ToolCalls: []rec.ToolCall{{Server: "s", Tool: "t", Args: []byte(`{"key":"sk-12345678","id":"t1"}`)}}}
	var back *rec.Record
	if err := WriteRedactedJSON(r.redactor(), filepath.Join(r.runDir, "record.json"), recd, &back); err != nil {
		t.Fatal(err)
	}
	if got := string(back.ToolCalls[0].Args); got != `{"key":"[redacted format/key-1]","id":"t1"}` {
		t.Errorf("args %s", got)
	}
}
