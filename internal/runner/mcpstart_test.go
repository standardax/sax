package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// A local server's session records decide, at collect, a server that never started: no started
// line and no call, every session ended saying how, fails the run, naming how and how long;
// mcp-host failing to start or end it, or the proxy refusing the server's own traffic, makes it
// incomplete instead; a record that lost lines or has no end stays incomplete; an end line that
// doesn't say how (an older record) is read as before.
func TestLocalServerThatNeverStarted(t *testing.T) {
	began := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	line := func(l mcp.Line) string {
		b, _ := json.Marshal(l)
		return string(b) + "\n"
	}
	end := func(e mcp.SessionEnd) string {
		return line(mcp.Line{T: began.Add(3 * time.Minute), End: &e})
	}
	call := line(mcp.Line{T: began.Add(time.Second), Call: rec.ToolCall{Event: rec.Event{Source: "mcp:files"}, Server: "files", Tool: "read"}})
	started := line(mcp.Line{T: began.Add(time.Second), Started: mcp.StartedByInitialize})
	gaveUp := end(mcp.SessionEnd{How: mcp.EndClientClosed, Began: began, Canceled: began.Add(31 * time.Second), Asked: true})
	three := 3
	for _, c := range []struct {
		name     string
		records  []string
		requests []rec.Request
		failed   string // in the failure's why; "" for none
		incomp   string // in Incomplete; "" for complete
	}{
		{name: "client gave up", records: []string{gaveUp}, failed: "MCP server files didn't start before the client gave up (31s)"},
		{name: "longest session names it", records: []string{gaveUp, end(mcp.SessionEnd{How: mcp.EndExited, Code: &three, Began: began, Asked: true})},
			failed: "MCP server files exited with code 3 before it started (180s)"},
		{name: "stopped", records: []string{end(mcp.SessionEnd{How: mcp.EndStopped, Began: began, Canceled: began.Add(2 * time.Minute), Asked: true})},
			failed: "hadn't started when its session was stopped (120s)"},
		{name: "exited by a signal", records: []string{end(mcp.SessionEnd{How: mcp.EndExited, Asked: true})}, failed: "MCP server files exited abnormally before it started"},
		{name: "no client asked it to start", records: []string{end(mcp.SessionEnd{How: mcp.EndClientClosed, Began: began})}},
		{name: "a session asked, one didn't", records: []string{end(mcp.SessionEnd{How: mcp.EndClientClosed, Began: began, Canceled: began.Add(2 * time.Minute)}), gaveUp},
			failed: "didn't start before the client gave up (31s)"},
		{name: "start failed, another served", records: []string{started + end(mcp.SessionEnd{How: mcp.EndExited, Asked: true}), end(mcp.SessionEnd{How: mcp.EndStartFailed, Error: "resource temporarily unavailable"})}},
		{name: "its traffic refused", records: []string{gaveUp}, requests: []rec.Request{{Event: rec.Event{Source: "mcp:files"}, Method: "GET", URL: "https://registry.test/x", Refused: rec.RefusedSpendCap}},
			incomp: "refused a request of its own"},
		{name: "its traffic blocked", records: []string{gaveUp}, requests: []rec.Request{{Event: rec.Event{Source: "mcp:files"}, Method: "GET", URL: "https://registry.test/x", Blocked: "no registry"}},
			incomp: `the guard "no registry"`},
		{name: "another's traffic refused", records: []string{gaveUp}, requests: []rec.Request{{Event: rec.Event{Source: "shell"}, Method: "GET", URL: "https://registry.test/x", Refused: rec.RefusedSpendCap}},
			failed: "didn't start before the client gave up"},
		{name: "kill failed", records: []string{call + end(mcp.SessionEnd{How: mcp.EndKillFailed, Error: "operation not permitted"})}, incomp: "couldn't end it"},
		{name: "start failed", records: []string{end(mcp.SessionEnd{How: mcp.EndStartFailed, Error: "no such file"})}, incomp: "couldn't start it"},
		{name: "started, no end", records: []string{started}, incomp: "no end"},
		{name: "started, lost lines", records: []string{started + end(mcp.SessionEnd{How: mcp.EndExited, Lost: 1, Error: "disk full"})}, incomp: "lost 1"},
		{name: "started", records: []string{started + end(mcp.SessionEnd{How: mcp.EndClientClosed, Began: began})}},
		{name: "a call without started", records: []string{call + end(mcp.SessionEnd{How: mcp.EndClientClosed, Began: began})}},
		{name: "an older end line", records: []string{end(mcp.SessionEnd{})}},
		{name: "one session started", records: []string{gaveUp, started + end(mcp.SessionEnd{How: mcp.EndExited})}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for i, b := range c.records {
				os.WriteFile(filepath.Join(dir, "files-"+string(rune('1'+i))+".tool-calls.jsonl"), []byte(b), 0o600)
			}
			r := &run{ctx: context.Background(), sb: newReadFailing(), rec: &rec.Record{Requests: c.requests},
				spec: Spec{MCP: []MCPServerSpec{{Name: "files", Cmd: []string{"files-mcp"}}}}, sidecars: recordSidecars{dir}}
			r.rec.ToolCalls = r.readToolCalls(true)
			r.mcpStarts()
			switch {
			case c.incomp != "":
				if !strings.Contains(r.rec.Incomplete, c.incomp) || len(r.rec.Failures) != 0 {
					t.Errorf("incomplete %q, failures %+v", r.rec.Incomplete, r.rec.Failures)
				}
			case c.failed != "":
				if r.rec.Incomplete != "" || len(r.rec.Failures) != 1 || !strings.Contains(r.rec.Failures[0].Why, c.failed) ||
					r.rec.Failures[0].What != `the MCP server "files" started (it answered initialize or took a tool call)` {
					t.Errorf("incomplete %q, failures %+v", r.rec.Incomplete, r.rec.Failures)
				}
			default:
				if r.rec.Incomplete != "" || len(r.rec.Failures) != 0 {
					t.Errorf("incomplete %q, failures %+v", r.rec.Incomplete, r.rec.Failures)
				}
			}
		})
	}
	// A run already incomplete records no failure.
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "files-1.tool-calls.jsonl"), []byte(gaveUp), 0o600)
	r := &run{ctx: context.Background(), sb: newReadFailing(), rec: &rec.Record{Incomplete: "interrupted"},
		spec: Spec{MCP: []MCPServerSpec{{Name: "files", Cmd: []string{"files-mcp"}}}}, sidecars: recordSidecars{dir}}
	r.readToolCalls(true)
	r.mcpStarts()
	if len(r.rec.Failures) != 0 {
		t.Errorf("an incomplete run: failures %+v", r.rec.Failures)
	}
}

// stopFailing fails mcp-host stop, as a sidecar whose servers can't be ended does.
type stopFailing struct{}

func (stopFailing) Exec(_ context.Context, _ string, argv []string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{ExitCode: 1, Stderr: []byte("mcp-host: a server's session didn't end")}, nil
}
func (stopFailing) Stop(context.Context) error { return nil }

// A stop that fails is a host fault: a server may still run, so the run is incomplete.
func TestMCPStopFailedIsIncomplete(t *testing.T) {
	r := &run{ctx: context.Background(), sb: newReadFailing(), rec: &rec.Record{},
		spec: Spec{MCP: []MCPServerSpec{{Name: "files", Cmd: []string{"files-mcp"}}}}, sidecars: stopFailing{}}
	r.stopMCP(context.Background())
	if !strings.Contains(r.rec.Incomplete, "couldn't be ended") {
		t.Errorf("incomplete %q", r.rec.Incomplete)
	}
}
