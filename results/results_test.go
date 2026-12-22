package results

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/verdict"
)

// Run files in the shape sax writes them (testdata/runs: a fix candidate, a validate run and a pick
// run, on made-up products, with placeholders and tokens redacted) read into the exported types with
// every field known, and write back as the same JSON: the types cover what sax writes. A field sax
// adds to a file and the types lacked would fail here.
func TestRealFilesRoundTrip(t *testing.T) {
	files := map[string]func() any{
		"fix/selection.json":                                          func() any { return new(Selection) },
		"fix/candidate/0/record.json":                                 func() any { return new(Record) },
		"fix/candidate/0/verdict.json":                                func() any { return new(Verdict) },
		"validate/use_identify-trigger/record.json":                   func() any { return new(Record) },
		"validate/use_identify-trigger/verdict.json":                  func() any { return new(Verdict) },
		"pick/small-press/claude-code/research/0/classification.json": func() any { return new(Classification) },
	}
	for name, mk := range files {
		raw, err := os.ReadFile(filepath.Join("testdata", "runs", name))
		if err != nil {
			t.Fatal(err)
		}
		v := mk()
		if err := strictDecode(raw, v); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		back, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var a, b any
		json.Unmarshal(raw, &a)
		json.Unmarshal(back, &b)
		if !reflect.DeepEqual(dropZero(a), dropZero(b)) {
			t.Errorf("%s doesn't write back as it was read", name)
		}
	}
}

// strictDecode decodes raw into v with every field known.
func strictDecode(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// Files written in version 1 (testdata/runs-v1), by a build from before sax's first release, are
// refused, not misread: this sax reads only version 4.
func TestVersion1FilesRefused(t *testing.T) {
	const want = "written by a build from before sax's first release"
	for _, dir := range []string{"fix/candidate/0", "validate/use_identify-trigger", "pick/small-press/claude-code/research/0"} {
		if _, err := Load(filepath.Join("testdata", "runs-v1", dir)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", dir, err)
		}
	}
	if _, err := LoadSelection(filepath.Join("testdata", "runs-v1", "fix")); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("fix/selection.json: %v", err)
	}
}

// dropZero removes what omitempty may leave out (false, 0, "", null, empty lists and objects), so
// a file written with a zero value present compares equal to its re-encoding.
func dropZero(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			if e = dropZero(e); !isZero(e) {
				out[k] = e
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = dropZero(e)
		}
		return out
	}
	return v
}

