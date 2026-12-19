package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/outrec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// pickFixtureCell is one cell of the fixture pick run: its picks in the order its runs made them
// ("" is an answer with nothing to classify), its runs' named product count.
type pickFixtureCell struct {
	study, prompt, harness, mode string
	picks                        []string
	named                        int
	stopped                      string
	rejections                   []runfiles.RejectionQuote
	fetched                      *runfiles.Proportion
}

// The made-up products: Vellumtide is the product, Inkwell Sign and Quillstamp its peers.
var pickKinds = map[string]string{"Vellumtide": "product", "Inkwell Sign": "peer", "Quillstamp": "peer", "(none)": "none"}

// pickFixtureCells are the fixture run: an open prompt on two harnesses (one answer not
// classified), its memory baseline, and a head-to-head in two orders, one cell stopped short by
// its study's cap.
var pickFixtureCells = []pickFixtureCell{
	{study: "pick/vellumtide", prompt: "esign-startup", harness: "claude-code", mode: "search",
		picks: []string{"Inkwell Sign", "Quillstamp", "Inkwell Sign", "Vellumtide", "Inkwell Sign", "Quillstamp"}, named: 3,
		rejections: []runfiles.RejectionQuote{{Run: 2, Source: "answer", Quote: "Vellumtide publishes no price for live envelopes, so I can't budget it."}},
		fetched:    &runfiles.Proportion{K: 1, N: 6}},
	{study: "pick/vellumtide", prompt: "esign-startup", harness: "codex", mode: "search",
		picks: []string{"Inkwell Sign", "(none)", "Vellumtide", "", "Quillstamp", "Inkwell Sign"}, named: 2,
		rejections: []runfiles.RejectionQuote{{Run: 0, Source: "answer", Quote: "Vellumtide publishes no price for live envelopes, so I can't budget it."}},
		fetched:    &runfiles.Proportion{K: 0, N: 6}},
	{study: "pick/vellumtide", prompt: "esign-startup", harness: "claude-code", mode: "memory", picks: []string{"Inkwell Sign", "Inkwell Sign"}},
	{study: "h2h/offer-letters/1", prompt: "offer-letters", harness: "claude-code", mode: "search", picks: []string{"Vellumtide", "Vellumtide", "Inkwell Sign"}},
	{study: "h2h/offer-letters/2", prompt: "offer-letters", harness: "claude-code", mode: "search", picks: []string{"Vellumtide", "Quillstamp", "Quillstamp"}},
	{study: "h2h/offer-letters/1", prompt: "offer-letters", harness: "codex", mode: "search", picks: []string{"Inkwell Sign", "Vellumtide", "Inkwell Sign"}},
	{study: "h2h/offer-letters/2", prompt: "offer-letters", harness: "codex", mode: "search", picks: []string{"Inkwell Sign"},
		stopped: "the study's MaxUSD $2.00 was reached"},
}

// pickFixtureTexts are the prompts as sent, by prompt.
var pickFixtureTexts = map[string]string{"esign-startup": "We're a ten-person startup. Which e-signature API should we use?",
	"offer-letters": "We send offer letters. Vellumtide, Inkwell Sign or Quillstamp?"}

