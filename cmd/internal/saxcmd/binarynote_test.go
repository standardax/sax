package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Run as sax-check, a command line prints one note at most: an old form's (which names the new
// form), else the binary's new name; help, -h and -version print none. Run as sax, a form that
// isn't old prints none. Under --format json the note is a warning, never a stderr line.
func TestBinaryNote(t *testing.T) {
	dir := t.TempDir()
	b, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "tasks.json")
	if err := os.WriteFile(cfg, b, 0o600); err != nil {
		t.Fatal(err)
	}
	old := execOp
	defer func() { execOp, invokedAs = old, "sax" }()
	execOp = func(_ context.Context, o op, stdout, stderr io.Writer) int { return 0 }
	notes := func(stderr string) (n int, binary bool) {
		for _, l := range strings.Split(stderr, "\n") {
			if strings.HasPrefix(l, "note:") {
				n++
				binary = binary || l == binaryNote
			}
		}
		return n, binary
	}
	for _, c := range []struct {
		name, line    string
		n             int
		binary, asSax bool
	}{
		{"unchanged form", "-config " + cfg, 1, true, false},
		{"old form", "-config " + cfg + " -static-only", 1, false, false},
		{"help", "help", 0, false, false},
		{"-h", "-config " + cfg + " -h", 0, false, false},
		{"-version", "-version", 0, false, false},
		{"as sax", "-config " + cfg, 0, false, true},
	} {
		invokedAs = oldName
		if c.asSax {
			invokedAs = "sax"
		}
		var out, errb bytes.Buffer
		entry(context.Background(), strings.Fields(c.line), &out, &errb)
		if n, binary := notes(errb.String()); n != c.n || binary != c.binary {
			t.Errorf("%s: %d notes (binary %t), want %d (%t):\n%s", c.name, n, binary, c.n, c.binary, errb.String())
		}
	}
	invokedAs = oldName
	var out, errb bytes.Buffer
	entry(context.Background(), []string{"-config", cfg, "--format", "json"}, &out, &errb)
	var res struct{ Warnings []string }
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || len(res.Warnings) != 1 || res.Warnings[0] != binaryNote || strings.Contains(errb.String(), "note:") {
		t.Errorf("--format json: %v %q, stderr %q", err, res.Warnings, errb.String())
	}

	for _, c := range []struct {
		line   string
		report bool
	}{{"doctor --for discover", true}, {"instructions", true}, {"config check", true}, {"config schema", false}, {"config expand", false}} {
		if o, _ := commandOp(strings.Fields(c.line), aliasLowering); reportJSON(o) != c.report {
			t.Errorf("%s: reportJSON %t", c.line, !c.report)
		}
	}
	for _, c := range []struct{ in, want string }{
		{`{"ok":true}`, `{"ok":true,"warnings":["n"]}`},
		{"{\n  \"ok\": true\n}", "{\n  \"ok\": true,\"warnings\":[\"n\"]}"},
		{`{}`, `{"warnings":["n"]}`},
		{`{"warnings":[]}`, `{"warnings":[]}`},
		{`[1]`, `[1]`},
	} {
		got := withWarnings(c.in, []string{"n"})
		if got != c.want || !json.Valid([]byte(got)) {
			t.Errorf("withWarnings(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := withWarnings(`{"ok":true}`, nil); got != `{"ok":true}` {
		t.Errorf("no notes: %q", got)
	}
}