func isZero(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case bool:
		return !x
	case float64:
		return x == 0
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

// Walk finds every run folder under a root, and nothing inside one; Load reads each file there,
// and LoadSelection the folder's selection.json.
func TestWalkAndLoad(t *testing.T) {
	runs, err := Walk(filepath.Join("testdata", "runs"))
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, r := range runs {
		dirs = append(dirs, filepath.ToSlash(strings.TrimPrefix(r.Dir, filepath.Join("testdata", "runs")+string(filepath.Separator))))
	}
	if strings.Join(dirs, " ") != "fix/candidate/0 pick/small-press/claude-code/research/0 validate/use_identify-trigger" {
		t.Fatalf("run folders %v", dirs)
	}
	fix, pick, val := runs[0], runs[1], runs[2]
	if fix.Record == nil || fix.Record.Case != "use/quote" || fix.Record.Harness.Name != "claude-code" || fix.Verdict == nil || len(fix.Verdict.Assertions) == 0 {
		t.Errorf("the fix's candidate run: %+v", fix)
	}
	if pick.Classification == nil || pick.Record != nil || pick.Classification.Mode != "research" || !pick.Classification.Classified {
		t.Errorf("the pick run: %+v", pick)
	}
	if val.Record == nil || len(val.Record.Requests) == 0 || val.Passed() != (val.Verdict.Passed() && val.Record.Incomplete == "") {
		t.Errorf("the validate run: %+v", val.Record)
	}
	sel, err := LoadSelection(filepath.Join("testdata", "runs", "fix"))
	if err != nil || sel == nil || sel.Command != "fix" || len(sel.Selected) != 1 || sel.Selected[0].Case != "use/quote" {
		t.Errorf("selection %+v %v", sel, err)
	}
	if sel, err := LoadSelection(t.TempDir()); sel != nil || err != nil {
		t.Errorf("no selection.json: %+v %v", sel, err)
	}
	if _, err := Load(t.TempDir()); err == nil || !strings.Contains(err.Error(), "not a run folder") {
		t.Errorf("an empty folder: %v", err)
	}
	bad := t.TempDir()
	os.WriteFile(filepath.Join(bad, RecordFile), []byte("{"), 0o600)
	if _, err := Load(bad); err == nil || !strings.Contains(err.Error(), "record.json") {
		t.Errorf("a broken record.json: %v", err)
	}
}

// A file that is JSON null (or only whitespace around it) is an error, not an empty file that
// reads as a passed run.
func TestLoadRejectsNull(t *testing.T) {
	for _, f := range []string{RecordFile, VerdictFile, ClassificationFile, SelectionFile} {
		dir := t.TempDir()
		if f != RecordFile {
			if err := os.WriteFile(filepath.Join(dir, RecordFile), []byte(`{"case":"use/x","schema_version":4}`), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, f), []byte(" null\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var err error
		if f == SelectionFile {
			_, err = LoadSelection(dir)
		} else {
			_, err = Load(dir)
		}
		if err == nil || !strings.Contains(err.Error(), "null") {
			t.Errorf("%s null: %v", f, err)
		}
	}
}

// record.json and verdict.json carry a schema_version: this sax reads version 4 alone. A newer
// one is refused rather than misread, and so is a file without one or with one below 4 (a build
// from before sax's first release wrote it). Both are always written in this version.
func TestSchemaVersion(t *testing.T) {
	for _, tc := range []struct {
		record, verdict string
		ok              bool
	}{
		{`{"case":"use/x"}`, `{"assertions":[],"schema_version":4}`, false},
		{`{"case":"use/x","schema_version":4}`, `{"assertions":[]}`, false},
		{`{"case":"use/x","schema_version":1}`, `{"assertions":[],"schema_version":4}`, false},
		{`{"case":"use/x","schema_version":0}`, `{"assertions":[],"schema_version":4}`, false},
		{`{"case":"use/x","schema_version":2}`, `{"assertions":[],"schema_version":2}`, false},
		{`{"case":"use/x","schema_version":3}`, `{"assertions":[],"schema_version":3}`, false},
		{`{"case":"use/x","schema_version":3}`, `{"assertions":[],"schema_version":4}`, false},
		{`{"case":"use/x","schema_version":4}`, `{"assertions":[],"schema_version":3}`, false},
		{`{"case":"use/x","schema_version":4}`, `{"assertions":[],"schema_version":4}`, true},
		{`{"case":"use/x","schema_version":5}`, `{"assertions":[],"schema_version":4}`, true}, // 4 still reads
		{`{"case":"use/x","schema_version":4}`, `{"assertions":[],"schema_version":5}`, true}, // a v4 folder judged again
		{`{"case":"use/x","schema_version":5}`, `{"assertions":[],"schema_version":5}`, true},
		{`{"case":"use/x","schema_version":6}`, `{"assertions":[],"schema_version":5}`, false},
		{`{"case":"use/x","schema_version":4}`, `{"assertions":[],"schema_version":99}`, false},
		{`{"case":"use/x","schema_version":4}`, `{"assertions":[],"schema_version":"1"}`, false},
		{`{"case":"use/x","schema_version":-1}`, `{"assertions":[],"schema_version":4}`, false},
		{`{"case":"use/x","schema_version":null}`, `{"assertions":[],"schema_version":4}`, false},
		{`{"case":"use/x","schema_version":4}`, `{"assertions":[],"schema_version":null}`, false},
	} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, RecordFile), []byte(tc.record), 0o644)
		os.WriteFile(filepath.Join(dir, VerdictFile), []byte(tc.verdict), 0o644)
		_, err := Load(dir)
		if (err == nil) != tc.ok {
			t.Errorf("%s / %s: %v", tc.record, tc.verdict, err)
		}
	}
	// A pick run's classification.json, which may carry the classifier's cache_write, is refused when newer too.
	for v, ok := range map[int]bool{3: false, 4: true, 5: true, 6: false} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, ClassificationFile), []byte(fmt.Sprintf(`{"schema_version":%d,"study":"s"}`, v)), 0o644)
		if _, err := Load(dir); (err == nil) != ok {
			t.Errorf("classification.json version %d: %v", v, err)
		}
	}
	b, err := json.Marshal(Verdict{})
	if err != nil || !strings.Contains(string(b), `"schema_version":5`) {
		t.Errorf("a verdict is written as %s (%v)", b, err)
	}
	// A record is stamped as a verdict is, with the same version.
	b, err = json.Marshal(Record{Case: "use/x"})
	if err != nil || !strings.Contains(string(b), fmt.Sprintf(`"schema_version":%d`, SchemaVersion)) {
		t.Errorf("a record is written as %.80s (%v)", b, err)
	}
	b, _ = json.Marshal(&Record{Case: "use/x", SchemaVersion: 1})
	if !strings.Contains(string(b), `"schema_version":5`) {
		t.Errorf("a *Record read in version 1 is written as %.80s, want version 5", b)
	}
	if SchemaVersion != 5 {
		t.Errorf("SchemaVersion %d", SchemaVersion)
	}
}