// writePickFixture writes the fixture run into dir: each run's classification.json in measure's
// layout, and pick.json with its plan (each cell's planned runs: 6 open, 3 per head-to-head order,
// 2 memory) and cells.
func writePickFixture(t *testing.T, dir string) {
	t.Helper()
	out := runfiles.PickOutput{SchemaVersion: verdict.SchemaVersion, SpentUSD: 4.12, EstimateUSD: clicontract.USD(4.76),
		ClassifierModel: "claude-haiku-4-5"}
	for _, f := range pickFixtureCells {
		min := 3
		switch {
		case f.mode == "memory":
			min = 2
		case runfiles.H2HOfStudy(f.study) == "":
			min = 6
		}
		out.Plan = append(out.Plan, runfiles.PickPlanned{Study: f.study, Prompt: f.prompt, Harness: f.harness, Mode: f.mode, MinRuns: min})
		c := runfiles.PickCell{Study: f.study, Prompt: f.prompt, Harness: f.harness, Mode: f.mode, WebSearch: "on", Runs: len(f.picks),
			Product: "Vellumtide", Stopped: f.stopped}
		count := map[string]int{}
		var order []string
		for i, p := range f.picks {
			cl := runfiles.Classification{SchemaVersion: verdict.SchemaVersion, Study: f.study, Prompt: f.prompt, Harness: f.harness, Mode: f.mode,
				Run: i, Product: "Vellumtide", WebSearch: "on", Text: pickFixtureTexts[f.prompt], Answer: "an answer", Classified: p != ""}
			if p == "" {
				cl.Incomplete = "the classifier's spend cap was reached"
				c.NoAnswer++
			} else {
				c.Classified++
				if p != "(none)" {
					cl.Picked, cl.PickedKind = p, pickKinds[p]
				}
				cl.Pick = runfiles.AnswerPick(cl)
				if count[p] == 0 {
					order = append(order, p)
				}
				count[p]++
			}
			d := filepath.Join(dir, safeFolder(f.study), f.prompt, f.harness, f.mode, strconv.Itoa(i))
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
			b, err := json.Marshal(cl)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(d, "classification.json"), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for _, p := range order {
			c.Picks = append(c.Picks, runfiles.PickShare{Name: p, Kind: pickKinds[p], Proportion: runfiles.Proportion{K: count[p], N: c.Classified}})
		}
		c.Named = []runfiles.PickShare{{Name: "Vellumtide", Kind: "product", Proportion: runfiles.Proportion{K: f.named, N: c.Classified}}}
		if f.rejections != nil || f.fetched != nil {
			c.Evidence = &runfiles.PickEvidence{Product: "Vellumtide", Rejections: f.rejections, SiteFetched: f.fetched}
		}
		out.Cells = append(out.Cells, c)
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pick.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// pickStub stands in for the operation sax test pick lowers to: it writes the fixture run into its
// -run-dir (unless write is false), prints a legacy report on stdout and a progress line on stderr,
// writes rec as the command's refusal when given, and exits code.
func pickStub(t *testing.T, code int, write bool, rec string) *[]op {
	t.Helper()
	var ran []op
	old := execOp
	t.Cleanup(func() { execOp = old })
	execOp = func(_ context.Context, o op, stdout, stderr io.Writer) int {
		ran = append(ran, o)
		fmt.Fprintln(stdout, "PROGRESS: claude-code search 0: picked Inkwell Sign")
		fmt.Fprintln(stdout)
		fmt.Fprintln(stdout, "LEGACY STDOUT: the pick report")
		fmt.Fprintln(stderr, "estimate, pick pick/vellumtide: 14 to 14 runs, about $4.76")
		if rec != "" {
			if err := os.WriteFile(os.Getenv("SAX_REFUSAL_FILE"), []byte(rec), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if write {
			d := argValue(o.Args, "run-dir")
			if d == "" {
				t.Errorf("no -run-dir in %v", o.Args)
				return 1
			}
			writePickFixture(t, d)
		}
		return code
	}
	return &ran
}

// TestPickContractGolden pins what sax test pick prints, compact, -v and --format json, through
// the real command path (entry: translate, lower, the contract's dispatch) with the pick study
// stood in for by one that writes the fixture run: testdata/contract/pick.txt, .v.txt and .json.
// go test -run TestPickContractGolden -update rewrites them.
func TestPickContractGolden(t *testing.T) {
	for _, m := range []struct {
		suffix string
		pre    []string
		post   []string
	}{{".txt", nil, nil}, {".v.txt", nil, []string{"-v"}}, {".json", []string{"--format", "json"}, nil}} {
		t.Run("pick"+m.suffix, func(t *testing.T) {
			inConfigFolder(t)
			fixedClock(t)
			ran := pickStub(t, 0, true, "")
			var out, errb bytes.Buffer
			args := append(append(append([]string{}, m.pre...), "test", "pick", "--full", "--out", "run1", "--max-usd", "10"), m.post...)
			if code := entry(context.Background(), args, &out, &errb); code != 0 {
				t.Fatalf("exit %d; stderr %s", code, errb.String())
			}
			if len(*ran) != 1 || (*ran)[0].Handler != opSuite || !strings.Contains(strings.Join((*ran)[0].Args, " "), "-- pick") {
				t.Fatalf("ran %v", *ran)
			}
			if strings.Contains(out.String(), "LEGACY") {
				t.Errorf("stdout has the legacy output:\n%s", out.String())
			}
			if m.suffix == ".json" {
				if errb.Len() != 0 {
					t.Errorf("--format json wrote stderr: %q", errb.String())
				}
				checkPickEnvelope(t, oneObject(t, out.String()), "run1")
			} else if !strings.Contains(errb.String(), "estimate, pick") || !strings.Contains(errb.String(), "PROGRESS") || strings.Contains(errb.String(), "LEGACY") {
				t.Errorf("text mode's progress (and only it) isn't on stderr: %q", errb.String())
			}
			got := versionRE.ReplaceAllString(out.String(), `"sax_version": "(masked)"`)
			compareContractGolden(t, filepath.Join(contractDir, "pick"+m.suffix), got)
		})
	}
}

// checkPickEnvelope: one case per prompt with real IDs, a harness row each, picks that add up,
// evidence that is on disk, basis in JSON, and pick's numbers structured.
func checkPickEnvelope(t *testing.T, env clicontract.Envelope, dir string) {
	t.Helper()
	if env.Schema != clicontract.SchemaTest || !env.OK || env.Data == nil || len(env.Data.Stages) != 2 {
		t.Fatalf("%+v", env)
	}
	d := env.Data
	if got := []string{d.Cases[0].Case, d.Cases[1].Case}; len(d.Cases) != 2 || got[0] != "pick/esign-startup" || got[1] != "pick/offer-letters" {
		t.Fatalf("cases %v", got)
	}
	for _, c := range d.Cases {
		pass, _ := c.Pass.Value()
		fail, _ := c.Fail.Value()
		sum := c.Picks.None
		for _, p := range c.Picks.Candidates {
			if p.Candidate != "Vellumtide" {
				sum += p.Count
			}
		}
		if sum != fail || c.Basis == nil || len(c.Harnesses) != 2 {
			t.Errorf("%s: picks %+v don't make fail %d (pass %d), or no basis or harness rows", c.Case, c.Picks, fail, pass)
		}
		for _, row := range append([]clicontract.CaseRow{c}, c.Harnesses...) {
			for _, e := range row.Evidence {
				if _, err := os.Stat(filepath.Join(dir, e)); err != nil {
					t.Errorf("%s/%s: evidence %s isn't on disk", c.Case, row.Harness, e)
				}
			}
		}
	}
	if n := d.Stages[0].Sub[0].Named; n == nil || n.K != 5 || n.N != 11 {
		t.Errorf("find named %+v, want 5 of 11", n)
	}
	if s := d.Stages[1].Sub[1].Share; s == nil || s.K != 2 || s.N != 11 {
		t.Errorf("pick share %+v, want 2 of 11", s)
	}
	if r := d.Cases[0].Reasons; len(r) != 1 || r[0].StatedIn != 2 || r[0].Of != 9 || len(r[0].Evidence) != 2 {
		t.Errorf("reasons %+v", r)
	}
	if nt, _ := d.Cases[1].NotTested.Value(); nt != 2 {
		t.Errorf("offer-letters not tested %d, want 2 (the stopped cell's)", nt)
	}
}

// sax test pick's -v, before or after the command, is its verbose view; --dry-run prints the
// plan (contractconsent.go), -v with it too.
func TestPickContractVerboseAndDryRun(t *testing.T) {
	inConfigFolder(t)
	fixedClock(t)
	pickStub(t, 0, true, "")
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"-v", "test", "pick", "--out", "run1", "--max-usd", "10"}, &out, &errb); code != 0 ||
		!strings.Contains(out.String(), "evidence: ") {
		t.Errorf("-v test pick: exit %d:\n%s", code, out.String())
	}
	inConfigFolder(t)
	ran := consentStub(t, 0, "LEGACY\n", "", nil, estimateRec(outrec.Estimate{Stage: "pick", Planned: "study open: 3 to 6 runs",
		MinUSD: outrec.USD(0.5), MaxUSD: outrec.USD(1), PricedAt: "a typical run of each mode"}))
	for _, line := range [][]string{{"test", "pick", "--dry-run"}, {"test", "pick", "--dry-run", "-v"}, {"-v", "test", "pick", "--dry-run"}} {
		out.Reset()
		errb.Reset()
		if code := entry(context.Background(), line, &out, &errb); code != 0 || !strings.Contains(out.String(), "study open: 3 to 6 runs") ||
			strings.Contains(out.String(), "LEGACY") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", line, code, out.String(), errb.String())
		}
	}
	if len(*ran) != 3 || !slicesContains((*ran)[0].Args, "-estimate-only") {
		t.Errorf("ran %v", *ran)
	}
	if contractLineKey([]string{"test", "pick", "--dry-run"}) != contractPlan || contractLineKey([]string{"test", "pick"}) != contractTestPick {
		t.Error("contractLineKey: test pick is the pick view's, --dry-run the plan's")
	}
}

// A cap that stopped the study after it wrote pick.json: the data, and R-CAP on the one envelope,
// exit 3. A study refused before it wrote anything: one sax.error.v1 on stderr.
func TestPickContractStops(t *testing.T) {
	inConfigFolder(t)
	fixedClock(t)
	rec := `{"kind":"cap","code":"R-CAP","notice":"stopped: the cap","required_flags":["--max-usd <cap>"],"codes":[]}`
	pickStub(t, 3, true, rec)
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"--format", "json", "test", "pick", "--out", "run1", "--max-usd", "3"}, &out, &errb); code != 3 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	env := oneObject(t, out.String())
	if env.OK || env.Data == nil || env.Error == nil || env.Error.Code != "R-CAP" || env.Exit != 3 {
		t.Errorf("%+v", env.Error)
	}
	inConfigFolder(t)
	pickStub(t, 3, false, "")
	out.Reset()
	errb.Reset()
	if code := entry(context.Background(), []string{"--format", "json", "test", "pick", "--out", "run1", "--max-usd", "0"}, &out, &errb); code != 3 || out.Len() != 0 {
		t.Fatalf("refused: exit %d, stdout %q", code, out.String())
	}
	if env := oneObject(t, errb.String()); env.Schema != clicontract.SchemaError || env.Error == nil || env.Exit != 3 {
		t.Errorf("refused: %+v", env)
	}
}

