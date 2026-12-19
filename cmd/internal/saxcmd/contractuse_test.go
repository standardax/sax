package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// suiteExampleAbs is the made-up Acme Mail config suite, absolute.
var suiteExampleAbs = must(filepath.Abs(suiteExample))

// inSuiteFolder runs the test in a new folder holding the example config suite (two cases,
// use/send-status and build/status-script) as its one config, vendor.json.
func inSuiteFolder(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	b, err := os.ReadFile(suiteExampleAbs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("vendor.json", b, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "CODEX_API_KEY", "GEMINI_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"} {
		t.Setenv(k, "")
	}
}

// fixtureAttempt is one attempt the stub writes: its case, harness, index, state and cost.
type fixtureAttempt struct {
	c, h  string
	i     int
	state string // pass, judge (a pass a judge also decided), fail, unreached, void
	usd   float64
}

// fullAttempts are a full run on claude-code and codex, -n 2: one of build/status-script's codex
// attempts was never made.
var fullAttempts = []fixtureAttempt{
	{"use/send-status", "claude-code", 0, "pass", 0.20},
	{"use/send-status", "claude-code", 1, "pass", 0.22},
	{"use/send-status", "codex", 0, "pass", 0.10},
	{"use/send-status", "codex", 1, "unreached", 0.12},
	{"build/status-script", "claude-code", 0, "fail", 0.60},
	{"build/status-script", "claude-code", 1, "void", 0.30},
	{"build/status-script", "codex", 0, "judge", 0.40},
}

// quickAttempts are a quick run on claude-code: one run of each case.
var quickAttempts = []fixtureAttempt{
	{"use/send-status", "claude-code", 0, "pass", 0.21},
	{"build/status-script", "claude-code", 0, "fail", 0.58},
}

// writeAttempt writes one attempt's record.json and verdict.json (none for a void one, whose
// record says the run couldn't be observed) under dir/<case>/<harness>/<i>.
func writeAttempt(t *testing.T, dir string, a fixtureAttempt) {
	t.Helper()
	d := filepath.Join(dir, strings.ReplaceAll(a.c, "/", "_"), a.h, fmt.Sprint(a.i))
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	r := rec.Record{SchemaVersion: verdict.SchemaVersion, Case: a.c, RunID: fmt.Sprintf("run%d", a.i), Harness: rec.Harness{Name: a.h, Model: "m"}, AgentUSD: a.usd,
		Given: []string{"acme"}}
	code := func(pass bool, desc string) verdict.Assertion {
		return verdict.Assertion{Kind: "require", Description: desc, Group: []string{"outcome"}, Applied: true, Pass: pass, Holds: pass,
			Proves: true, Reads: runfiles.ReadsResponse, Source: verdict.SourceCode, Role: verdict.RoleDecides}
	}
	v := verdict.Run{SchemaVersion: verdict.SchemaVersion}
	switch a.state {
	case "pass":
		v.Assertions = []verdict.Assertion{code(true, "a GET of the email's status, returning 2xx, happened")}
	case "judge":
		v.Assertions = []verdict.Assertion{code(true, "the script printed the status"),
			{Kind: "require", Description: "It prints the status in words.", Group: []string{"outcome"}, Applied: true, Pass: true, Holds: true,
				Reads: "judge", Source: verdict.SourceJudged, Role: verdict.RoleDecides, Judge: &verdict.JudgeRun{Model: "j"}}}
	case "fail":
		v.Assertions = []verdict.Assertion{code(false, "the script printed the status")}
	case "unreached":
		v.Assertions = []verdict.Assertion{code(false, "a GET of the email's status, returning 2xx, happened")}
		v.NoKeyedCall = "acme"
	case "void":
		r.Incomplete = "the exercise's start was killed (exit 137)"
	}
	files := map[string]any{"record.json": r}
	if a.state != "void" {
		files["verdict.json"] = v
	}
	for name, x := range files {
		b, err := json.Marshal(x)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// writeRunFolder writes a run of cases: selection.json (both cases selected) and as.
func writeRunFolder(t *testing.T, dir string, as []fixtureAttempt) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	sel := runfiles.SelectionFile{SchemaVersion: verdict.SchemaVersion, Command: "run",
		Selected: []runfiles.SelCase{{Case: "use/send-status"}, {Case: "build/status-script"}}}
	b, _ := json.Marshal(sel)
	if err := os.WriteFile(filepath.Join(dir, runfiles.SelectionFileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, a := range as {
		writeAttempt(t, dir, a)
	}
}

// useStub stands in for the operations sax test use and a config's bare sax test lower to: a
// suite run writes its run folder (as, under -run-dir, marked quick first when --quick chose it)
// and says its estimate on stderr; find's check writes the fixture probe.json. Each prints a
// legacy line on stdout, which the contract discards.
func useStub(t *testing.T, as []fixtureAttempt) *[]op {
	t.Helper()
	var ran []op
	old := execOp
	t.Cleanup(func() { execOp = old })
	execOp = func(_ context.Context, o op, stdout, stderr io.Writer) int {
		ran = append(ran, o)
		fmt.Fprintln(stdout, "LEGACY STDOUT: the old report")
		switch {
		case o.Handler == opCheck:
			dir := argValue(o.Args, "run-dir")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "probe.json"), contractFixture(t, "probe.json"), 0o644); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(stderr, "sax-check: reading Acme Mail's public surfaces…")
		case suiteCommand(o) == "run":
			fmt.Fprintln(stdout, "estimate: at most 8 runs (2 cases × 2 harnesses × 2), about $2.40, priced from the history; models: Claude Code m, Codex m")
			done, err := startQuick()
			if err != nil {
				t.Fatal(err)
			}
			writeRunFolder(t, suiteLineOf(o).cmd.value("run-dir"), as)
			done()
		default:
			t.Errorf("ran %v", o)
			return 1
		}
		return 0
	}
	return &ran
}

// TestUseContractGolden pins what sax test use, a config's bare sax test (quick, and with
// --fail-on) and sax report <folder> (--case too) print, compact, -v and --format json, through
// entry with the operation stood in for by one that writes a run folder: testdata/contract/
// <name>.txt, .v.txt and .json (-update rewrites them).
func TestUseContractGolden(t *testing.T) {
	for _, c := range []struct {
		name string
		line []string
		as   []fixtureAttempt
		pre  []fixtureAttempt // a run folder written before the line runs (sax report's)
		exit int
	}{
		{"use-full", []string{"test", "use", "--full", "--harness", "claude-code,codex", "-n", "2", "--out", "runs/use1", "--max-usd", "10"}, fullAttempts, nil, 0},
		{"test-quick", []string{"test", "--out", "runs/quick1"}, quickAttempts, nil, 0},
		{"test-fail-on", []string{"test", "use", "--full", "--harness", "claude-code,codex", "-n", "2", "--out", "runs/ci", "--max-usd", "10",
			"--fail-on", "use.fail_rate:max=20%", "--min-graded", "70%"}, fullAttempts, nil, 4},
		{"report-run", []string{"report", "runs/use1"}, nil, fullAttempts, 0},
		{"report-case", []string{"report", "runs/use1", "--case", "build/status-script"}, nil, fullAttempts, 0},
	} {
		for _, m := range []struct {
			suffix string
			pre    []string
			post   []string
		}{{".txt", nil, nil}, {".v.txt", nil, []string{"-v"}}, {".json", []string{"--format", "json"}, nil}} {
			t.Run(c.name+m.suffix, func(t *testing.T) {
				inSuiteFolder(t)
				fixedClock(t)
				useStub(t, c.as)
				if c.pre != nil {
					writeRunFolder(t, "runs/use1", c.pre)
				}
				var out, errb bytes.Buffer
				args := append(append(append([]string{}, m.pre...), c.line...), m.post...)
				code := entry(context.Background(), args, &out, &errb)
				if code != c.exit {
					t.Fatalf("exit %d, want %d; stderr %s\nstdout %s", code, c.exit, errb.String(), out.String())
				}
				if strings.Contains(out.String(), "LEGACY") {
					t.Errorf("stdout has the legacy output:\n%s", out.String())
				}
				if m.suffix == ".json" {
					if errb.Len() != 0 {
						t.Errorf("--format json wrote stderr: %q", errb.String())
					}
					env := oneObject(t, out.String())
					checkUseEnvelope(t, env, c.exit)
				}
				got := versionRE.ReplaceAllString(out.String(), `"sax_version": "(masked)"`)
				compareContractGolden(t, filepath.Join(contractDir, c.name+m.suffix), got)
			})
		}
	}
}

// checkUseEnvelope: real case IDs (never a roll-up), harness sub-rows, basis kept in JSON, and
// --fail-on's thresholds and error on the same envelope.
func checkUseEnvelope(t *testing.T, env clicontract.Envelope, exit int) {
	t.Helper()
	if env.Data == nil || env.Exit != exit || env.OK != (exit == 0) {
		t.Fatalf("%+v", env)
	}
	for _, c := range env.Data.Cases {
		if strings.Contains(c.Case, "*") {
			t.Errorf("case %q is a roll-up", c.Case)
		}
		if c.Stage == "use" && (len(c.Harnesses) == 0 || c.Basis == nil) {
			t.Errorf("use case %q has no harness rows or no basis", c.Case)
		}
	}
	if exit == exitThreshold {
		if env.Error == nil || env.Error.Code != "T-FAIL-ON" || env.Data.Result == nil || len(env.Data.Result.Thresholds) != 1 ||
			!env.Data.Result.Thresholds[0].Broke || env.Data.Result.Coverage == nil {
			t.Errorf("--fail-on: %+v %+v", env.Error, env.Data.Result)
		}
	}
}

// TestUseFailOnUnjudged: a threshold too little was graded for is T-UNJUDGED, exit 5, on the
// one stdout envelope, nothing on stderr.
func TestUseFailOnUnjudged(t *testing.T) {
	inSuiteFolder(t)
	useStub(t, fullAttempts)
	var out, errb bytes.Buffer
	code := entry(context.Background(), []string{"--format", "json", "test", "use", "--full", "--harness", "claude-code,codex", "-n", "2",
		"--out", "runs/ci", "--fail-on", "use.fail_rate:max=20%"}, &out, &errb)
	if code != exitNotEnough || errb.Len() != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	env := oneObject(t, out.String())
	if env.Error == nil || env.Error.Code != "T-UNJUDGED" || env.Exit != 5 || env.Data.Result.Thresholds[0].NotJudged == "" || env.Data.Result.Coverage.Enough {
		t.Errorf("%+v %+v", env.Error, env.Data.Result)
	}
}

// TestBareTestFindAfterUse: a config's bare sax test runs find first into a folder of its own,
// then use into its own new folder (quick's guard: it must be empty), and saves find's
// probe.json into the run folder only after use ran.
func TestBareTestFindAfterUse(t *testing.T) {
	inSuiteFolder(t)
	ran := useStub(t, quickAttempts)
	old := execOp
	execOp = func(ctx context.Context, o op, stdout, stderr io.Writer) int {
		if suiteCommand(o) == "run" {
			if _, err := os.Stat(filepath.Join("runs/q", "find")); err == nil {
				t.Error("find's probe.json was in the run folder before use ran")
			}
		}
		return old(ctx, o, stdout, stderr)
	}
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"--format", "json", "test", "--out", "runs/q"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s %s", code, errb.String(), out.String())
	}
	if len(*ran) != 2 || (*ran)[0].Handler != opCheck || suiteCommand((*ran)[1]) != "run" {
		t.Fatalf("ran %v", *ran)
	}
	if _, err := os.Stat(filepath.Join("runs/q", "find", "probe.json")); err != nil {
		t.Error("find's probe.json wasn't saved in the run folder")
	}
	if !quickMarkerAt("runs/q") {
		t.Error("the quick run's folder isn't marked")
	}
	env := oneObject(t, out.String())
	if got := strings.Join(env.Data.Header.Stages, ","); got != "find,use" || len(env.Data.Header.Harnesses) != 1 {
		t.Errorf("header %+v", env.Data.Header)
	}
	if !notTestedHas(env.Data.NotTested, "pick") {
		t.Errorf("not tested %+v", env.Data.NotTested)
	}
}

// notTestedHas reports whether nt names what.
func notTestedHas(nt []clicontract.NotTested, what string) bool {
	for _, n := range nt {
		if n.What == what {
			return true
		}
	}
	return false
}

// TestReportQuickFolder: sax report reads a quick run's folder as one, without --quick (the
// folder's quick.json says it); the old form's refusal names that working new form; two quick
// folders, or a quick and a full one, compare on the contract without --quick, with a warning.
func TestReportQuickFolder(t *testing.T) {
	inSuiteFolder(t)
	useStub(t, nil)
	writeRunFolder(t, "q1", quickAttempts)
	writeRunFolder(t, "q2", quickAttempts)
	for _, d := range []string{"q1", "q2"} {
		if err := os.WriteFile(filepath.Join(d, quickFile), []byte(`{"quick": true, "harness": "claude-code"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if k := reportKind("q1"); k != folderQuick {
		t.Fatalf("kind %q", k)
	}
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"--format", "json", "report", "q1"}, &out, &errb); code != 0 {
		t.Fatalf("report q1: exit %d %s", code, errb.String())
	}
	env := oneObject(t, out.String())
	if env.Schema != clicontract.SchemaReport || !notTestedHas(env.Data.NotTested, "the other cases, harnesses and repeats") {
		t.Errorf("report q1: %+v", env.Data)
	}
	// The old form: refused, naming the new form that works.
	out.Reset()
	errb.Reset()
	if code := entry(context.Background(), []string{"suite", "-config", "vendor.json", "--", "report", "q1"}, &out, &errb); code != 2 ||
		!strings.Contains(errb.String(), "report it with sax report <folder>, which reads a quick folder as one") {
		t.Errorf("old form: exit %d, stderr %q", code, errb.String())
	}
	// Two quick folders compare, on the contract, with the warning; a quick folder beside a full
	// one too (settled: quick vs quick, and quick vs full, compare with one warning).
	ran := stubOps(t)
	writeRunFolder(t, "full", quickAttempts)
	for _, c := range []struct{ older, newer, warn string }{
		{"q1", "q2", "both runs are quick"},
		{"q1", "full", "the older run is quick"},
	} {
		out.Reset()
		errb.Reset()
		if code := entry(context.Background(), []string{"report", "--compare", c.older, c.newer}, &out, &errb); code != 0 || len(*ran) != 0 ||
			!strings.Contains(out.String(), "warning: "+c.warn+" (one attempt a case, one harness): too few to show pick or use moving") {
			t.Errorf("compare %s %s: exit %d, ran %v, stdout %s, stderr %q", c.older, c.newer, code, *ran, out.String(), errb.String())
		}
	}
	// The old form of a quick folder beside a full one is still refused.
	errb.Reset()
	if code := entry(context.Background(), []string{"suite", "-config", "vendor.json", "--", "report", "-compare", "q1", "full"}, &out, &errb); code != 2 || len(*ran) != 0 {
		t.Errorf("old form, quick and full: exit %d, ran %v, stderr %q", code, *ran, errb.String())
	}
}

// TestQuickFolderDocs: docs/check/commands.md says sax report reads a quick folder as it is.
func TestQuickFolderDocs(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "check", "commands.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"`sax report <folder>` reads a quick run's folder as one, with no flag",
		"`sax report --compare` of two quick folders warns"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("commands.md doesn't say %q", want)
		}
	}
}

// TestQuickAndFullHarnesses: quick's one harness is sax.lock's pinned one whose key is set (in
// Claude Code, Codex, agy order, then by name), else the first pinned, else the first default
// harness whose key is set; --full without --harness runs sax.lock's pinned harnesses, or is
// refused U-NEEDS-HARNESS naming the harnesses whose keys are set.
func TestQuickAndFullHarnesses(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "sax.yaml")
	env := func(set ...string) func(string) string {
		return func(k string) string {
			for _, s := range set {
				if s == k {
					return "x"
				}
			}
			return ""
		}
	}
	l := defaultLowering
	l.getenv = env("CODEX_API_KEY", "ANTHROPIC_API_KEY")
	if h := l.firstHarness(cfg); h != "claude-code" {
		t.Errorf("no lock: %s", h)
	}
	if _, err := l.fullHarnesses("test", cfg); err == nil || !strings.Contains(err.Error(), "claude-code, codex") {
		t.Errorf("no lock, --full: %v", err)
	} else if c := contractUsage(err); c.Code != "U-NEEDS-HARNESS" || c.Exit != 2 {
		t.Errorf("code %+v", c)
	}
	lock := `{"harnesses": {"opencode": {"image": "i"}, "codex": {"image": "i"}, "agy": {"image": "i"}}}`
	if err := os.WriteFile(filepath.Join(dir, "sax.lock"), []byte(lock), 0o600); err != nil {
		t.Fatal(err)
	}
	if h := l.firstHarness(cfg); h != "codex" {
		t.Errorf("pinned codex, agy, opencode with codex's key: %s", h)
	}
	l.getenv = env()
	if h := l.firstHarness(cfg); h != "codex" {
		t.Errorf("pinned, no key set: %s (the first pinned)", h)
	}
	if hs, err := l.fullHarnesses("test", cfg); err != nil || hs != "codex,agy,opencode" {
		t.Errorf("pinned, --full: %q %v", hs, err)
	}
	// Quick takes one --harness; several are refused.
	inSuiteFolder(t)
	stubOps(t)
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"--format", "json", "test", "--harness", "claude-code,codex"}, &out, &errb); code != 2 ||
		!strings.Contains(errb.String(), "a quick test runs one harness") {
		t.Errorf("quick, two harnesses: exit %d %q", code, errb.String())
	}
	errb.Reset()
	if code := entry(context.Background(), []string{"--format", "json", "test", "--full"}, &out, &errb); code != 2 ||
		!strings.Contains(errb.String(), `"code": "U-NEEDS-HARNESS"`) {
		t.Errorf("--full: exit %d %q", code, errb.String())
	}
}

// checkSummary is a check's report.json summary: two tasks with the key on claude-code (one of
// them failed), and the pick study not run.
func checkSummary() runfiles.Summary {
	e := runfiles.SummaryExperience{Tested: true, Planned: 2, Attempted: 2, Graded: 2, Passed: 1, Failed: 1,
		PassedByBasis: map[string]int{runfiles.PassFact: 1, runfiles.PassJudgeDependent: 0, runfiles.PassJudgeOnly: 0}}
	return runfiles.Summary{Version: 3,
		ByStage: &runfiles.SummaryByStage{Use: runfiles.SummaryUse{SummaryExperience: e},
			Pick: runfiles.SummaryPick{NotTestedReason: "the pick study was skipped (-no-pick)"}},
		Succeeded: runfiles.SummarySucceeded{ByTask: []runfiles.SucceededCell{
			{Task: "signup", Harness: "claude-code", Mode: modeKeyed, Planned: 1, Passed: 1},
			{Task: "send-email", Harness: "claude-code", Mode: modeKeyed, Planned: 1, Failed: 1}}},
		Plan: []runfiles.PlannedAttempts{{Task: "signup", Harness: "claude-code", Mode: modeKeyed, N: 1}, {Task: "send-email", Harness: "claude-code", Mode: modeKeyed, N: 1}}}
}

// TestCheckContractGolden pins bare sax test on a vendor.json of tasks (the check, quick): find
// from its probe.json, use and pick from its report.json's summary by stage.
func TestCheckContractGolden(t *testing.T) {
	for _, m := range []struct {
		suffix string
		pre    []string
		post   []string
	}{{".txt", nil, nil}, {".v.txt", nil, []string{"-v"}}, {".json", []string{"--format", "json"}, nil}} {
		t.Run("test-tasks"+m.suffix, func(t *testing.T) {
			inConfigFolder(t)
			fixedClock(t)
			for _, k := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "CODEX_API_KEY", "GEMINI_API_KEY"} {
				t.Setenv(k, "")
			}
			old := execOp
			t.Cleanup(func() { execOp = old })
			execOp = func(_ context.Context, o op, stdout, stderr io.Writer) int {
				dir := argValue(o.Args, "run-dir")
				if o.Handler != opCheck || dir == "" {
					t.Errorf("ran %v", o)
					return 1
				}
				fmt.Fprintln(stderr, "sax-check: estimate about $0.40 (2 runs; claude-code; cap $5.00): fits")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				s := checkSummary()
				b, _ := json.Marshal(checkReport{Summary: &s})
				for name, data := range map[string][]byte{"probe.json": contractFixture(t, "probe.json"), "report.json": b} {
					if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				return 0
			}
			var out, errb bytes.Buffer
			args := append(append(append([]string{}, m.pre...), "test", "--out", "runs/check1"), m.post...)
			if code := entry(context.Background(), args, &out, &errb); code != 0 {
				t.Fatalf("exit %d: %s %s", code, errb.String(), out.String())
			}
			if strings.Contains(out.String(), "LEGACY") {
				t.Errorf("stdout has the check's own output:\n%s", out.String())
			}
			got := versionRE.ReplaceAllString(out.String(), `"sax_version": "(masked)"`)
			compareContractGolden(t, filepath.Join(contractDir, "test-tasks"+m.suffix), got)
			// sax report of the folder prints the same tables, as a report.
			out.Reset()
			if code := entry(context.Background(), append(append([]string{}, m.pre...), "report", "runs/check1"), &out, &errb); code != 0 ||
				!strings.Contains(out.String(), "send-email") {
				t.Errorf("report: exit %d\n%s", code, out.String())
			}
		})
	}
}

// TestReportLineFlags: sax report <folder> is the contract's view with --case, -v, the global
// flags and --config; another of report's flags (-failures) keeps its earlier form. A folder whose
// records name no credential given doesn't claim a test key was given.
func TestReportLineFlags(t *testing.T) {
	inSuiteFolder(t)
	writeRunFolder(t, "r1", quickAttempts)
	// A folder holding a fix's folder beside runs, and one holding a fix's arms: the earlier form's.
	writeRunFolder(t, "mixed", quickAttempts)
	os.MkdirAll(filepath.Join("mixed", "fix1"), 0o755)
	os.WriteFile(filepath.Join("mixed", "fix1", "fix.json"), []byte("{}"), 0o600)
	writeRunFolder(t, "fixarms", nil)
	writeAttempt(t, filepath.Join("fixarms", "baseline"), fixtureAttempt{"use/send-status", "codex", 0, "pass", 0.1})
	for line, want := range map[string]bool{
		"r1": true, "r1 --case use/send-status": true, "r1 -v": true, "r1 --format json": true, "r1 --config vendor.json": true,
		"r1 -failures": false, "r1 --compare r1": false, "r1 --regrade": false, "nowhere": false, "mixed": false, "fixarms": false,
	} {
		if _, ok := reportLine(strings.Fields(line)); ok != want {
			t.Errorf("%s: contract %v, want %v", line, ok, want)
		}
	}
	// Records naming no credential given: whether a key was given isn't known.
	writeRunFolder(t, "r2", quickAttempts)
	filepath.WalkDir("r2", func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == "record.json" {
			b, _ := os.ReadFile(p)
			var r rec.Record
			json.Unmarshal(b, &r)
			r.Given = nil
			b, _ = json.Marshal(r)
			os.WriteFile(p, b, 0o600)
		}
		return nil
	})
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"--format", "json", "report", "r2"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d %s", code, errb.String())
	}
	env := oneObject(t, out.String())
	if notTestedHas(env.Data.NotTested, "use: sign up") || !strings.Contains(env.Data.Stages[0].Sub[0].Tested, "not known") {
		t.Errorf("mode unknown: %+v %+v", env.Data.NotTested, env.Data.Stages[0].Sub[0])
	}
}

// A run that failed under --fail-on: its own failure is the error and its exit, and each
// threshold says it wasn't judged.
func TestUseFailOnRunFailed(t *testing.T) {
	inSuiteFolder(t)
	useStub(t, quickAttempts)
	old := execOp
	execOp = func(ctx context.Context, o op, stdout, stderr io.Writer) int {
		old(ctx, o, stdout, stderr)
		fmt.Fprintln(stderr, "sax: a run failed: the sandbox couldn't start")
		return 1
	}
	var out, errb bytes.Buffer
	code := entry(context.Background(), []string{"--format", "json", "test", "use", "--full", "--harness", "claude-code", "--out", "runs/f",
		"--fail-on", "use.fail_rate:max=20%"}, &out, &errb)
	if code != 1 || errb.Len() != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	env := oneObject(t, out.String())
	if env.Error == nil || env.Error.Exit != 1 || strings.HasPrefix(env.Error.Code, "T-") || len(env.Data.Result.Thresholds) != 1 ||
		!strings.Contains(env.Data.Result.Thresholds[0].NotJudged, "the run failed") {
		t.Errorf("%+v %+v", env.Error, env.Data.Result)
	}
}

// A folder read as it is that holds keyless attempts beside keyed ones counts the keyed ones,
// as the run's own summary does: a keyless attempt is never a graded one.
func TestReportMixedKeyless(t *testing.T) {
	inSuiteFolder(t)
	writeRunFolder(t, "mix", quickAttempts)
	writeAttempt(t, "mix", fixtureAttempt{"use/send-status", "codex", 0, "fail", 0.1})
	p := filepath.Join("mix", "use_send-status", "codex", "0", "record.json")
	b, _ := os.ReadFile(p)
	var r rec.Record
	json.Unmarshal(b, &r)
	r.Keyless = &rec.Keyless{}
	b, _ = json.Marshal(r)
	os.WriteFile(p, b, 0o600)
	u, err := readUseRun("mix", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.stage(func(string) bool { return true }); got.Counts.Fail != clicontract.N(1) || got.Counts.Pass != clicontract.N(1) {
		t.Errorf("counts %+v", got.Counts)
	}
}
