package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/standardax/sax/internal/detect"

	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/sandbox"
)

// Two names a registered format redacts alike are both kept, the later numbered: no header is lost.
func TestMapKeysThatCollideAreKept(t *testing.T) {
	r := secretRun(t)
	r.store.formats = detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `sk-[A-Za-z0-9_-]{8,}`}}}
	recd := &rec.Record{Requests: []rec.Request{{Method: "GET", URL: "https://api.vendor.test/",
		Header: map[string][]string{"sk-aaaaaaaa1": {"1"}, "sk-bbbbbbbb2": {"2"}}}}}
	var back *rec.Record
	if err := WriteRedactedJSON(r.redactor(), filepath.Join(r.runDir, "record.json"), recd, &back); err != nil {
		t.Fatal(err)
	}
	if h := back.Requests[0].Header; len(h) != 2 || h["[redacted format/key-1]"][0] != "1" || h["[redacted format/key-1]#2"][0] != "2" {
		t.Errorf("headers: %v", h)
	}
}

// A save whose redaction would change the JSON's keys (a configured value equal to a field's name, which the
// backstop would rename) fails rather than writing it.
func TestBackstopKeepsKeys(t *testing.T) {
	red := redact.New([]redact.Set{{{Value: "assertions", To: "[C]"}}}, redact.Options{})
	type file struct {
		Assertions []string `json:"assertions"`
	}
	if _, err := redactedJSON(red, file{Assertions: []string{"x"}}, false); err == nil {
		t.Error("a save renaming a key was written")
	}
	b := []byte(`{"assertions":[{"name":"assertions"}],"n":"x assertions y"}`)
	if got := string(backstopJSON(red, b, walkedBytes{})); redact.SameShape(b, []byte(got)) {
		t.Errorf("backstop = %s: kept its keys, so the save's shape check is untested", got)
	}
}

// A tool call whose arguments a key pattern couldn't keep to their members (UnreadJSON) makes the
// run incomplete, and so does a record line naming a server that isn't the world's.
func TestUnreadToolCallsAreIncomplete(t *testing.T) {
	line := func(server, source string, args []byte) []byte {
		b, _ := json.Marshal(mcp.Line{T: time.Now(), Call: rec.ToolCall{Event: rec.Event{Source: source}, Server: server, Tool: "t", Args: args}})
		return append(b, '\n')
	}
	// A registered format can't make arguments unreadable (none matches a quote): a call kept as
	// UnreadJSON already (an older record) still makes the run incomplete.
	r := secretRun(t)
	r.store.formats = detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `sk-[A-Za-z0-9_-]{8,}`}}}
	r.rec.ToolCalls = []rec.ToolCall{{Server: "notes", Tool: "t", Args: redact.UnreadJSON}}
	r.checkUnreadToolCalls()
	if r.rec.Incomplete == "" {
		t.Error("a call whose arguments can't be kept: not incomplete")
	}
	r = secretRun(t)
	r.rec.Rejected = []rec.RejectedCall{{Tool: "t", Args: redact.UnreadJSON}}
	r.checkUnreadToolCalls()
	if r.rec.Incomplete == "" {
		t.Error("a rejected call holding UnreadJSON: not incomplete")
	}
	for name, file := range map[string][]byte{
		"stray server":   line("other", "mcp:other", []byte(`{}`)),
		"source differs": line("notes", "mcp:other", []byte(`{}`)),
	} {
		sb := newReadFailing()
		sb.proxy[mcp.ToolCallsFile] = file
		r := &run{ctx: context.Background(), sb: sb, rec: &rec.Record{},
			spec: Spec{MCP: []MCPServerSpec{{Name: "notes", URL: "https://mcp.notes.test/mcp"}}}}
		r.readToolCalls(true)
		if r.rec.Incomplete == "" {
			t.Errorf("%s: not incomplete", name)
		}
	}
	sb := newReadFailing()
	sb.proxy[mcp.ToolCallsFile] = line("notes", "mcp:notes", []byte(`{"q":"x"}`))
	r = &run{ctx: context.Background(), sb: sb, rec: &rec.Record{},
		spec: Spec{MCP: []MCPServerSpec{{Name: "notes", URL: "https://mcp.notes.test/mcp"}}}}
	if calls := r.readToolCalls(true); len(calls) != 1 || r.rec.Incomplete != "" {
		t.Errorf("a good line: %d calls, incomplete %q", len(calls), r.rec.Incomplete)
	}
}

// recordSidecars answers "records" with the record files in dir.
type recordSidecars struct{ dir string }

func (s recordSidecars) Exec(_ context.Context, _ string, _ []string, o sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, mcp.WriteHostRecords(o.Stdout, s.dir, mcp.MaxHostRecords)
}
func (recordSidecars) Stop(context.Context) error { return nil }

// A local server's own record holding a line that names another server, and the proxy's record
// naming a local server, make the run incomplete; neither line is taken for the other server's.
func TestMisplacedRecordLinesAreIncomplete(t *testing.T) {
	line := func(server string) []byte {
		b, _ := json.Marshal(mcp.Line{T: time.Now(), Call: rec.ToolCall{Event: rec.Event{Source: mcp.Source(server)}, Server: server, Tool: "t"}})
		return append(b, '\n')
	}
	end, _ := json.Marshal(mcp.Line{End: &mcp.SessionEnd{}})
	spec := Spec{MCP: []MCPServerSpec{{Name: "files"}, {Name: "notes", URL: "https://mcp.notes.test/mcp"}}}
	for name, c := range map[string]struct{ local, proxy []byte }{
		"local names remote": {local: append(line("notes"), append(end, '\n')...)},
		"proxy names local":  {local: append(line("files"), append(end, '\n')...), proxy: line("files")},
	} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "s1.tool-calls.jsonl"), c.local, 0o600)
		sb := newReadFailing()
		if c.proxy != nil {
			sb.proxy[mcp.ToolCallsFile] = c.proxy
		}
		r := &run{ctx: context.Background(), sb: sb, rec: &rec.Record{}, spec: spec, sidecars: recordSidecars{dir}}
		calls := r.readToolCalls(true)
		if r.rec.Incomplete == "" {
			t.Errorf("%s: not incomplete", name)
		}
		for _, cl := range calls {
			if cl.Server == "notes" {
				t.Errorf("%s: a misplaced line was taken: %+v", name, cl)
			}
		}
		if name == "proxy names local" && len(calls) != 1 {
			t.Errorf("%s: %d calls, want the sidecar's one", name, len(calls))
		}
	}
}