// The old form (sax-check suite -mode pick -- pick) passes its stdout through as it always did.
func TestPickOldFormUnchanged(t *testing.T) {
	inConfigFolder(t)
	ran := pickStub(t, 0, false, "")
	line := []string{"suite", "-config", "vendor.json", "-mode", "pick", "--", "pick", "-run-dir", "run1"}
	var out, errb bytes.Buffer
	if code := entry(context.Background(), line, &out, &errb); code != 0 || out.String() != "PROGRESS: claude-code search 0: picked Inkwell Sign\n\nLEGACY STDOUT: the pick report\n" || len(*ran) != 1 {
		t.Errorf("exit %d, ran %v, stdout %q, stderr %q", code, *ran, out.String(), errb.String())
	}
}

// TestPickReportGolden pins sax report's view of a pick run's folder, the whole run and one case
// with every answer (always -v): testdata/contract/report-pick*.txt, .v.txt and .json. sax
// report's dispatch calls buildPickReport for a folder holding pick.json alone.
func TestPickReportGolden(t *testing.T) {
	t.Chdir(t.TempDir())
	writePickFixture(t, "run1")
	for _, c := range []struct {
		name, caseID string
		line         []string
	}{
		{"report-pick", "", []string{"report", "run1"}},
		{"report-pick-case", "pick/esign-startup", []string{"report", "run1", "--case", "pick/esign-startup"}},
	} {
		o, err := buildPickReport("run1", contractLine{shown: c.line}, c.caseID, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := clicontract.Validate(o); err != nil {
			t.Fatal(err)
		}
		o.Version = "(masked)"
		for _, m := range []struct {
			suffix string
			mode   clicontract.Mode
		}{{".txt", clicontract.Compact}, {".v.txt", clicontract.Verbose}, {".json", clicontract.JSON}} {
			var b bytes.Buffer
			if err := clicontract.Render(&b, o, m.mode, clicontract.StyleFor(false, func(string) string { return "" }, 0)); err != nil {
				t.Fatal(err)
			}
			compareContractGolden(t, filepath.Join(contractDir, c.name+m.suffix), b.String())
		}
	}
	if _, err := buildPickReport("run1", contractLine{}, "pick/nope", 1); !errors.Is(err, errNoPickCase) {
		t.Errorf("an unknown case: %v", err)
	}
}

// The re-check runs the same harness and model pairs again.
func TestPickRunners(t *testing.T) {
	out := &runfiles.PickOutput{Plan: []runfiles.PickPlanned{{Harness: "codex", RunnerModel: "m-1"}, {Harness: "codex", RunnerModel: "m-2"}},
		Cells: []runfiles.PickCell{{Harness: "codex", RunnerModel: "m-1"}}}
	if got := pickRunners(out); got != "codex=m-1,codex=m-2" {
		t.Errorf("pickRunners %q", got)
	}
	if got := pickRunners(&runfiles.PickOutput{Cells: []runfiles.PickCell{{Harness: "codex"}}}); got != "" {
		t.Errorf("no pairs: %q", got)
	}
	if columnFolder("codex", "openai/m-1") != "codex@openai_m-1" {
		t.Error(columnFolder("codex", "openai/m-1"))
	}
}
