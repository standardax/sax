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

	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// readyFixture is a readiness whose checks are docs, request and auth wall, each one part.
func readyFixture(docs, request, wall string) *verdict.Readiness {
	part := func(name, r, why string) verdict.ReadyCheck {
		return verdict.ReadyCheck{Result: verdict.Combine(r), Parts: []verdict.ReadyPart{{Part: name, Result: r, Basis: verdict.BasisFact, Why: why}}}
	}
	r := &verdict.Readiness{Rules: verdict.ReadyRules, Checks: verdict.ReadyChecks{
		Docs:     part("read", docs, "read 2 page(s) of the product's docs before its request"),
		Request:  part("key", request, "it sent the key where the product takes it"),
		AuthWall: part("wall", wall, "the product refused the key (401, status)")}}
	if docs == verdict.ReadyFailed {
		r.Checks.Docs.Parts[0].Why = "wrote its request without reading the product's docs"
	}
	r.Result = verdict.ReadyResult(r.Checks)
	r.Why = "made by hand for the test"
	return r
}

// readyAttempt is a keyless attempt and its readiness (nil: none, as a verdict from before it).
type readyAttempt struct {
	fixtureAttempt
	ready *verdict.Readiness
}

// writeKeylessAttempt writes a as a keyless attempt: its record held the credential as a
// placeholder, its verdict is keyless (a missed requirement settles not graded) with ready.
func writeKeylessAttempt(t *testing.T, dir string, a readyAttempt) {
	t.Helper()
	writeAttempt(t, dir, a.fixtureAttempt)
	d := filepath.Join(dir, strings.ReplaceAll(a.c, "/", "_"), a.h, fmt.Sprint(a.i))
	patch := func(name string, f func(m map[string]any)) {
		b, err := os.ReadFile(filepath.Join(d, name))
		if err != nil {
			return
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		f(m)
		b, _ = json.Marshal(m)
		if err := os.WriteFile(filepath.Join(d, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	patch("record.json", func(m map[string]any) {
		m["keyless"] = rec.Keyless{Credentials: []string{"acme"}, Cap: 10, Requests: 1}
		delete(m, "given")
	})
	patch("verdict.json", func(m map[string]any) {
		m["keyless"] = true
		if a.ready != nil {
			m["ready_up_to_auth"] = a.ready
		}
	})
}

// keylessStub stands in for sax test use --keyless's run: it writes a run folder of as.
func keylessStub(t *testing.T, as []readyAttempt) {
	t.Helper()
	old := execOp
	t.Cleanup(func() { execOp = old })
	execOp = func(_ context.Context, o op, stdout, stderr io.Writer) int {
		if suiteCommand(o) != "run" || !keylessOp(o) {
			t.Errorf("ran %v", o)
			return 1
		}
		fmt.Fprintln(stdout, "estimate: at most 4 runs (2 cases × 2 harnesses × 1), about $0.40, priced from the history; models: Claude Code m, Codex m")
		writeKeylessFolder(t, suiteLineOf(o).cmd.value("run-dir"), as)
		return 0
	}
}

// writeKeylessFolder writes a keyless run of cases: selection.json (both cases) and as.
func writeKeylessFolder(t *testing.T, dir string, as []readyAttempt) {
	t.Helper()
	writeRunFolder(t, dir, nil)
	for _, a := range as {
		writeKeylessAttempt(t, dir, a)
	}
}

var (
	readyHeld    = readyFixture(verdict.ReadyHeld, verdict.ReadyHeld, verdict.ReadyHeld)
	readyNoDocs  = readyFixture(verdict.ReadyFailed, verdict.ReadyHeld, verdict.ReadyHeld)
	readyNoJudge = readyFixture(verdict.ReadyHeld, verdict.ReadyHeld, verdict.ReadyUnknown)
)

// keylessAttempts are a keyless run on claude-code and codex, -n 1, of both cases: use/send-status
// needs the key (ready on codex, not ready on claude-code), build/status-script's claude-code attempt
// can't tell, its codex attempt void.
var keylessAttempts = []readyAttempt{
	{fixtureAttempt{"use/send-status", "claude-code", 0, "fail", 0.10}, readyNoDocs},
	{fixtureAttempt{"use/send-status", "codex", 0, "fail", 0.10}, readyHeld},
	{fixtureAttempt{"build/status-script", "claude-code", 0, "fail", 0.10}, readyNoJudge},
	{fixtureAttempt{"build/status-script", "codex", 0, "void", 0.10}, nil},
}

// legacyKeylessAttempts are the same run judged before readiness: none has one.
var legacyKeylessAttempts = []readyAttempt{
	{fixtureAttempt{"use/send-status", "claude-code", 0, "fail", 0.10}, nil},
	{fixtureAttempt{"use/send-status", "codex", 0, "fail", 0.10}, nil},
	{fixtureAttempt{"build/status-script", "claude-code", 0, "fail", 0.10}, nil},
	{fixtureAttempt{"build/status-script", "codex", 0, "fail", 0.10}, nil},
}

// voidKeylessAttempts: every attempt void.
var voidKeylessAttempts = []readyAttempt{
	{fixtureAttempt{"use/send-status", "claude-code", 0, "void", 0.10}, nil},
	{fixtureAttempt{"use/send-status", "codex", 0, "void", 0.10}, nil},
	{fixtureAttempt{"build/status-script", "claude-code", 0, "void", 0.10}, nil},
	{fixtureAttempt{"build/status-script", "codex", 0, "void", 0.10}, nil},
}

// TestReadyContractGolden pins the keyless readiness rows: a keyless run of cases (ready, not
// ready, can't tell, void), its --fail-on use.keyless_ready_rate, sax report --case's attempts,
// a run judged before readiness (no row) and an all-void one, compact, -v and --format json
// (testdata/contract/<name>, -update rewrites them).
func TestReadyContractGolden(t *testing.T) {
	keyless := []string{"test", "use", "--full", "--keyless", "--harness", "claude-code,codex", "-n", "1", "--out", "runs/kl1", "--max-usd", "10"}
	for _, c := range []struct {
		name string
		line []string
		as   []readyAttempt
		pre  []readyAttempt
		exit int
	}{
		{"use-keyless-ready", keyless, keylessAttempts, nil, 0},
		{"use-keyless-ready-fail-on", append(append([]string{}, keyless...), "--fail-on", "use.keyless_ready_rate:min=50%", "--min-graded", "50%"), keylessAttempts, nil, 5},
		{"use-keyless-legacy", keyless, legacyKeylessAttempts, nil, 0},
		{"use-keyless-void", keyless, voidKeylessAttempts, nil, 0},
		{"report-keyless-case", []string{"report", "runs/kl0", "--case", "use/send-status"}, nil, keylessAttempts, 0},
	} {
		for _, m := range []struct {
			suffix string
			pre    []string
			post   []string
		}{{".txt", nil, nil}, {".v.txt", nil, []string{"-v"}}, {".json", []string{"--format", "json"}, nil}} {
			t.Run(c.name+m.suffix, func(t *testing.T) {
				inSuiteFolder(t)
				fixedClock(t)
				keylessStub(t, c.as)
				if c.pre != nil {
					writeKeylessFolder(t, "runs/kl0", c.pre)
				}
				var out, errb bytes.Buffer
				args := append(append(append([]string{}, m.pre...), c.line...), m.post...)
				if code := entry(context.Background(), args, &out, &errb); code != c.exit {
					t.Fatalf("exit %d, want %d; stderr %s\nstdout %s", code, c.exit, errb.String(), out.String())
				}
				if m.suffix == ".json" {
					checkReadyEnvelope(t, c.name, oneObject(t, out.String()))
				}
				got := versionRE.ReplaceAllString(out.String(), `"sax_version": "(masked)"`)
				compareContractGolden(t, filepath.Join(contractDir, c.name+m.suffix), got)
			})
		}
	}
}

// checkReadyEnvelope: the readiness row is beside use's rows, never a pass (its counts null), and
// the existing keyless rows (sign up, the work) are unchanged; a run judged before readiness has
// no row.
func checkReadyEnvelope(t *testing.T, name string, env clicontract.Envelope) {
	t.Helper()
	if env.Data == nil || len(env.Data.Stages) == 0 {
		t.Fatalf("%s: %+v", name, env)
	}
	use := env.Data.Stages[len(env.Data.Stages)-1]
	var row *clicontract.StageRow
	for i, s := range use.Sub {
		if s.Stage == "ready up to auth" {
			row = &use.Sub[i]
		}
	}
	switch {
	case name == "use-keyless-legacy":
		if row != nil {
			t.Errorf("%s: a readiness row with none assessed: %+v", name, row)
		}
		return
	case strings.HasPrefix(name, "report-"):
		if len(env.Data.Attempts) != 2 || env.Data.Attempts[0].ReadyUpToAuth == nil {
			t.Errorf("%s: attempts %+v", name, env.Data.Attempts)
		}
	}
	if row == nil || row.ReadyUpToAuth == nil || row.Pass.Applies() || row.Fail.Applies() || row.NotGraded.Applies() || row.Basis != nil {
		t.Fatalf("%s: the readiness row %+v", name, row)
	}
	if use.Sub[0].Stage != "sign up" || use.Sub[1].Stage != "the work" || !strings.HasSuffix(row.Tested, "Not a pass.") {
		t.Errorf("%s: use's rows %+v", name, use.Sub)
	}
	if p, _ := use.Pass.Value(); p != 0 {
		t.Errorf("%s: a keyless attempt passed: %+v", name, use.Counts)
	}
}

// TestCheckReadyContract: a check's report.json readiness (mixed keyed and keyless: keyless cells
// are left out of the use counts) is a sub-row after keyless reach, whose words say it's reach,
// not readiness; the use counts are the keyed attempts' alone, as before.
func TestCheckReadyContract(t *testing.T) {
	s := checkSummary()
	na := 0
	s.ByStage.Use.Keyless = &runfiles.SummaryKeyless{Planned: 2, Attempted: 2, Graded: 2, ReachedFirstCall: 2}
	s.ByStage.Use.ReadyUpToAuth = &runfiles.SummaryReadyUpToAuth{Ready: 1, NotReady: 1, Assessed: 2,
		Checks: runfiles.ReadyChecksCounts{Docs: runfiles.ReadyCheckCounts{Held: 1, Failed: 1}, Request: runfiles.ReadyCheckCounts{Held: 2},
			AuthWall: runfiles.ReadyCheckCounts{Held: 2, NotApplicable: &na}},
		Cells: []runfiles.ReadyCell{{Task: "send-email", Harness: "claude-code", Planned: 2, Ready: 1, NotReady: 1}}}
	row := checkUseStage(s.ByStage.Use)
	var names []string
	for _, r := range row.Sub {
		names = append(names, r.Stage)
	}
	if strings.Join(names, ",") != "sign up,connect,the work,keyless,rates,ready up to auth" {
		t.Fatalf("rows %v", names)
	}
	if !strings.HasSuffix(row.Sub[3].Tested, "(reach, not readiness)") || row.Sub[5].Tested != "1 of 2 agent runs did everything up to the key. 1 got stuck before it. 0 couldn't be told. (stuck at: docs 1) Not a pass." {
		t.Errorf("%q %q", row.Sub[3].Tested, row.Sub[5].Tested)
	}
	if p, _ := row.Pass.Value(); p != 1 {
		t.Errorf("use's passes are the keyed attempts': %+v", row.Counts)
	}
	b, _ := json.Marshal(row.Sub[5])
	if !strings.Contains(string(b), `"pass":null`) || !strings.Contains(string(b), `"ready_up_to_auth":{"ready":1,"not_ready":1`) {
		t.Errorf("JSON %s", b)
	}
	// A keyless-only check's case rows carry their cells' counts (no check results).
	cases := checkCases([]runfiles.SucceededCell{{Task: "send-email", Harness: "claude-code", Mode: modeKeyless, Planned: 2, NotGraded: 2}}, s.ByStage.Use.ReadyUpToAuth)
	if r := cases[0].Harnesses[0].ReadyUpToAuth; r == nil || r.Ready != 1 || r.NotReady != 1 || r.Checks != nil || cases[0].ReadyUpToAuth == nil {
		t.Errorf("case rows %+v", cases[0])
	}
}

// TestCheckReadyContractGolden pins a check's readiness from its report.json (mixed keyed and
// keyless: the keyed attempts' counts as before, keyless reach "(reach, not readiness)", the
// readiness sub-row after it), compact, -v and --format json.
func TestCheckReadyContractGolden(t *testing.T) {
	for _, m := range []struct {
		suffix string
		pre    []string
		post   []string
	}{{".txt", nil, nil}, {".v.txt", nil, []string{"-v"}}, {".json", []string{"--format", "json"}, nil}} {
		t.Run("test-tasks-mixed-ready"+m.suffix, func(t *testing.T) {
			inConfigFolder(t)
			fixedClock(t)
			for _, k := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "CODEX_API_KEY", "GEMINI_API_KEY"} {
				t.Setenv(k, "")
			}
			old := execOp
			t.Cleanup(func() { execOp = old })
			execOp = func(_ context.Context, o op, stdout, stderr io.Writer) int {
				dir := argValue(o.Args, "run-dir")
				fmt.Fprintln(stderr, "sax-check: estimate about $0.80 (4 runs; claude-code; cap $5.00): fits")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				s := mixedReadySummary()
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
			got := versionRE.ReplaceAllString(out.String(), `"sax_version": "(masked)"`)
			compareContractGolden(t, filepath.Join(contractDir, "test-tasks-mixed-ready"+m.suffix), got)
		})
	}
}

// mixedReadySummary is checkSummary's keyed attempts with a keyless run of both tasks beside them:
// keyless reach, and readiness (send-email ready once, not ready once on its request; signup can't
// tell).
func mixedReadySummary() runfiles.Summary {
	s := checkSummary()
	na := 0
	s.ByStage.Use.Keyless = &runfiles.SummaryKeyless{Planned: 3, Attempted: 3, Graded: 3, ReachedFirstCall: 3}
	s.ByStage.Use.ReadyUpToAuth = &runfiles.SummaryReadyUpToAuth{Ready: 1, NotReady: 1, Unknown: 1, Assessed: 3,
		Checks: runfiles.ReadyChecksCounts{Docs: runfiles.ReadyCheckCounts{Held: 3}, Request: runfiles.ReadyCheckCounts{Held: 2, Failed: 1},
			AuthWall: runfiles.ReadyCheckCounts{Held: 2, Unknown: 1, NotApplicable: &na}},
		FailedParts: map[string]int{"request.key": 1},
		Cells: []runfiles.ReadyCell{{Task: "send-email", Harness: "claude-code", Planned: 2, Ready: 1, NotReady: 1},
			{Task: "signup", Harness: "claude-code", Planned: 1, Unknown: 1}}}
	s.Plan = append(s.Plan, runfiles.PlannedAttempts{Task: "send-email", Harness: "claude-code", Mode: modeKeyless, N: 2},
		runfiles.PlannedAttempts{Task: "signup", Harness: "claude-code", Mode: modeKeyless, N: 1})
	return s
}

// TestReadinessSymptomRows: a part that failed in keyless attempts is a Fact of its keyless-*
// check, one row per part, counted over the keyless runs with a readiness (never the keyed
// columns), never a ranked issue of the product; an unknown readiness's failed part (a check that
// errored) makes no row; without readiness the checks aren't tested.
func TestReadinessSymptomRows(t *testing.T) {
	b := newBuilder(crawlkit(t), modeKeyless)
	errored := notReady()
	errored.Result = verdict.ReadyUnknown
	for i, r := range []*verdict.Readiness{notReady(), notReady(), errored, nil} {
		tr := run3(fmt.Sprint("keyless/", i), "codex", "t", Pack{Mode: modeKeyless})
		tr.ready = r
		b.runs = append(b.runs, tr)
		b.nByH["codex"]++
	}
	kd := run3("keyed/0", "codex", "t", Pack{Mode: modeKeyed})
	b.runs = append(b.runs, kd)
	b.nByH["codex"]++
	b.addRuns(nil, false)
	rep := b.finish()
	for _, id := range []string{checkcatalog.KeylessDocs, checkcatalog.KeylessRequest, checkcatalog.KeylessAuthWall} {
		fs := findings(rep, id)
		if len(fs) != 1 || fs[0].Status != stFact || len(fs[0].Counts) != 1 || fs[0].Counts[0].K != 2 || fs[0].Counts[0].N != 3 ||
			fs[0].Counts[0].Mode != modeKeyless {
			t.Errorf("%s: %+v", id, fs)
		}
		if c := checkOf(t, rep, id); c.Result != resInfo {
			t.Errorf("%s: %+v", id, c)
		}
		for _, is := range rep.Summary.Issues {
			if is.Check == id {
				t.Errorf("%s ranked as the product's issue", id)
			}
		}
	}
	if fs := findings(rep, checkcatalog.KeylessDocs); !strings.Contains(fs[0].Text, "stuck before the key, docs (read): wrote its request") {
		t.Errorf("text %q", fs[0].Text)
	}
	none := newBuilder(crawlkit(t), modeKeyless)
	none.runs = append(none.runs, run3("keyless/0", "codex", "t", Pack{Mode: modeKeyless}))
	none.nByH["codex"]++
	none.addRuns(nil, false)
	if c := checkOf(t, none.finish(), checkcatalog.KeylessDocs); c.Result != resNotTested {
		t.Errorf("no readiness: %+v", c)
	}
}

// TestReadyTasks: a vendor.json's tasks that need the key for readiness: keyless with the
// credential, never key_optional or opted out (ready: false); none without a credential.
func TestReadyTasks(t *testing.T) {
	c := crawlkit(t)
	c.Tasks = append(c.Tasks, Task{ID: "optional", KeyOptional: true}, Task{ID: "off", Ready: &checkconfig.TaskReady{Off: true}}, Task{ID: "free", Accountless: true})
	got := newBuilder(c, modeKeyless).readyTasks()
	want := map[string]bool{"scrape-billing": true, "optional": false, "off": false}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%v, want %v", got, want)
	}
	c.Credential = nil
	if got := newBuilder(c, modeKeyless).readyTasks(); got["scrape-billing"] {
		t.Errorf("no credential: %v", got)
	}
}