// A verdict.json that carries incomplete is honored: its run doesn't pass, whatever its assertions
// say. One without it passes as its assertions say.
func TestIncompleteVerdictsDontPass(t *testing.T) {
	for _, tc := range []struct {
		name, verdict string
		passed        bool
		incomplete    string
	}{
		{"complete", `{"schema_version":4,"assertions":[{"kind":"require","description":"a","applied":true,"holds":true,"pass":true}],"passed":true}`, true, ""},
		{"incomplete", `{"schema_version":4,"assertions":[{"kind":"require","description":"a","applied":true,"holds":true,"pass":true}],"incomplete":"no deciding assertion applied"}`, false, "no deciding assertion applied"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, RecordFile), []byte(`{"case":"use/x","schema_version":4}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, VerdictFile), []byte(tc.verdict), 0o644); err != nil {
			t.Fatal(err)
		}
		r, err := Load(dir)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if r.Passed() != tc.passed || r.Verdict.Incomplete != tc.incomplete {
			t.Errorf("%s: passed %v, incomplete %q; want %v, %q", tc.name, r.Passed(), r.Verdict.Incomplete, tc.passed, tc.incomplete)
		}
	}
}

// A run folder Walk can't look into is an error, not a folder skipped silently.
func TestWalkUnreadable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	root := t.TempDir()
	locked := filepath.Join(root, "a", "0")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, RecordFile), []byte(`{"case":"use/x","schema_version":4}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o600); err != nil { // listable no more: Stat inside fails
		t.Fatal(err)
	}
	defer os.Chmod(locked, 0o755)
	// A run found before the unreadable folder is returned with the error, as Walk's doc says.
	good := filepath.Join(root, "0-first")
	if err := os.MkdirAll(good, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(good, RecordFile), []byte(`{"case":"use/y","schema_version":4}`), 0o644); err != nil {
		t.Fatal(err)
	}
	runs, err := Walk(root)
	if err == nil {
		t.Error("Walk skipped a run it couldn't read")
	}
	if len(runs) != 1 || runs[0].Record.Case != "use/y" {
		t.Errorf("the runs read before the error: %+v", runs)
	}
}

// OutcomeOf reads a run's outcome check from its verdict, with or without its record, and
// Calibrate checks a judge only against a person's pass and fail labels.
func TestOutcomeOf(t *testing.T) {
	v := &Verdict{Assertions: []Assertion{
		{Kind: "require", Description: "It prints the title.", Group: []string{"outcome"}, Applied: true, Pass: true, Holds: true,
			Reads: "judge", Source: "judged", Role: "decides", Judge: &verdict.JudgeRun{Model: "m"}, Proves: true},
	}}
	o := OutcomeOf(Run{Dir: "use/x/codex/0", Verdict: v})
	if o.Verdict != "passed" || o.Outcome != "passed" || o.DecidedBy != "judge" || o.OutcomeChecked || o.Judge == nil {
		t.Errorf("verdict only: %+v", o)
	}
	if o := OutcomeOf(Run{Verdict: &Verdict{Assertions: []Assertion{{Kind: "require", Applied: true, Pass: true, Role: "decides"}}}}); o.Outcome != "not_configured" {
		t.Errorf("no outcome check: %+v", o)
	}
	fail := o
	fail.Dir, fail.Verdict, fail.Outcome, fail.Judge = "use/x/codex/1", "failed", "failed", &OutcomeJudge{Criteria: o.Judge.Criteria, Model: "m", Graded: true}
	outs := []RunOutcome{o, fail}
	labels := map[string]string{"use/x/codex/0": "pass", "use/x/codex/1": "fail"}
	if cal := Calibrate(outs, labels); len(cal) != 1 || cal[0].Calibrated || outs[0].OutcomeChecked || cal[0].Agreed != 2 {
		t.Errorf("one label of each calibrates nothing: %+v %+v", cal, outs)
	}
	for i := 2; i < 2*MinCalibrationLabels; i++ {
		x := o
		if i%2 == 1 {
			x = fail
		}
		x.Dir = "use/x/codex/" + strconv.Itoa(i)
		outs = append(outs, x)
		labels[x.Dir] = map[bool]string{true: "pass", false: "fail"}[i%2 == 0]
	}
	if cal := Calibrate(outs, labels); len(cal) != 1 || !cal[0].Calibrated || !outs[0].OutcomeChecked {
		t.Errorf("five of each: %+v %+v", cal, outs)
	}
}

// A run that isn't graded never reads "failed": its verdict is its state (void, not graded), from
// the record when there is one, else the verdict's saved state; a run not judged is void when its
// record is incomplete, else not graded.
func TestOutcomeOfUngraded(t *testing.T) {
	held := []Assertion{{Kind: "require", Applied: true, Pass: true, Holds: true, Role: "decides", Proves: true}}
	for _, tc := range []struct {
		name string
		r    Run
		want string
	}{
		{"keyless", Run{Record: &Record{Case: "use/x"}, Verdict: &Verdict{Keyless: true, Assertions: held}}, "not_graded"},
		{"nothing proved", Run{Record: &Record{Case: "use/x"}, Verdict: &Verdict{Assertions: []Assertion{{Kind: "require", Applied: true, Pass: true, Holds: true}}}}, "not_graded"},
		{"incomplete record", Run{Record: &Record{Case: "use/x", Incomplete: "timeout"}, Verdict: &Verdict{Assertions: held}}, "void"},
		{"a saved void, no record", Run{Verdict: &Verdict{State: verdict.StateVoid, Assertions: held}}, "void"},
		{"not judged", Run{Record: &Record{Case: "use/x"}}, "not_graded"},
		{"not judged, incomplete", Run{Record: &Record{Case: "use/x", Incomplete: "timeout"}}, "void"},
		{"failed", Run{Record: &Record{Case: "use/x"}, Verdict: &Verdict{Assertions: []Assertion{{Kind: "require", Applied: true, Role: "decides", Proves: true}}}}, "failed"},
		{"passed", Run{Record: &Record{Case: "use/x"}, Verdict: &Verdict{Assertions: held}}, "passed"},
	} {
		if got := OutcomeOf(tc.r).Verdict; got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
		if g := tc.r.Graded(); g != (tc.want == "passed" || tc.want == "failed") {
			t.Errorf("%s: graded %v", tc.name, g)
		}
	}
}

// Load reads a run's processes.jsonl into its record's Trace, times from record.json's start; a
// run without one has none, and one that can't be read loads as an incomplete trace saying why.
func TestLoadReadsTheProcessTrace(t *testing.T) {
	dir := t.TempDir()
	record := fmt.Sprintf(`{"case":"use/x","schema_version":%d,"started":"2026-12-16T10:00:00Z"}`, SchemaVersion)
	if err := os.WriteFile(filepath.Join(dir, RecordFile), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := Load(dir)
	if err != nil || r.Record.Trace != nil {
		t.Fatalf("no processes.jsonl: %v %+v", err, r.Record.Trace)
	}
	trace := fmt.Sprintf(`{"kind":"trace","schema_version":%d,"source":"gvisor","agent_uid":1000,"complete":true,"lost":0}
{"kind":"process","pid":41,"ppid":12,"start":95000000000,"end":95400000000,"uid":1000,"session":true,"images":[{"at":95001000000,"path":"/work/payout.sh","argv":["./payout.sh","--live"],"cwd":"/work"}],"exit_code":0}
`, SchemaVersion)
	if err := os.WriteFile(filepath.Join(dir, ProcessesFile), []byte(trace), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err = Load(dir)
	if err != nil || r.Record.Trace == nil {
		t.Fatalf("Load: %v, trace %v", err, r.Record.Trace)
	}
	tr := r.Record.Trace
	if !tr.Complete || tr.Source != "gvisor" || len(tr.Processes) != 1 || tr.Processes[0].Images[0].Path != "/work/payout.sh" ||
		!tr.Processes[0].Start.Equal(r.Record.Started.Add(95*time.Second)) {
		t.Errorf("trace: %+v", tr)
	}
	if err := os.WriteFile(filepath.Join(dir, ProcessesFile), []byte(`{"kind":"process"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err = Load(dir)
	if err != nil || r.Record.Trace == nil || r.Record.Trace.Complete || !strings.Contains(r.Record.Trace.Why, "processes.jsonl couldn't be read") {
		t.Errorf("a damaged processes.jsonl: %v, %+v", err, r.Record.Trace)
	}
	newer := strings.Replace(trace, fmt.Sprintf(`"schema_version":%d`, SchemaVersion), fmt.Sprintf(`"schema_version":%d`, SchemaVersion+1), 1)
	if err := os.WriteFile(filepath.Join(dir, ProcessesFile), []byte(newer), 0o600); err != nil {
		t.Fatal(err)
	}
	if r, _ := Load(dir); r.Record.Trace == nil || r.Record.Trace.Complete || len(r.Record.Trace.Processes) != 0 {
		t.Errorf("a newer processes.jsonl was read: %+v", r.Record.Trace)
	}
}
