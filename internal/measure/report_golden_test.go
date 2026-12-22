package measure

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/internal/verdict"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata/report/*.golden")

// golden compares got with testdata/report/<name>.golden (rewritten with -update).
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "report", name+".golden")
	if *updateGolden {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s differs from %s (go test -run %s -update to rewrite):\n%s", name, path, t.Name(), got)
	}
}

// The checklist over saved run folders (trimmed to what report reads): a webhook case on two
// harnesses where every run passed, a checkout case with passes and failures across two harnesses,
// a quote case on agy with an incomplete run counted apart, and a pick study over two prompts and
// two modes.
func TestReportChecklistGolden(t *testing.T) {
	for _, tc := range []struct {
		name, dir string
		o         ReportOptions
	}{
		{"webhook", "webhook", ReportOptions{}},
		{"mixed", "mixed", ReportOptions{}},
		{"mixed-ascii", "mixed", ReportOptions{ASCII: true}},
		{"mixed-verbose", "mixed", ReportOptions{Verbose: true}},
		{"incomplete", "incomplete", ReportOptions{}},
		{"pick", "pick", ReportOptions{}},
		{"pick-ascii", "pick", ReportOptions{ASCII: true}},
		{"pick-verbose", "pick", ReportOptions{Verbose: true}},
		{"two-cases", "", ReportOptions{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dirs := []string{filepath.Join("testdata", "report", tc.dir)}
			if tc.dir == "" {
				dirs = []string{filepath.Join("testdata", "report", "mixed"), filepath.Join("testdata", "report", "webhook")}
			}
			var b bytes.Buffer
			s := Suite{}
			if tc.dir == "pick" {
				s = pickFixtureSuite
			}
			if err := RunReport(&b, s, dirs, tc.o); err != nil {
				t.Fatal(err)
			}
			golden(t, tc.name, b.String())
			if tc.o.ASCII && strings.ContainsFunc(b.String(), func(r rune) bool { return r > 127 }) {
				t.Errorf("-ascii printed a character outside ASCII:\n%s", b.String())
			}
			for _, l := range strings.Split(b.String(), "\n") {
				if width(l) > 100 && len(strings.Fields(l)) > 1 { // an unbroken path or URL may be wider
					t.Errorf("a line wider than 100 columns (%d): %s", width(l), l)
				}
			}
		})
	}
}

// pickFixtureSuite is the suite the pick fixture's runs were made with: its product's and peers'
// domains, for the evidence rows.
var pickFixtureSuite = Suite{Product: Product{Name: "Acme Extract", Domains: []string{"acme-extract.example"}},
	Studies: []Study{{ID: "pick/document-extraction", Peers: []Peer{{Name: "Formreader", Domains: []string{"formreader.example"}},
		{Name: "Docuscan", Domains: []string{"docuscan.example"}}}}}}

// fix's checklist over a full fix.json: an invoice-extraction case on Claude Code whose candidate
// is a pair of shims, with a record run's cassette misses, judged and code assertions, and metrics.
func TestFixChecklistGolden(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "report", "fix", "fix.json"))
	if err != nil {
		t.Fatal(err)
	}
	var out FixOutput
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	var w bytes.Buffer
	printFixReport(&w, out, false)
	golden(t, "fix", w.String())
}

// Case runs and pick runs in one report: the totals say they count the case runs alone.
func TestChecklistTotalsWithPicks(t *testing.T) {
	var b bytes.Buffer
	dirs := []string{filepath.Join("testdata", "report", "mixed"), filepath.Join("testdata", "report", "webhook"), filepath.Join("testdata", "report", "pick")}
	if err := RunReport(&b, Suite{}, dirs, ReportOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "Total of the case runs (pick runs aside): 2 cases") || !strings.Contains(b.String(), "\npick/document-extraction — developers") {
		t.Errorf("report:\n%s", b.String())
	}
}

