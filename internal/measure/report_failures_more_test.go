package measure

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/verdict"
)

// writeRun writes a run folder with its record and, unless v is nil, its verdict.
func writeFailRun(t *testing.T, d string, r rec.Record, v *verdict.Run) {
	t.Helper()
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]any{"record.json": r}
	if v != nil {
		files["verdict.json"] = v
	}
	for name, x := range files {
		b, _ := json.Marshal(x)
		if err := os.WriteFile(filepath.Join(d, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func failuresText(t *testing.T, st store.Store, dirs []string, asJSON bool) string {
	t.Helper()
	var b bytes.Buffer
	if err := RunFailures(context.Background(), &b, Suite{}, st, dirs, ReportOptions{JSON: asJSON}); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// Past the samples, the rows not counted and then whole failures are dropped: the output stays
// under 32 KiB whatever the runs hold.
func TestFailuresCappedNotCounted(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("the sandbox went away ", 40)
	for i := 0; i < 200; i++ {
		writeFailRun(t, filepath.Join(dir, fmt.Sprintf("inc%03d", i)), rec.Record{Case: fmt.Sprintf("use/i%d", i), Incomplete: long}, &verdict.Run{})
	}
	for i := 0; i < 200; i++ {
		writeFailRun(t, filepath.Join(dir, fmt.Sprintf("f%03d", i)), rec.Record{Case: fmt.Sprintf("use/f%d", i)},
			&verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Description: "step " + fmt.Sprint(i) + " " + long, Applied: true}}})
	}
	for _, asJSON := range []bool{false, true} {
		out := failuresText(t, store.Local{}, []string{dir}, asJSON)
		if len(out) > failuresCap || !strings.Contains(out, "runcated") {
			t.Errorf("json %v: %d bytes, truncated noted: %v", asJSON, len(out), strings.Contains(out, "runcated"))
		}
		if asJSON && !json.Valid([]byte(out)) {
			t.Error("truncated JSON isn't JSON")
		}
	}
}

// Every field from the record is cleaned, and cleaned before it's cut, so a key at the cut doesn't
// leave a fragment.
func TestFailuresCleanEverything(t *testing.T) {
	dir := t.TempDir()
	key := "sk-" + "abcdefghijklmnopqrstuvwx"
	edge := strings.Repeat("x", 2*excerptLen-6) + " " + key // the key straddles clipLong's cut
	writeFailRun(t, filepath.Join(dir, "inc"), rec.Record{Case: "use/inc", Incomplete: "lost: " + key}, &verdict.Run{})
	writeFailRun(t, filepath.Join(dir, "edge"), rec.Record{Case: "use/edge", Incomplete: edge}, &verdict.Run{})
	writeFailRun(t, filepath.Join(dir, "ev"), rec.Record{Case: "use/ev",
		Commands:  []rec.Command{{Line: edge, ExitCode: 1}},
		Edits:     []rec.Edit{{Op: "write", Path: "/work/" + key + ".txt"}},
		ToolCalls: []rec.ToolCall{{Server: "s", Tool: key, Blocked: "guard " + key}},
		Requests:  []rec.Request{{Method: "GET", URL: "https://api.x.com/", Status: 401, Blocked: "g " + key}},
		Turns:     []rec.Turn{{Name: "start", N: 1, Reply: "Authorization: Basic dXNlcjpwYXNzd29yZDEyMw=="}},
	}, &verdict.Run{Assertions: []verdict.Assertion{{Kind: "never", Description: "d", Applied: true, Matched: []verdict.Event{
		{Kind: "command", Index: 0}, {Kind: "edit", Index: 0}, {Kind: "tool_call", Index: 0}, {Kind: "request", Index: 0}, {Kind: "file", Path: key}}}}})
	for _, asJSON := range []bool{false, true} {
		out := failuresText(t, store.Local{}, []string{dir}, asJSON)
		for _, leak := range []string{"sk-abcd", "sk-ab", "dXNlcjpwYXNzd29yZDEyMw"} {
			if strings.Contains(out, leak) {
				t.Errorf("json %v: %q in:\n%s", asJSON, leak, out)
			}
		}
	}
}

// Two assertions with one description but different names or roles are two rows.
func TestFailuresKeyedByNameAndRole(t *testing.T) {
	dir := t.TempDir()
	writeFailRun(t, filepath.Join(dir, "r"), rec.Record{Case: "use/c"}, &verdict.Run{Assertions: []verdict.Assertion{
		{Kind: "require", Proves: true, Description: "d", Name: "a", Applied: true},
		{Kind: "require", Proves: true, Description: "d", Name: "b", Applied: true},
		{Kind: "require", Proves: true, Description: "d", Name: "b", Role: verdict.RoleAdvises, Applied: true}}})
	var rep failuresReport
	if err := json.Unmarshal([]byte(failuresText(t, store.Local{}, []string{dir}, true)), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Failures) != 3 {
		t.Errorf("%d rows, want 3: %+v", len(rep.Failures), rep.Failures)
	}
}

// relocated serves a local folder under another run ID, as a remote store does: nothing at the
// run ID's path on disk.
type relocated struct {
	store.Local
	id, dir string
}

func (s relocated) local(p string) string { return filepath.Join(s.dir, strings.TrimPrefix(p, s.id)) }
func (s relocated) RunFiles(ctx context.Context, prefix string) ([]string, error) {
	fs, err := s.Local.RunFiles(ctx, s.local(prefix))
	for i, f := range fs {
		fs[i] = s.id + strings.TrimPrefix(f, filepath.ToSlash(s.dir))
	}
	return fs, err
}
func (s relocated) List(ctx context.Context, prefix string) ([]string, error) {
	fs, err := s.Local.List(ctx, s.local(prefix))
	for i, f := range fs {
		fs[i] = s.id + strings.TrimPrefix(f, filepath.ToSlash(s.dir))
	}
	return fs, err
}
func (s relocated) ReadFile(ctx context.Context, runID, name string) ([]byte, error) {
	return s.Local.ReadFile(ctx, s.local(runID), name)
}

// The turn file is found through the store, not the local disk.
func TestFailuresTurnFileThroughStore(t *testing.T) {
	dir := t.TempDir()
	d := filepath.Join(dir, "r")
	writeFailRun(t, d, rec.Record{Case: "use/c", Turns: []rec.Turn{{Name: "start", N: 1, Reply: "done"}}},
		&verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Description: "d", Applied: true}}})
	os.MkdirAll(filepath.Join(d, "turns"), 0o755)
	os.WriteFile(filepath.Join(d, "turns", "1-start.jsonl"), []byte("{}\n"), 0o644)
	st := relocated{id: "remote/runs", dir: dir}
	out := failuresText(t, st, []string{"remote/runs"}, false)
	if !strings.Contains(out, "\n  remote/runs/r\n") || !strings.Contains(out, "Files: record.json, verdict.json, turns/1-start.jsonl\n") {
		t.Errorf("no turn file:\n%s", out)
	}
}

