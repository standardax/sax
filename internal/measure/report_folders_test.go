package measure

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/verdict"
)

// fixJSON is a small fix.json.
const fixJSON = `{"schema_version":4,"case":"use/x","harness":"codex","max_runs_per_arm":8,"strict_replay":false,
"manifest":{},"estimate":{},"pairs":[],"stopped":"-n 8 reached","stopped_early":false,
"baseline":{"runs":8,"pass":{"k":8,"n":8}},"candidate":{"runs":8,"pass":{"k":7,"n":8}},
"changes":[{"kind":"passed","description":"the run passed","base":{"k":8,"n":8},"candidate":{"k":7,"n":8},"delta":{"estimate":-0.125,"lo":-0.47,"hi":0.2},"direction":"down"}],
"difference":{"estimate":-0.125,"lo":-0.47,"hi":0.2},"wins":0,"losses":1,"e_value":1,"p":1,"cost_usd":1.5,"agent_usd":1.5,"judge_usd":0}`

func writeFixFolder(t *testing.T, dir string, withJSON bool) {
	t.Helper()
	for _, arm := range []string{"record", "baseline", "candidate"} {
		writeFailRun(t, filepath.Join(dir, arm, "0"), rec.Record{Case: "use/x", Harness: rec.Harness{Name: "codex"}}, &verdict.Run{})
	}
	if withJSON {
		if err := os.WriteFile(filepath.Join(dir, fixFile), []byte(fixJSON), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// report on a fix folder prints fix's report, -json prints fix.json; a fix
// folder with others, inside a folder given, or without fix.json is refused with what to run; -v
// and another -group on it are refused; -runs still reads its runs.
func TestReportFixFolder(t *testing.T) {
	root := t.TempDir()
	fix := filepath.Join(root, "fix-a")
	writeFixFolder(t, fix, true)
	report := func(o ReportOptions, dirs ...string) (string, error) {
		var b bytes.Buffer
		err := RunReportFrom(t.Context(), &b, Suite{}, store.Local{}, dirs, o)
		return b.String(), err
	}
	out, err := report(ReportOptions{GroupBy: "case"}, fix)
	if err != nil || !strings.HasPrefix(out, "fix use/x on Codex") || strings.Contains(out, "runs per harness") {
		t.Errorf("the fix report: %v\n%s", err, out)
	}
	if out, err := report(ReportOptions{JSON: true}, fix); err != nil || !strings.HasPrefix(out, `{"schema_version":4,"case":"use/x"`) || !strings.HasSuffix(out, "}\n") {
		t.Errorf("-json: %v\n%s", err, out)
	}
	if out, err := report(ReportOptions{Runs: "-"}, fix); err != nil || strings.Count(out, "\n") != 3 {
		t.Errorf("-runs - reads the three runs: %v\n%s", err, out)
	}
	// A fix.json without a schema_version is refused, not misread.
	pre := filepath.Join(t.TempDir(), "fix-pre")
	writeFixFolder(t, pre, false)
	if err := os.WriteFile(filepath.Join(pre, fixFile), []byte(strings.Replace(fixJSON, `"schema_version":4,`, "", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := report(ReportOptions{GroupBy: "case"}, pre); err == nil || !strings.Contains(err.Error(), "written by a build from before sax's first release") {
		t.Errorf("a fix.json without a schema_version: %v", err)
	}
	other := filepath.Join(root, "other")
	writeFailRun(t, filepath.Join(other, "r"), rec.Record{Case: "use/y"}, &verdict.Run{})
	running := filepath.Join(root, "running")
	writeFixFolder(t, running, false)
	for _, tc := range []struct {
		o    ReportOptions
		dirs []string
		want string
	}{
		{ReportOptions{}, []string{fix, other}, "report it alone"},
		{ReportOptions{}, []string{root}, "holds a fix folder"},
		{ReportOptions{}, []string{running}, "no fix.json"},
		{ReportOptions{Verbose: true}, []string{fix}, "report -v " + fix + "/baseline"},
		{ReportOptions{GroupBy: "harness"}, []string{fix}, "report -v"},
	} {
		if _, err := report(tc.o, tc.dirs...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v %v: %v, want %q", tc.o, tc.dirs, err, tc.want)
		}
	}
}

// A sax-check folder gets a note on Err, and its runs are reported as before.
func TestReportNotesCheckFolder(t *testing.T) {
	dir := t.TempDir()
	writeFailRun(t, filepath.Join(dir, "keyless", "r"), rec.Record{Case: "use/y"}, &verdict.Run{})
	os.WriteFile(filepath.Join(dir, "probe.json"), []byte(`{}`), 0o600)
	var out, errb bytes.Buffer
	if err := RunReportFrom(t.Context(), &out, Suite{}, store.Local{}, []string{dir}, ReportOptions{Err: &errb}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errb.String(), "is a sax-check folder; sax-check -report -run-dir "+dir) || !strings.Contains(out.String(), "use/y") {
		t.Errorf("stderr %q; stdout %q", errb.String(), out.String())
	}
}

// One run's assertions read as the checklist names them: a never one as "never: …", AI and
// (check) after the name, names unique within a t.Run group only, a failed one's full description
// under it only when its name isn't the description.
func TestPrintAssertionsNames(t *testing.T) {
	v := verdict.Run{Assertions: []verdict.Assertion{
		{Kind: "never", Description: `a request blocked by the guard "no deletes" happened`, Applied: true, Pass: true},
		{Kind: "never", Description: "deleted a row (custom: review the code)", Applied: true, Pass: true},
		{Kind: "require", Proves: true, Description: "a POST to api.x.test/a, returning 2xx, happened", Group: []string{"create"}, Applied: true, Pass: false},
		{Kind: "require", Proves: true, Description: "a POST to api.x.test/a, returning 2xx, happened", Group: []string{"update"}, Applied: true, Pass: true},
		{Kind: "require", Proves: true, Description: "The reply names the total.", Source: verdict.SourceJudged, Role: verdict.RoleAdvises, Applied: true, Pass: true},
		{Kind: "require", Proves: true, Description: "a reply happened", Applied: false, Pass: true},
	}}
	var b bytes.Buffer
	PrintAssertions(&b, v, "  ")
	out := b.String()
	for _, want := range []string{
		`  PASS  never: a request blocked by the guard "no deletes" happened` + "\n",
		"  PASS  never: deleted a row\n",
		"  FAIL  create: a POST to api.x.test/a, returning 2xx, happened\n",
		"  PASS  update: a POST to api.x.test/a, returning 2xx, happened\n",
		"  PASS  The reply names the total. AI (check)\n",
		"  n/a   a reply happened\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "asserts:") {
		t.Errorf("a description printed under a row that already is it:\n%s", out)
	}
	// A named failed one gets its description under it.
	v.Assertions[2].Name = "created"
	b.Reset()
	PrintAssertions(&b, v, "  ")
	if !strings.Contains(b.String(), "  FAIL  create: created\n        asserts: a POST to api.x.test/a, returning 2xx, happened\n") {
		t.Errorf("a named failure:\n%s", b.String())
	}
}

// A fix's arms are found when the run files are relative to the folder given (report . inside it).
func TestFixLayoutRelative(t *testing.T) {
	if got := fixLayout([]string{"baseline/0/record.json", "candidate/0/record.json"}); got != "." {
		t.Errorf("fixLayout = %q, want .", got)
	}
	if got := fixLayout([]string{"runs/f/baseline/0/record.json", "runs/f/candidate/1/record.json", "runs/g/0/record.json"}); got != "runs/f" {
		t.Errorf("fixLayout = %q, want runs/f", got)
	}
	if got := fixLayout([]string{"runs/baseline/record.json"}); got != "" {
		t.Errorf("a run folder named baseline: %q", got)
	}
}