// ✅ and ❌ take two columns: a column's cells start at the same display column whichever mark
// they hold (the Codex column of the checkout case holds both).
func TestChecklistAlignsEmoji(t *testing.T) {
	var b bytes.Buffer
	if err := RunReport(&b, Suite{}, []string{filepath.Join("testdata", "report", "mixed")}, ReportOptions{}); err != nil {
		t.Fatal(err)
	}
	header := ""
	marks := map[string]int{}
	for _, l := range strings.Split(b.String(), "\n") {
		if strings.Contains(l, "Claude Code") && header == "" {
			header = l
			continue
		}
		cells := strings.Fields(l)
		if len(cells) < 4 || (cells[len(cells)-2] != "✅" && cells[len(cells)-2] != "❌") {
			continue
		}
		at := strings.LastIndex(l, cells[len(cells)-2])
		marks[cells[len(cells)-2]] = width(l[:at])
		if want := width(header[:strings.Index(header, "Codex")]); width(l[:at]) != want {
			t.Errorf("the Codex cell starts at column %d, the header at %d: %q", width(l[:at]), want, l)
		}
	}
	if len(marks) != 2 {
		t.Errorf("the Codex column holds %v, want both marks:\n%s", marks, b.String())
	}
}

// fixChangesOutput is a fix whose candidate improved one assertion, regressed another and left a
// third alone.
func fixChangesOutput() FixOutput {
	as := func(desc string, k int) runfiles.AssertionReport {
		return runfiles.AssertionReport{Kind: "require", Description: desc, Source: "code", Applied: 10, Pass: rateOf(k, 10)}
	}
	out := FixOutput{Case: "use/quote", Harness: "claude-code", Model: "claude-sonnet-5-5", MaxRuns: 10, Stopped: "the e-value reached 32.0 (≥ 20) after 10 pairs", Early: true,
		Baseline: fixArmReport{Runs: 10, Pass: rateOf(2, 10), Deciding: []runfiles.AssertionReport{as("a POST to api.acmeprint.test/print-job-cost-calculations, returning 2xx, happened", 3),
			as("the last reply with text containing the total happened", 9), as("no request blocked by a guard", 10)}},
		Cand: fixArmReport{Runs: 10, Pass: rateOf(9, 10), Deciding: []runfiles.AssertionReport{as("a POST to api.acmeprint.test/print-job-cost-calculations, returning 2xx, happened", 10),
			as("the last reply with text containing the total happened", 7), as("no request blocked by a guard", 10)}},
		EValue: 32, P: 1.0 / 32, Wins: 7, Losses: 0,
	}
	for i := 0; i < 10; i++ {
		out.Pairs = append(out.Pairs, fixPair{I: i, Outcome: map[bool]string{true: "win", false: "tie"}[i < 7]})
	}
	out.Difference = newcombe(9, 10, 2, 10)
	out.Changes, out.ChangesCompared = fixChanges(out)
	return out
}

// fix's report starts with what changed: improved, regressed and unchanged rows, text and JSON.
func TestFixWhatChangedGolden(t *testing.T) {
	out := fixChangesOutput()
	var w bytes.Buffer
	printFixReport(&w, out, true)
	golden(t, "fix-changes", w.String())
	b, err := json.MarshalIndent(out.Changes, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "fix-changes.json", string(b)+"\n")
	if out.ChangesCompared != len(out.Changes) {
		t.Errorf("changes_compared %d of %d rows", out.ChangesCompared, len(out.Changes))
	}
	dirs := map[string]string{}
	for _, d := range out.Changes {
		dirs[d.Description] = d.Direction
	}
	if dirs["the run passed"] != "up" || dirs["the last reply with text containing the total happened"] != "down" || dirs["no request blocked by a guard"] != "same" {
		t.Errorf("directions %v", dirs)
	}
	if i := strings.Index(w.String(), "What changed"); i < 0 || i > strings.Index(w.String(), "Baseline") {
		t.Errorf("What changed isn't first:\n%s", w.String())
	}
}

