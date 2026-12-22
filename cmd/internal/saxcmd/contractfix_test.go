package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/outrec"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// fixPages is the fixtures' change: Acme Mail's docs served from a local build.
const (
	fixPrefix = "https://docs.acme-mail.example/"
	fixFrom   = "../docs-site/out"
)

// fixFixture is a fix the stub writes: its pairs (live, your change: "p" pass, "f" fail, "v" void
// (incomplete), "x" void by the test's own fault (a rate limit; a live one's partner isn't run:
// "x."), "-" not run), how many candidate runs fetched the pages, -n, and whether it's partial (only
// fix.partial.json).
type fixFixture struct {
	seq     string
	fetched int // -1: every counted candidate run
	n       int
	partial bool
	stopped string
}

var (
	fixBetter      = fixFixture{seq: "fp fp pp fp fp fp fp fp fp", fetched: -1, n: 20}
	fixWorse       = fixFixture{seq: "pf pf pp pf pf pf pf pf pf", fetched: -1, n: 20}
	fixUnsettled   = fixFixture{seq: "pp fp ff pf fp pp fp ff pp pf fp pp ff fp pp pf ff pp fp ff", fetched: -1, n: 20}
	fixNotTestable = fixFixture{seq: "fp ff fp pp fp ff", fetched: 0, n: 6}
	fixPartial     = fixFixture{seq: "fp fp pp f-", fetched: -1, n: 20, partial: true}
	fixVoid        = fixFixture{seq: "x. fp x. fx x. pp x. x. fp x.", fetched: -1, n: 10}
)