// A verdict.json that can't be read for another reason than being missing says so.
func TestVerdictReadErrorNamed(t *testing.T) {
	dir := t.TempDir()
	d := filepath.Join(dir, "r")
	writeFailRun(t, d, rec.Record{Case: "use/c"}, nil)
	if err := os.Mkdir(filepath.Join(d, "verdict.json"), 0o755); err != nil { // a folder: unreadable as a file
		t.Fatal(err)
	}
	out := failuresText(t, store.Local{}, []string{dir}, false)
	if strings.Contains(out, "no verdict.json") || !strings.Contains(out, "verdict.json") {
		t.Errorf("%s", out)
	}
}

// Every event kind a verdict names (internal/verdict's Event.Kind list) has a case in
// describeEvent, or is listed here as shown only as "see record.json": a new kind can't be left
// out of report -failures unnoticed (docs/internals/evaluation.md, "Adding an event kind").
func TestFailuresReportKnowsEveryKind(t *testing.T) {
	recordOnly := map[string]bool{"skill": true, "read": true, "email": true, "grade_request": true,
		"exercise_request": true, "exercise_answer": true, "verify_read": true}
	vb, err := os.ReadFile("../verdict/verdict.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`Kind +string +` + "`" + `json:"kind"` + "`" + ` +// ("request".+)`).FindSubmatch(vb) // Event's, not Assertion's
	if m == nil {
		t.Fatal("verdict.Event.Kind's list not found")
	}
	fb, err := os.ReadFile("report_failures.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(fb)
	start := strings.Index(src, "func (cl cleaner) describeEvent(")
	body := src[start : start+strings.Index(src[start:], "\n}\n")]
	cases := map[string]bool{}
	for _, c := range regexp.MustCompile(`case ([^:]+):`).FindAllStringSubmatch(body, -1) {
		for _, k := range regexp.MustCompile(`"([a-z_]+)"`).FindAllStringSubmatch(c[1], -1) {
			cases[k[1]] = true
		}
	}
	kinds := regexp.MustCompile(`"([a-z_]+)"`).FindAllStringSubmatch(string(m[1]), -1)
	if len(kinds) < 5 {
		t.Fatalf("kinds %q", m[1])
	}
	for _, k := range kinds {
		if !cases[k[1]] && !recordOnly[k[1]] {
			t.Errorf("event kind %q: no case in describeEvent, and not listed as shown only as \"see record.json\"", k[1])
		}
	}
}