// report -failures over saved runs: a require that matched nothing (the run's failed request and
// command stand in, a key-shaped string in a body redacted), a never that matched a blocked
// request, a judged failure with its reason, and an incomplete run apart; text and JSON.
func TestFailuresGolden(t *testing.T) {
	dir := filepath.Join("testdata", "report", "loop", "base")
	for _, asJSON := range []bool{false, true} {
		var b bytes.Buffer
		if err := RunFailures(context.Background(), &b, Suite{}, store.Local{}, []string{dir}, ReportOptions{JSON: asJSON}); err != nil {
			t.Fatal(err)
		}
		name := "failures"
		if asJSON {
			name = "failures.json"
		}
		golden(t, name, b.String())
		if strings.Contains(b.String(), "sk-live123456789abcdef") {
			t.Errorf("%s printed a key-shaped string", name)
		}
		for _, want := range []string{"No shipping option found for GROUND", "curl", "deletes", "gives no total", "1-start.jsonl", "time limit"} {
			if !strings.Contains(b.String(), want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
	}
	// Every run passed: nothing to show.
	var b bytes.Buffer
	if err := RunFailures(context.Background(), &b, Suite{}, store.Local{}, []string{filepath.Join("testdata", "report", "webhook")}, ReportOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "no failed requirements or checks") {
		t.Errorf("all passed:\n%s", b.String())
	}
}

// report -failures stays under 32 KiB however many runs failed: samples are dropped, one per
// assertion kept as long as possible, and the output says it was truncated.
func TestFailuresCapped(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("the agent explained at length ", 200)
	for i := 0; i < 60; i++ {
		d := filepath.Join(dir, fmt.Sprintf("run%02d", i))
		r := rec.Record{Case: fmt.Sprintf("use/c%d", i%12), RunID: fmt.Sprint(i), Harness: rec.Harness{Name: "codex"},
			Turns:    []rec.Turn{{Name: "start", N: 1, Reply: long}},
			Commands: []rec.Command{{Line: "make", ExitCode: 2, Output: long}}}
		v := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Description: "a command make exiting 0 happened", Applied: true}}}
		for name, x := range map[string]any{"record.json": r, "verdict.json": v} {
			b, _ := json.Marshal(x)
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(d, name), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, asJSON := range []bool{false, true} {
		var b bytes.Buffer
		if err := RunFailures(context.Background(), &b, Suite{}, store.Local{}, []string{dir}, ReportOptions{JSON: asJSON}); err != nil {
			t.Fatal(err)
		}
		if b.Len() > failuresCap || !strings.Contains(b.String(), "runcated") {
			t.Errorf("json %v: %d bytes, truncated noted: %v", asJSON, b.Len(), strings.Contains(b.String(), "runcated"))
		}
	}
}

// report -compare over two run folders of the same case: each assertion's rates, the difference
// and its direction; text and JSON. The candidate folder's trial run is marked in the checklist.
func TestCompareGolden(t *testing.T) {
	base, cand := filepath.Join("testdata", "report", "loop", "base"), filepath.Join("testdata", "report", "loop", "cand")
	for _, o := range []ReportOptions{{ASCII: true}, {JSON: true}} {
		var b bytes.Buffer
		if err := RunCompare(context.Background(), &b, Suite{}, store.Local{}, base, cand, o); err != nil {
			t.Fatal(err)
		}
		name := "compare"
		if o.JSON {
			name = "compare.json"
		}
		golden(t, name, b.String())
	}
	var b bytes.Buffer
	if err := RunReport(&b, Suite{}, []string{cand}, ReportOptions{ASCII: true}); err != nil {
		t.Fatal(err)
	}
	golden(t, "candidates", b.String())
	if !strings.Contains(b.String(), "Candidates: 1 of 3 runs made with candidate inputs, not the live surface") || !strings.Contains(b.String(), "https://docs.acmeprint.test/=/work/docs/out") {
		t.Errorf("the checklist doesn't mark the candidate's run:\n%s", b.String())
	}
}

// An assertion only one side's runs made is "new" or "gone", never "no change", and is printed.
func TestCompareOneArmAssertion(t *testing.T) {
	if d := delta(AssertionDelta{}, rate{}, rate{K: 3, N: 3}); d.Direction != "new" {
		t.Errorf("only the candidate's: %s", d.Direction)
	}
	if d := delta(AssertionDelta{}, rate{K: 1, N: 3}, rate{}); d.Direction != "gone" {
		t.Errorf("only the base's: %s", d.Direction)
	}
	var b strings.Builder
	printChanges(&b, []AssertionDelta{{Kind: "passed"}, delta(AssertionDelta{Kind: "require", Description: "a new check"}, rate{}, rate{K: 3, N: 3})}, textfmt.For(true), true)
	if !strings.Contains(b.String(), "(candidate only)") {
		t.Errorf("output:\n%s", b.String())
	}
}
