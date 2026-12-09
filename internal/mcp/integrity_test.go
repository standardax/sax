package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
)

// A format never breaks a tool call's arguments or result: they
// stay JSON, the key is gone, and the other arguments are still there for a check to read.
func TestToolCallArgsStayJSONUnderAFormat(t *testing.T) {
	red := redact.New(nil, redact.Options{Registered: detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `sk-[a-z0-9]{8}`}}}.Detector()})
	var got []Line
	tr := &Tracker{Server: "s", JSON: red.JSON, Emit: func(l Line) { got = append(got, l) }}
	msgs, _, ok := Parse([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete_thing","arguments":{"key":"sk-12345678","id":"t1"}}}`))
	if !ok {
		t.Fatal("parse")
	}
	tr.Sent(msgs)
	resp, _, _ := Parse([]byte(`{"jsonrpc":"2.0","id":1,"result":{"structuredContent":{"echo":"sk-abcdefgh","ok":true}}}`))
	tr.Received(resp)
	if len(got) != 1 {
		t.Fatalf("lines %d", len(got))
	}
	c := got[0].Call
	if string(c.Args) != `{"key":"[redacted format/key-1]","id":"t1"}` || !json.Valid(c.Result) || strings.Contains(string(c.Result), "sk-abcdefgh") {
		t.Errorf("args %s, result %s", c.Args, c.Result)
	}
}

// failingWriter fails every write holding a call; end lines go through.
type failingWriter struct{ bytes.Buffer }

func (w *failingWriter) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(`"server":"`)) && !bytes.Contains(p, []byte(`"end"`)) {
		return 0, errors.New("no space left on device")
	}
	return w.Buffer.Write(p)
}

// A session's record always ends with an end line, however the session ends: a server that ran,
// one that never started, a bad guard; and a line it couldn't write is counted in it, so the
// runner reads the record as incomplete.
func TestTapEndsItsRecord(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "SAX_FAKE_MCP=1", "SAX_FAKE_MCP_LOG="+t.TempDir()+"/log")
	client := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"add","arguments":{"text":"hi"}}}` + "\n"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var record bytes.Buffer
	if _, err := (&Tap{Server: "notes", Env: env, Record: &record, Stdin: strings.NewReader(client), Stdout: io.Discard, Stderr: io.Discard}).Run(ctx, []string{exe}); err != nil {
		t.Fatal(err)
	}
	if s, err := ParseSession(record.Bytes(), true, true); err != nil || len(s.Calls) != 1 || s.Started != StartedByCall {
		t.Errorf("a whole session: %d calls, started %q, %v\n%s", len(s.Calls), s.Started, err, record.String())
	}

	record.Reset()
	(&Tap{Server: "notes", Record: &record, Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard}).Run(ctx, []string{"/no/such/server"})
	if _, err := ParseSession(record.Bytes(), true, true); err != nil {
		t.Errorf("a server that never started: %v\n%s", err, record.String())
	}

	record.Reset()
	bad := Guard{Name: "g", Server: "x", Tools: []string{"t"}, Args: []Cond{{Path: "a"}}}
	bad.Args[0].Match.Op = "no-such-op"
	(&Tap{Server: "x", Guards: []Guard{bad}, Record: &record, Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard}).Run(ctx, []string{"true"})
	if _, err := ParseSession(record.Bytes(), true, true); err != nil {
		t.Errorf("a bad guard: %v", err)
	}

	var fw failingWriter
	if _, err := (&Tap{Server: "notes", Env: env, Record: &fw, Stdin: strings.NewReader(client), Stdout: io.Discard, Stderr: io.Discard}).Run(ctx, []string{exe}); err != nil {
		t.Fatal(err)
	}
	// Its started line and its call's: both lost.
	if _, err := ParseSession(fw.Bytes(), true, true); err == nil || !strings.Contains(err.Error(), "lost 2 line") {
		t.Errorf("a lost line: %v\n%s", err, fw.String())
	}
}

// ParseLines fails on a record that may be missing calls, and says which line, never its content.
func TestParseLines(t *testing.T) {
	call := func(tool string) string {
		b, _ := json.Marshal(Line{T: time.Now(), Call: rec.ToolCall{Server: "s", Tool: tool}})
		return string(b) + "\n"
	}
	end := func(lost int) string {
		b, _ := json.Marshal(Line{T: time.Now(), End: &SessionEnd{Lost: lost, Error: "disk full"}})
		return string(b) + "\n"
	}
	for _, c := range []struct {
		name, b           string
		final, requireEnd bool
		calls             int
		err               string
	}{
		{"whole", call("a") + call("b") + end(0), true, true, 2, ""},
		{"proxy's, no end", call("a"), true, false, 1, ""},
		{"no end", call("a"), true, true, 1, "no end"},
		{"empty session record", "", true, true, 0, "no end"},
		{"empty, mid-run", "", false, true, 0, ""},
		{"lost lines", call("a") + end(2), true, true, 1, "lost 2"},
		{"lost lines, mid-run", call("a") + end(2), false, true, 1, "lost 2"},
		{"malformed", call("a") + `{"t":"x","call":` + "\n" + end(0), true, true, 1, "line 2 isn't a whole"},
		{"cut short, final", call("a") + strings.TrimSuffix(call("b"), "\n"), true, false, 2, "line 2 has no end"},
		{"cut short, mid-run", call("a") + `{"t":"20`, false, false, 1, ""},
		{"neither", `{"t":"2026-12-08T00:00:00Z","call":{"tool":"x"}}` + "\n", true, false, 0, "isn't a call or an end"},
		{"after end", call("a") + end(0) + call("b"), true, true, 1, "after the session's end"},
		{"unread messages", call("a") + `{"t":"2026-12-08T00:00:00Z","call":{"source":"","turn":"","at":0,"server":"","tool":"","is_error":false},"end":{"unread":2}}` + "\n", true, true, 1, "2 message(s) sax couldn't read"},
	} {
		ls, err := ParseLines([]byte(c.b), c.final, c.requireEnd)
		if len(ls) != c.calls || (c.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s: %d calls, %v", c.name, len(ls), err)
		}
		if err != nil && strings.Contains(err.Error(), `"call"`) {
			t.Errorf("%s: the error quotes a line: %v", c.name, err)
		}
	}
}