// writeFixRun writes one arm's run: record.json and verdict.json (a pass, or a fail whose check
// says why), none of them for a void run, whose record says it couldn't be observed.
func writeFixRun(t *testing.T, dir string, state byte, usd float64) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r := rec.Record{SchemaVersion: verdict.SchemaVersion, Case: "build/status-script", RunID: "r", Harness: rec.Harness{Name: "claude-code", Model: "m"},
		AgentUSD: usd, Given: []string{"acme"}}
	v := verdict.Run{SchemaVersion: verdict.SchemaVersion, Assertions: []verdict.Assertion{{Kind: "require", Description: "the script printed the email's status",
		Group: []string{"outcome"}, Applied: true, Pass: state == 'p', Holds: state == 'p', Proves: true, Reads: runfiles.ReadsResponse,
		Source: verdict.SourceCode, Role: verdict.RoleDecides}}}
	files := map[string]any{"record.json": r, "verdict.json": v}
	if state == 'v' {
		r.Incomplete = "the exercise's start was killed (exit 137)"
		files = map[string]any{"record.json": r}
	}
	if state == 'x' {
		v.Faults = []verdict.Fault{{Kind: verdict.FaultSetup, Subkind: verdict.SubRateLimit, Effect: verdict.FaultVoid, Note: "the vendor answered 429 to the shared key"}}
		files["verdict.json"] = v
	}
	for name, x := range files {
		b, _ := json.Marshal(x)
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// writeFixFolder writes f's run folder in dir: the recording run, each pair's runs, and fix.json
// (or fix.partial.json alone), as fix writes them.
func writeFixFolder(t *testing.T, dir string, f fixFixture) {
	t.Helper()
	const perRun = 0.64
	writeFixRun(t, filepath.Join(dir, "record", "0"), 'p', perRun)
	out := runfiles.FixOutput{SchemaVersion: verdict.SchemaVersion, Case: "build/status-script", Harness: "claude-code", MaxRuns: f.n, Pairs: []runfiles.FixPair{},
		Manifest: runfiles.FixManifest{Cassette: filepath.Join(dir, "cassette"), Pages: []runfiles.FixManifestPage{{FixPage: runfiles.FixPage{Prefix: fixPrefix, Dir: fixFrom},
			Files: map[string]string{"docs/status.html": "a1", "docs/webhooks.html": "b2", "llms.txt": "c3"}}}},
		Estimate: runfiles.FixEstimate{PerRunUSD: clicontract.USD(perRun), Source: "the median of this case's runs", MaxRuns: 1 + 2*f.n},
		Record:   &runfiles.FixRun{Dir: filepath.Join(dir, "record", "0"), Passed: true, CostUSD: perRun}, Partial: f.partial, Stopped: f.stopped}
	out.CostUSD = perRun
	bk, ck, counted, fetched := 0, 0, 0, 0
	for i, s := range strings.Fields(f.seq) {
		b, c := s[0], s[1]
		bd := filepath.Join(dir, "baseline", fmt.Sprint(i))
		writeFixRun(t, bd, b, perRun)
		out.CostUSD += perRun
		p := runfiles.FixPair{I: i, Baseline: runfiles.FixRun{Dir: bd, Passed: b == 'p', CostUSD: perRun}}
		if b == 'v' {
			p.Baseline.Incomplete = "the exercise's start was killed (exit 137)"
		}
		if b == 'x' {
			p.Baseline.Void = verdict.SubRateLimit
		}
		if c == '.' {
			p.Outcome = "dropped"
			out.Pairs = append(out.Pairs, p)
			continue
		}
		if c == '-' {
			p.Outcome = "unpaired"
			out.Pairs = append(out.Pairs, p)
			continue
		}
		cd := filepath.Join(dir, "candidate", fmt.Sprint(i))
		writeFixRun(t, cd, c, perRun)
		out.CostUSD += perRun
		p.Candidate = runfiles.FixRun{Dir: cd, Passed: c == 'p', CostUSD: perRun, Replay: map[string]int{"hit": 4}}
		if c == 'x' {
			p.Candidate.Void = verdict.SubRateLimit
		}
		switch {
		case b == 'v' || c == 'v' || b == 'x' || c == 'x':
			p.Outcome = "dropped"
		case b == c:
			p.Outcome = "tie"
		case c == 'p':
			p.Outcome = "win"
			out.Wins++
		default:
			p.Outcome = "loss"
			out.Losses++
		}
		if p.Outcome != "dropped" {
			counted++
			if b == 'p' {
				bk++
			}
			if c == 'p' {
				ck++
			}
			if f.fetched < 0 || fetched < f.fetched {
				p.Candidate.Replay["overlay"] = 2
				fetched++
			}
		}
		out.Pairs = append(out.Pairs, p)
		out.EValue = measure.PairedEValue(out.Wins, out.Losses)
	}
	if out.EValue == 0 {
		out.EValue = 1
	}
	out.Early = out.EValue >= measure.FixStop
	if out.Stopped == "" && !f.partial {
		out.Stopped = fmt.Sprintf("-n %d reached", f.n)
		if out.Early {
			out.Stopped = "the e-value reached the stop"
		}
	}
	out.Baseline = runfiles.FixArmReport{Runs: counted, Pass: runfiles.Proportion{K: bk, N: counted}}
	out.Cand = runfiles.FixArmReport{Runs: counted, Pass: runfiles.Proportion{K: ck, N: counted}}
	out.Pages = &runfiles.FixPagesReach{Hosts: []string{"docs.acme-mail.example"}, Runs: counted, Fetched: fetched}
	if fetched == 0 {
		out.Pages.NotTestable = fmt.Sprintf("no candidate run fetched a candidate page through sax's proxy (0 of %d on Claude Code)", counted)
	}
	out.Direction = measure.FixDirection(out)
	d := measure.FixDropsOf(out)
	out.VoidPairs = d.Void
	for _, r := range d.Reasons {
		if out.VoidReasons == nil {
			out.VoidReasons = map[string]int{}
		}
		out.VoidReasons[r.Reason] = r.Pairs
	}
	name := "fix.json"
	if f.partial {
		name = "fix.partial.json"
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// fixStub stands in for sax fix's operation: the estimate alone (-estimate-only) records it; a
// fix prints its progress and a legacy report on stdout and writes f's folder under -run-dir.
func fixStub(t *testing.T, f fixFixture, code int) *[]op {
	t.Helper()
	var ran []op
	old := execOp
	t.Cleanup(func() { execOp = old })
	execOp = func(_ context.Context, o op, stdout, stderr io.Writer) int {
		ran = append(ran, o)
		if slices.Contains(o.Args, "-estimate-only") {
			fmt.Fprintln(stdout, "estimate: LEGACY LINE")
			measure.WriteRecord(outrec.Record{Kind: outrec.KindEstimate, Estimate: &outrec.Estimate{Stage: "use",
				Planned: "build/status-script: 1 recording run, then up to 20 pairs of live and your change", Harnesses: []string{"claude-code"},
				USD: outrec.USD(26.24), PricedAt: "the median of this case's runs", PerRunUSD: outrec.USD(0.64), Pairs: 20}})
			return 0
		}
		fmt.Fprintln(stdout, "fix build/status-script on claude-code: a recording run, then up to 20 runs per arm")
		fmt.Fprintln(stdout)
		fmt.Fprintln(stdout, "LEGACY STDOUT: the fix report")
		writeFixFolder(t, suiteLineOf(o).cmd.value("run-dir"), f)
		return code
	}
	return &ran
}

// fixLine is the fix the goldens run: build/status-script on claude-code with the docs' pages.
var fixLine = []string{"fix", "build/status-script", "--harness", "claude-code", "--pages", fixPrefix + "=" + fixFrom, "--out", "runs/fix1", "--max-usd", "27"}

// TestFixContractGolden pins sax fix (sax.fix.v1) and sax report on a fix's folder, --pair too,
// compact, -v and --format json, through entry with the fix stood in for by one that writes its
// folder: settled better, settled worse (the e-value settling against the change), not settled,
// not testable (no candidate run fetched the pages: the exposure warning), and partial
// (fix.partial.json alone). testdata/contract/fix-*.txt, .v.txt and .json (-update rewrites them).
func TestFixContractGolden(t *testing.T) {
	for _, c := range []struct {
		name string
		line []string
		f    fixFixture
		pre  bool // the folder is written before the line runs (sax report's)
	}{
		{"fix-better", fixLine, fixBetter, false},
		{"fix-worse", fixLine, fixWorse, false},
		{"fix-unsettled", fixLine, fixUnsettled, false},
		{"fix-not-testable", fixLine, fixNotTestable, false},
		{"fix-partial", fixLine, fixPartial, false},
		{"fix-void", fixLine, fixVoid, false},
		{"report-fix-void-pair", []string{"report", "runs/fix1", "--pair", "4"}, fixVoid, true},
		{"report-fix", []string{"report", "runs/fix1"}, fixUnsettled, true},
		{"report-fix-partial", []string{"report", "runs/fix1"}, fixPartial, true},
		{"report-fix-pair", []string{"report", "runs/fix1", "--pair", "4"}, fixUnsettled, true},
	} {
		for _, m := range contractModes {
			t.Run(c.name+m.suffix, func(t *testing.T) {
				inSuiteFolder(t)
				fixedClock(t)
				ran := fixStub(t, c.f, 0)
				if c.pre {
					writeFixFolder(t, "runs/fix1", c.f)
				}
				var out, errb bytes.Buffer
				args := append(append(append([]string{}, m.pre...), c.line...), m.post...)
				if code := entry(context.Background(), args, &out, &errb); code != 0 {
					t.Fatalf("exit %d; stderr %s\nstdout %s", code, errb.String(), out.String())
				}
				if strings.Contains(out.String(), "LEGACY") {
					t.Errorf("stdout has the legacy output:\n%s", out.String())
				}
				if c.pre && len(*ran) != 0 {
					t.Errorf("a report ran %v", *ran)
				}
				if !c.pre && (len(*ran) != 1 || slices.Contains((*ran)[0].Args, "-estimate-only")) {
					t.Errorf("ran %v", *ran)
				}
				if m.suffix == ".json" {
					if errb.Len() != 0 {
						t.Errorf("--format json wrote stderr: %q", errb.String())
					}
					checkFixEnvelope(t, c.name, c.f, oneObject(t, out.String()))
				} else if !c.pre && !strings.Contains(errb.String(), "fix build/status-script on claude-code") {
					t.Errorf("fix's progress isn't on stderr: %q", errb.String())
				}
				text := out.String()
				if m.suffix != ".json" && settledAlone(text) {
					t.Errorf("the text says settled without the direction:\n%s", text)
				}
				got := versionRE.ReplaceAllString(text, `"sax_version": "(masked)"`)
				compareContractGolden(t, filepath.Join(contractDir, c.name+m.suffix), got)
			})
		}
	}
}

// checkFixEnvelope: the direction and its flags agree with the fixture, and a not-testable fix
// carries the exposure warning and its counts.
func checkFixEnvelope(t *testing.T, name string, f fixFixture, env clicontract.Envelope) {
	t.Helper()
	if env.Data == nil || !env.OK {
		t.Fatalf("%+v", env)
	}
	if strings.HasSuffix(name, "-pair") {
		if len(env.Data.Pairs) != 1 || len(env.Data.Attempts) != 2 || env.Data.Pairs[0].Pair != 4 {
			t.Errorf("--pair 4: %+v %+v", env.Data.Pairs, env.Data.Attempts)
		}
		return
	}
	r := env.Data.Result
	if r == nil || r.FixResult == nil {
		t.Fatalf("no fix result: %+v", env.Data)
	}
	want := map[*fixFixture]string{&fixBetter: "better", &fixWorse: "worse", &fixUnsettled: "not_settled", &fixNotTestable: "not_testable", &fixPartial: "not_settled", &fixVoid: "not_settled"}
	for k, d := range want {
		if k.seq == f.seq && r.Direction != d {
			t.Errorf("direction %q, want %q", r.Direction, d)
		}
	}
	if r.Settled != (r.Direction == "better" || r.Direction == "worse") || r.NotTestable != (r.Direction == "not_testable") || r.Partial != f.partial {
		t.Errorf("result %+v", r.FixResult)
	}
	if len(env.Data.Pairs) != len(strings.Fields(f.seq)) {
		t.Errorf("%d pairs", len(env.Data.Pairs))
	}
	if f.seq == fixVoid.seq {
		d := r.Dropped
		if d == nil || d.Pairs != 7 || d.Of != 10 || d.Void != 7 || len(d.VoidReasons) != 1 || d.VoidReasons[0] != (clicontract.VoidReason{Reason: "rate limit", Pairs: 7}) ||
			!slices.ContainsFunc(env.Warnings, func(w string) bool {
				return strings.HasPrefix(w, "7 of 10 pairs were dropped as void (7 rate limit; 6 live, 1 your change)")
			}) {
			t.Errorf("dropped %+v, warnings %q", d, env.Warnings)
		}
		if env.Data.Pairs[0].Live != "void" || env.Data.Pairs[0].YourChange != "not_tested" || env.Data.Pairs[3].YourChange != "void" {
			t.Errorf("pairs %+v", env.Data.Pairs[:4])
		}
	} else if r.Dropped != nil {
		t.Errorf("dropped %+v", r.Dropped)
	}
	exposed := slices.ContainsFunc(env.Warnings, func(w string) bool {
		return strings.HasPrefix(w, "not testable: no candidate run fetched a candidate page through sax's proxy")
	})
	if exposed != (r.Direction == "not_testable") || r.PagesExposure == nil || (r.Direction == "not_testable") != (r.PagesExposure.Fetched == 0) {
		t.Errorf("exposure: warnings %q, %+v", env.Warnings, r.PagesExposure)
	}
}

// TestFixNeedsCap: sax fix with no --max-usd runs its estimate only (nothing else) and is refused
// U-NEEDS-CAP (exit 2), naming what a pair costs and the range for 8 to -n pairs, on stderr (one
// sax.error.v1 under --format json, stdout empty); --dry-run, -h and -plan are exempt, and the old
// form keeps its $10 default.
func TestFixNeedsCap(t *testing.T) {
	line := []string{"fix", "build/status-script", "--harness", "claude-code", "--pages", fixPrefix + "=" + fixFrom}
	for _, m := range []struct {
		suffix string
		pre    []string
	}{{".txt", nil}, {".json", []string{"--format", "json"}}} {
		t.Run(m.suffix, func(t *testing.T) {
			inSuiteFolder(t)
			fixedClock(t)
			ran := fixStub(t, fixBetter, 0)
			var out, errb bytes.Buffer
			if code := entry(context.Background(), append(slices.Clone(m.pre), line...), &out, &errb); code != 2 {
				t.Fatalf("exit %d; stderr %s; stdout %s", code, errb.String(), out.String())
			}
			if len(*ran) != 1 || !slices.Contains((*ran)[0].Args, "-estimate-only") {
				t.Errorf("ran %v: only the estimate may run", *ran)
			}
			if out.Len() != 0 {
				t.Errorf("stdout %q", out.String())
			}
			if _, err := os.Stat("runs"); err == nil {
				t.Error("a run folder was made")
			}
			got := versionRE.ReplaceAllString(errb.String(), `"sax_version": "(masked)"`)
			compareContractGolden(t, filepath.Join(contractDir, "fix-needs-cap"+m.suffix), got)
		})
	}
	// Exempt: --dry-run (the plan), -h (fix's help), -plan (its money caps it).
	for _, exempt := range [][]string{append(slices.Clone(line), "--dry-run"), append(slices.Clone(line), "-plan", "plan.json")} {
		inSuiteFolder(t)
		ran := fixStub(t, fixBetter, 0)
		var out, errb bytes.Buffer
		entry(context.Background(), exempt, &out, &errb)
		if strings.Contains(errb.String()+out.String(), "U-NEEDS-CAP") || strings.Contains(errb.String(), "needs --max-usd") {
			t.Errorf("%v refused: %s", exempt, errb.String())
		}
		if len(*ran) != 1 {
			t.Errorf("%v ran %v", exempt, *ran)
		}
	}
	// The line it offers keeps the consent flags given: only the cap is added.
	o := needsCapOutput(contractLine{shown: append(slices.Clone(line), "-allow-live", "-live-notice", "1a2b3c4d", "-v")},
		outrec.Estimate{PerRunUSD: outrec.USD(0.64), Pairs: 20})
	if c := o.Next[0].Command; !strings.HasSuffix(c, "-allow-live -live-notice 1a2b3c4d --max-usd <cap>") {
		t.Errorf("the run line: %s", c)
	}
	var low lowering
	if tr, err := low.translate([]string{"fix", "build/status-script", "-h"}); err != nil || tr.capEstimate != nil || tr.contract != "" {
		t.Errorf("-h: %+v %v", tr, err)
	}
	// The old form keeps its default cap.
	if opts, err := suiteBudgetOption(parseCommand("fix", nil)); err != nil || len(opts) != 1 {
		t.Errorf("the old form's default cap: %v %v", opts, err)
	}
}

// TestFixReportRefusals: --case on a fix's folder and --pair on another folder, or a pair the fix
// doesn't have, are refused before anything is read further (exit 2).
func TestFixReportRefusals(t *testing.T) {
	t.Chdir(t.TempDir())
	writeFixFolder(t, "fix1", fixBetter)
	writeRunFolder(t, "use1", quickAttempts)
	for _, c := range []struct {
		line []string
		want string
	}{
		{[]string{"report", "fix1", "--case", "build/status-script"}, "--pair <n> views one pair"},
		{[]string{"report", "fix1", "--pair", "99"}, "has pairs 1 to 9"},
		{[]string{"report", "use1", "--pair", "1"}, "isn't a fix's folder"},
		{[]string{"report", "fix1", "--pair", "1", "--regrade"}, "--pair views one pair of a fix's folder"},
	} {
		var out, errb bytes.Buffer
		if code := entry(context.Background(), c.line, &out, &errb); code != 2 || !strings.Contains(errb.String(), c.want) {
			t.Errorf("%v: exit %d, stderr %q", c.line, code, errb.String())
		}
	}
}

// settledAlone reports whether text says "settled" without the direction: anywhere but "better:
// settled", "worse: settled" and "not settled".
func settledAlone(text string) bool {
	for _, ok := range []string{"better: settled", "worse: settled", "not settled"} {
		text = strings.ReplaceAll(text, ok, "")
	}
	return strings.Contains(text, "settled")
}

// A -package fix's change line names both versions (the live runs' released one), or says the
// live runs had none under --no-live-package; a fix.json from before
// either keeps the old line.
func TestFixPackageChangeLines(t *testing.T) {
	pkg := func(released string) runfiles.FixManifestPackage {
		return runfiles.FixManifestPackage{FixPackage: runfiles.FixPackage{Manager: "npm", Name: "@acme/sdk", Version: "6.2.0", Released: released}}
	}
	for _, c := range []struct {
		m    runfiles.FixManifest
		want string
	}{
		{runfiles.FixManifest{Packages: []runfiles.FixManifestPackage{pkg("6.1.0")}}, "change: --package npm @acme/sdk at 6.2.0 (live: 6.1.0)"},
		{runfiles.FixManifest{Packages: []runfiles.FixManifestPackage{pkg("")}, NoLivePackage: true}, "change: --package npm @acme/sdk at 6.2.0 (live: none, --no-live-package)"},
		{runfiles.FixManifest{Packages: []runfiles.FixManifestPackage{pkg("")}}, "change: --package npm @acme/sdk at 6.2.0"},
	} {
		got := changeLines(&runfiles.FixOutput{Manifest: c.m})
		if !slices.Contains(got, c.want) {
			t.Errorf("%+v: %q, want %q", c.m, got, c.want)
		}
	}
}

// sax fix reads --no-live-package as a switch and --live-package as taking a value, before or
// after the case, so neither swallows the case's name.
func TestFixLivePackageFlags(t *testing.T) {
	for _, args := range [][]string{
		{"--no-live-package", "build/status-script", "--package", "npm:@acme/sdk@6.2.0"},
		{"build/status-script", "--live-package", "npm:@acme/sdk@6.1.0", "--package", "npm:@acme/sdk@6.2.0", "--no-live-package=false"},
	} {
		v, err := splitVerb(args, []string{"out"}, []string{"dry-run"}, "fix")
		if err != nil || len(v.pos) != 1 || v.pos[0] != "build/status-script" {
			t.Errorf("%q: %+v %v", args, v, err)
		}
	}
}

// A pair run one at a time says which of its runs were made, whichever side went first: the run
// fix.json lists without its folder is not_tested, and the unpaired fact names that side.
func TestFixPairRanEitherSide(t *testing.T) {
	ran := runfiles.FixRun{Dir: "/f/candidate/1", Passed: true}
	for _, c := range []struct {
		p            runfiles.FixPair
		live, change bool
	}{
		{runfiles.FixPair{I: 0, Baseline: runfiles.FixRun{Dir: "/f/baseline/0"}, Candidate: ran, Outcome: "win"}, true, true},
		{runfiles.FixPair{I: 1, Candidate: ran, Outcome: "unpaired", Ran: runfiles.RanChangeFirst}, false, true},
		{runfiles.FixPair{I: 2, Candidate: runfiles.FixRun{Dir: "/f/candidate/2", Void: "rate limit"}, Outcome: "dropped", Ran: runfiles.RanChangeFirst}, false, true},
		{runfiles.FixPair{I: 3, Baseline: runfiles.FixRun{Dir: "/f/baseline/3"}, Outcome: "unpaired"}, true, false},
		// A file written by hand, naming no folder: as fix once ran them.
		{runfiles.FixPair{I: 4, Outcome: "unpaired"}, true, false},
		{runfiles.FixPair{I: 5, Outcome: "tie"}, true, true},
	} {
		if l, ch := pairRan(c.p); l != c.live || ch != c.change {
			t.Errorf("pair %d: ran %v %v, want %v %v", c.p.I, l, ch, c.live, c.change)
		}
	}
	out := &runfiles.FixOutput{Case: "use/x", Harness: "claude-code", PairsRan: runfiles.PairsOneAtATime, Pairs: []runfiles.FixPair{
		{I: 0, Candidate: ran, Outcome: "unpaired", Ran: runfiles.RanChangeFirst},
		{I: 1, Candidate: runfiles.FixRun{Dir: "/f/candidate/1", Incomplete: "the sandbox went away"}, Outcome: "dropped", Ran: runfiles.RanChangeFirst},
	}}
	v := fixView{dir: t.TempDir(), out: out}
	rows := v.pairRows()
	if rows[0].Live != "not_tested" || rows[0].YourChange != "pass" || rows[1].Live != "not_tested" || rows[1].YourChange != "void" {
		t.Fatalf("rows %+v", rows)
	}
	if !slices.ContainsFunc(rows[0].Facts, func(f clicontract.Fact) bool {
		return f.Text == "live: not run (the fix stopped before it); left out of the result"
	}) {
		t.Errorf("facts %+v", rows[0].Facts)
	}
	o, err := v.pairOutput("2")
	if err != nil {
		t.Fatal(err)
	}
	if a := o.Data.Attempts; len(a) != 2 || a[0].State != "not_tested" || a[0].Facts[0].Text != "live: not run (the pair's other run dropped it first)" || a[1].State != "void" {
		t.Errorf("--pair 2: %+v", a)
	}
}
