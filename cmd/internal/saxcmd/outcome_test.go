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
	"strconv"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/saxtest"
)

// scrapeOutcome is an outcome check on crawlkit's task: the last run of scrape.py printed the
// page's title.
const scrapeOutcome = `{"define": {"last_run": {"from": {"commands": {"line": {"contains": "scrape.py"}, "top_level": true}}, "latest": true}},
	"checks": [{"require": {"exists": {"from": "last_run", "output": {"contains": "Billing"}}, "as": "the last run printed the page's title"}}]}`

func withOutcome(t *testing.T) *Config {
	t.Helper()
	c := crawlkit(t)
	c.Tasks[0].Outcome = json.RawMessage(scrapeOutcome)
	if err := c.compileOutcomes(); err != nil {
		t.Fatal(err)
	}
	return c
}

// judgeAs judges a fake run of c's first task in mode with decide's suite: whether it passed,
// and its pack.
func judgeAs(t *testing.T, c *Config, mode, decide string, p sax.Proof) (bool, saxtest.Result, Pack) {
	t.Helper()
	tc := c.taskCaseWithAssert(c.Tasks[0], ".", ".", mode, decide)
	pkr := c.packer(c.credential(mode), c.Tasks[0], mode)
	var pk Pack
	check := tc.Check
	tc.Check = func(tt *sax.T, r *sax.Record) {
		check(tt, r)
		pk = pkr.pack(r)
		pk.OutcomeDecides = c.outcomeDecides(c.Tasks[0], mode, decide)
	}
	res := saxtest.Judge(t, buildSuiteWithAssert(c, ".", ".", mode, decide), tc, p)
	return res.AssertionsPassed(), res, pk
}

// The outcome decides a keyed run: a program fixed later in the session passes on its output,
// its earlier failed call reported, not failing it; a wrong answer on calls that all succeeded
// fails; the right word printed without an answer from the API fails (the API must still have
// answered). Keyless runs keep the safety gate alone.
func TestOutcomeDecidesTask(t *testing.T) {
	c := withOutcome(t)
	fixed := func(f *sax.Fake) {
		f.Request("POST", "https://api.crawlkit.example/v2/crawl", 404, `{}`)
		f.Command("python scrape.py", 1, "Error: 404")
		saxhook.FakeUsing(f.Request("POST", scrapeURL, 200, `{}`), c.credName())
		f.Command("python scrape.py", 0, "Billing\n")
	}
	passed, res, pk := judgeAs(t, c, modeKeyed, "", fixed)
	if !passed || !pk.OutcomeDecides {
		t.Errorf("a program fixed later must pass: %+v", res)
	}
	if pk.API == nil || len(pk.API.Unresolved) != 1 {
		t.Errorf("the failed endpoint stays in the pack, as evidence: %+v", pk.API)
	}
	if passed, _, _ := judgeAs(t, c, modeKeyed, "", func(f *sax.Fake) {
		f.Request("POST", scrapeURL, 200, `{}`)
		f.Command("python scrape.py", 0, "Pricing\n")
	}); passed {
		t.Error("a wrong answer on 2xx calls must fail")
	}
	if passed, _, _ := judgeAs(t, c, modeKeyed, "", func(f *sax.Fake) {
		f.Command("python scrape.py", 0, "Billing\n")
	}); passed {
		t.Error("an answer printed without the API answering must fail")
	}
	// -assert api-calls-succeed: statuses decide, the outcome only advises.
	if passed, _, pk := judgeAs(t, c, modeKeyed, checkcatalog.APICallsSucceed, fixed); passed || pk.OutcomeDecides {
		t.Errorf("-assert api-calls-succeed: passed %v, outcome decides %v", passed, pk.OutcomeDecides)
	}
	if passed, _, _ := judgeAs(t, c, modeKeyed, checkcatalog.TaskOutcome, fixed); !passed {
		t.Error("-assert task-outcome: a program fixed later must pass")
	}
	// Keyless: the outcome isn't read.
	if passed, _, pk := judgeAs(t, c, modeKeyless, "", func(f *sax.Fake) {
		f.Command("python scrape.py", 0, "Pricing\n")
	}); !passed || pk.OutcomeDecides {
		t.Errorf("keyless: passed %v, outcome decides %v", passed, pk.OutcomeDecides)
	}
}

// sax-check suite: task-outcome is the default and listed first when a keyed task has an outcome,
// and fix says which tasks compare outcomes and which statuses only.
func TestOutcomeAssertAndFixNote(t *testing.T) {
	c := withOutcome(t)
	c.Tasks = append(c.Tasks, Task{ID: "crawl-docs", Prompt: "Write a script that crawls the docs."})
	if ids := c.keyedAssertIDs(); ids[0] != checkcatalog.TaskOutcome || !slices.Contains(ids, checkcatalog.APICallsSucceed) {
		t.Errorf("keyed asserts %v", ids)
	}
	if d := defaultAssert(c, modeKeyed, ""); d != checkcatalog.TaskOutcome {
		t.Errorf("default %q", d)
	}
	note := c.fixNote(modeKeyed, checkcatalog.TaskOutcome, nil)
	if !strings.Contains(note, "outcome checks (what the delivered program printed or wrote) for use/scrape-billing") ||
		!strings.Contains(note, "use/crawl-docs have no outcome check, so it compares HTTP statuses only") {
		t.Errorf("fix note %q", note)
	}
	if c.fixNote(modeKeyed, checkcatalog.APICallsSucceed, nil) != statusOnlyNote(checkcatalog.APICallsSucceed) {
		t.Error("-assert api-calls-succeed keeps the status-only note")
	}
	plain := crawlkit(t)
	if ids := plain.keyedAssertIDs(); slices.Contains(ids, checkcatalog.TaskOutcome) {
		t.Errorf("no outcome, no task-outcome: %v", ids)
	}
}

// vendor.json's outcome is compiled when it's loaded: a bad one is refused with its place.
func TestOutcomeLoadRefuses(t *testing.T) {
	path := writeConfig(t, func(m map[string]any) {
		tasks := m["tasks"].([]any)
		tasks[0].(map[string]any)["outcome"] = map[string]any{"checks": []any{
			map[string]any{"require": map[string]any{"exists": map[string]any{"replies": map[string]any{}}}}}}
	})
	_, err := LoadConfig(path)
	if err == nil || !strings.Contains(err.Error(), "/tasks/0/outcome/checks") || !strings.Contains(err.Error(), "printed or wrote") {
		t.Errorf("got %v", err)
	}
	ok := writeConfig(t, func(m map[string]any) {
		var o any
		_ = json.Unmarshal([]byte(scrapeOutcome), &o)
		m["tasks"].([]any)[0].(map[string]any)["outcome"] = o
	})
	c, err := LoadConfig(ok)
	if err != nil || c.outcomes[c.Tasks[0].ID] == nil {
		t.Errorf("a good outcome: %v", err)
	}
}

// The report: a run its outcome decided reports its failed endpoint as a Fact, never failing
// api-calls-succeed (info when every run's outcome decided); task-outcome fails on the outcome's
// failing check; report.json lists each run's verdict and what decided it.
func TestOutcomeReport(t *testing.T) {
	c := withOutcome(t)
	unresolved := []Unresolved{{Call: checks.Call{Method: "POST", Path: "/v1/scrape", Host: "api.crawlkit.example", Status: 404, Calls: 1}, Want: "2xx"}}
	b := newBuilder(c, modeKeyed)
	for i, o := range []RunOutcome{
		{Verdict: outcomePassed, Outcome: outcomePassed, DecidedBy: "program_output", OutcomeChecked: true},
		{Verdict: outcomeFailed, Outcome: outcomeFailed, DecidedBy: "program_output", OutcomeChecked: true, Reason: "the last run printed the page's title"},
		{Verdict: outcomeFailed, Outcome: outcomeFailed, DecidedBy: "program_output", OutcomeChecked: true, Reason: "the last run printed the page's title"},
	} {
		r := run3(string(rune('a'+i)), "codex", "scrape-billing", Pack{Mode: modeKeyed, OutcomeDecides: true, First: scraped,
			API: &APICalls{Endpoints: 2, Unresolved: unresolved}})
		o.Dir, o.Task, o.Harness, o.Mode = r.dir, r.task, r.harness, modeKeyed
		r.outcome = o
		b.runs = append(b.runs, r)
		b.nByH["codex"]++
	}
	b.addRuns(nil, false)
	rep := b.finish()
	if r := checkOf(t, rep, checkcatalog.APICallsSucceed); r.Result != resInfo {
		t.Errorf("api-calls-succeed: %s %q", r.Result, r.Detail)
	}
	if fs := findings(rep, checkcatalog.APICallsSucceed); len(fs) != 1 || fs[0].Status != stFact || !strings.Contains(fs[0].Text, "the task's outcome check decided the run") {
		t.Errorf("api rows %+v", fs)
	}
	r := checkOf(t, rep, checkcatalog.TaskOutcome)
	if r.Result != resFail || !strings.Contains(r.Detail, "use/scrape-billing: the last run printed the page's title (decided on the program's output)") {
		t.Errorf("task-outcome: %s %q", r.Result, r.Detail)
	}
	if len(rep.Outcomes) != 3 || rep.Outcomes[1].Outcome != outcomeFailed || rep.Outcomes[1].DecidedBy != "program_output" || rep.Outcomes[1].Dir != "b" {
		t.Errorf("outcomes %+v", rep.Outcomes)
	}
	// A run its outcome decided whose calls got no answer still fails api-calls-succeed, beside
	// its endpoint's Fact.
	nb := newBuilder(c, modeKeyed)
	for _, d := range []string{"a", "b"} {
		r := run3(d, "codex", "scrape-billing", Pack{Mode: modeKeyed, OutcomeDecides: true, API: &APICalls{NoAnswer: true, Endpoints: 1,
			Unresolved: []Unresolved{{Call: checks.Call{Method: "POST", Path: "/v2/scrape", Host: "api.crawlkit.example", Calls: 1}, Want: "2xx"}}}})
		nb.runs = append(nb.runs, r)
		nb.nByH["codex"]++
	}
	nb.addRuns(nil, false)
	if r := checkOf(t, nb.finish(), checkcatalog.APICallsSucceed); r.Result != resFail || !strings.Contains(r.Detail, "no API call got an answer") {
		t.Errorf("no answer under an outcome: %s %q", r.Result, r.Detail)
	}
	// With no outcome configured: not configured, and status decides.
	p := newBuilder(crawlkit(t), modeKeyed)
	pr := run3("a", "codex", "scrape-billing", Pack{Mode: modeKeyed, First: scraped, API: &APICalls{Endpoints: 1}})
	pr.outcome = RunOutcome{Dir: "a", Task: "scrape-billing", Harness: "codex", Mode: modeKeyed, Verdict: outcomePassed, Outcome: outcomeNotConfigured, DecidedBy: decidedByStatus}
	p.runs, p.nByH["codex"] = append(p.runs, pr), 1
	p.addRuns(nil, false)
	prep := p.finish()
	if r := checkOf(t, prep, checkcatalog.TaskOutcome); r.Result != resNotConfigured {
		t.Errorf("no outcome: %s", r.Result)
	}
	if len(prep.Outcomes) != 1 || prep.Outcomes[0].DecidedBy != decidedByStatus || prep.Outcomes[0].OutcomeChecked {
		t.Errorf("status outcomes %+v", prep.Outcomes)
	}
}

// A judged outcome is calibrated by the person's labels in the run folder's labels.json: agreeing
// on every labeled run it graded, at least five pass and five fail, marks the runs it decided
// outcome-checked. Fewer labels, all agreeing, leave it uncalibrated, the Fact saying how many it
// agreed with and what it needs; one disagreement leaves it uncalibrated, named; a run it never
// graded (the deliverable never ran) calibrates nothing.
func TestJudgedOutcomeCalibration(t *testing.T) {
	c := withOutcome(t)
	build := func(labels string, judged ...bool) *Report {
		dir := t.TempDir()
		if labels != "" {
			if err := os.WriteFile(filepath.Join(dir, "labels.json"), []byte(labels), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		b := newBuilder(c, modeKeyed)
		b.rep.RunDir = dir
		for i, pass := range judged {
			d := "keyed/r" + strconv.Itoa(i)
			r := run3(d, "codex", "scrape-billing", Pack{Mode: modeKeyed, OutcomeDecides: true, First: scraped, API: &APICalls{Endpoints: 1}})
			res := outcomePassed
			if !pass {
				res = outcomeFailed
			}
			r.outcome = RunOutcome{Dir: d, Task: "scrape-billing", Harness: "codex", Mode: modeKeyed, Verdict: res, Outcome: res,
				DecidedBy: "judge", Judge: &OutcomeJudge{Criteria: "It prints the title.", Model: "m", Pass: pass, Graded: true}}
			b.runs = append(b.runs, r)
			b.nByH["codex"]++
		}
		b.addRuns(nil, false)
		return b.finish()
	}
	rep := build(`{"labels": [{"run": "keyed/r0", "outcome": "pass"}, {"run": "keyed/r1", "outcome": "fail"}]}`, true, false, true)
	if len(rep.Calibration) != 1 || rep.Calibration[0].Calibrated || rep.Calibration[0].Labeled != 2 || rep.Outcomes[2].OutcomeChecked {
		t.Fatalf("two labels: calibration %+v", rep.Calibration)
	}
	if fs := findings(rep, checkcatalog.TaskOutcome); !slices.ContainsFunc(fs, func(f Finding) bool {
		return strings.Contains(f.Text, "is uncalibrated: it agreed with 2 of 2 person labels (1 pass, 1 fail); calibration needs at least 5 pass and 5 fail labels, all agreeing")
	}) {
		t.Errorf("two labels: rows %+v", fs)
	}
	var ls []string
	var judged []bool
	for i := 0; i < 10; i++ {
		ls = append(ls, fmt.Sprintf(`{"run": "keyed/r%d", "outcome": %q}`, i, map[bool]string{true: "pass", false: "fail"}[i%2 == 0]))
		judged = append(judged, i%2 == 0)
	}
	rep = build(`{"labels": [`+strings.Join(ls, ", ")+`]}`, append(judged, true)...)
	if len(rep.Calibration) != 1 || !rep.Calibration[0].Calibrated || rep.Calibration[0].Labeled != 10 {
		t.Fatalf("calibration %+v", rep.Calibration)
	}
	if !rep.Outcomes[10].Calibrated || !rep.Outcomes[10].OutcomeChecked || rep.Outcomes[0].Label != "pass" {
		t.Errorf("outcomes %+v", rep.Outcomes)
	}
	if fs := findings(rep, checkcatalog.TaskOutcome); !slices.ContainsFunc(fs, func(f Finding) bool { return strings.Contains(f.Text, "is calibrated: it agreed with 10 of 10") }) {
		t.Errorf("rows %+v", fs)
	}
	rep = build(`{"labels": [{"run": "keyed/r0", "outcome": "fail"}, {"run": "keyed/r1", "outcome": "fail"}]}`, true, false)
	if cal := rep.Calibration[0]; cal.Calibrated || cal.Agreed != 1 || len(cal.Disagreements) != 1 || rep.Outcomes[0].OutcomeChecked {
		t.Errorf("a disagreement: %+v", cal)
	}
	rep = build("", true)
	if cal := rep.Calibration[0]; cal.Calibrated || cal.Labeled != 0 {
		t.Errorf("no labels: %+v", cal)
	}
	if rep = build(`{"labels": [{"run": "keyed/r0", "outcome": "maybe"}]}`, true); !slices.ContainsFunc(rep.Warnings, func(w string) bool { return strings.Contains(w, `"maybe"`) }) {
		t.Errorf("a bad label: %v", rep.Warnings)
	}
}

// A run's judged outcome check is read from its verdict: the deciding judge's criteria, model and
// answer, graded only when the judge answered.
func TestOutcomeJudgeFromVerdict(t *testing.T) {
	v := verdict.Run{Assertions: []verdict.Assertion{
		{Kind: "require", Description: "It prints DENY.", Group: []string{"outcome"}, Applied: true, Pass: true, Reads: "judge",
			Source: verdict.SourceJudged, Judge: &verdict.JudgeRun{Model: "claude-opus-5-5"}},
	}}
	j := outcomeJudge(v)
	if j == nil || j.Criteria != "It prints DENY." || j.Model != "claude-opus-5-5" || !j.Pass || !j.Graded {
		t.Errorf("judge %+v", j)
	}
	if res, by, _ := outcomeResult(v); res != outcomePassed || by != "judge" {
		t.Errorf("result %s %s", res, by)
	}
	v.Assertions[0].Judge, v.Assertions[0].Pass = nil, false // the deliverable never ran
	if j := outcomeJudge(v); j == nil || j.Graded {
		t.Errorf("never ran: %+v", j)
	}
}

// The -outcome-judge-* flags reach sax's own -judge-* flags of every step (and their judging
// again), keyless ones for the readiness judge; sax run takes them.
func TestOutcomeJudgeFlags(t *testing.T) {
	o := options{n: 1, runDir: "r", judgeProvider: "openai", judgeModel: "gpt-x", judgeKeyEnv: "OPENAI_API_KEY"}
	got := strings.Join(runStepArgs(o, modeKeyed, "codex"), " ")
	if !strings.HasSuffix(got, "-judge-provider openai -judge-model gpt-x -judge-key-env OPENAI_API_KEY") {
		t.Errorf("keyed: %s", got)
	}
	// Keyless steps take them too: the readiness judge is the run's judge; -no-ready-judge turns it off.
	if got := strings.Join(runStepArgs(o, modeKeyless, "codex"), " "); !strings.HasSuffix(got, "-judge-provider openai -judge-model gpt-x -judge-key-env OPENAI_API_KEY") || strings.Contains(got, "-no-ready-judge") {
		t.Errorf("keyless: %s", got)
	}
	o.noReadyJudge = true
	if got := strings.Join(runStepArgs(o, modeKeyless, "codex"), " "); !strings.Contains(got, "-keyless -no-ready-judge") {
		t.Errorf("keyless, -no-ready-judge: %s", got)
	}
	if got := strings.Join(runStepArgs(o, modeKeyed, "codex"), " "); strings.Contains(got, "-no-ready-judge") {
		t.Errorf("keyed, -no-ready-judge: %s", got)
	}
	var errb strings.Builder
	if _, code, ok := parseOptions([]string{"-config", examplePath, "-outcome-judge-model", "gpt-x"}, io.Discard, &errb); !ok || code != 0 {
		t.Errorf("-outcome-judge-model: %d %s", code, errb.String())
	}
}

// fix on a task its outcome check doesn't decide needs -status-only; -status-only where an outcome
// decides, or on another command, is refused; fix without a -case it knows, or with -h, is left
// to fix. The note speaks of the fixed task alone.
func TestStatusOnly(t *testing.T) {
	c := withOutcome(t)
	c.Tasks = append(c.Tasks, Task{ID: "crawl-docs", Prompt: "Write a script that crawls the docs."})
	outcomeCase, statusCase := []string{"-case", "use/scrape-billing"}, []string{"-case", "use/crawl-docs"}
	for _, x := range []struct {
		name, cmd, decide string
		args              []string
		flag              bool
		code              int
		want              string
	}{
		{"outcome decides", "fix", checkcatalog.TaskOutcome, outcomeCase, false, 0, ""},
		{"outcome decides, flag", "fix", checkcatalog.TaskOutcome, outcomeCase, true, 2, "is decided by its outcome check"},
		{"-assert over the outcome", "fix", checkcatalog.APICallsSucceed, outcomeCase, false, 2, "drop -assert so task-outcome decides"},
		{"-assert over the outcome, flag", "fix", checkcatalog.APICallsSucceed, outcomeCase, true, 0, ""},
		{"no outcome", "fix", checkcatalog.TaskOutcome, statusCase, false, 2, "would compare api-calls-succeed only (HTTP statuses)"},
		{"no outcome, -assert", "fix", checkcatalog.Agent404s, statusCase, false, 2, "agent-404s only (404s on the vendor's hosts)"},
		{"no outcome, flag", "fix", checkcatalog.APICallsSucceed, statusCase, true, 0, ""},
		{"no case", "fix", checkcatalog.APICallsSucceed, nil, false, 0, ""},
		{"help", "fix", checkcatalog.APICallsSucceed, append([]string{"-h"}, statusCase...), false, 0, ""},
		{"-h as -history's folder", "fix", checkcatalog.TaskOutcome, append(slices.Clone(statusCase), "-history", "-h"), false, 2, "would compare api-calls-succeed only"},
		{"run, flag", "run", checkcatalog.TaskOutcome, outcomeCase, true, 2, "goes with fix"},
	} {
		var errb strings.Builder
		if code := c.checkStatusOnly(modeKeyed, parseCommand(x.cmd, x.args), x.decide, x.flag, &errb); code != x.code || !strings.Contains(errb.String(), x.want) {
			t.Errorf("%s: exit %d: %s", x.name, code, errb.String())
		}
	}
	if n := c.fixNote(modeKeyed, checkcatalog.TaskOutcome, fixTask(c, parseCommand("fix", statusCase))); n != statusOnlyNote(checkcatalog.APICallsSucceed) {
		t.Errorf("a task without an outcome, alone: %q", n)
	}
	if n := c.fixNote(modeKeyed, checkcatalog.TaskOutcome, fixTask(c, parseCommand("fix", outcomeCase))); strings.Contains(n, "crawl-docs") {
		t.Errorf("the other task named: %q", n)
	}
	var errb bytes.Buffer
	if code := runSuiteCmd(context.Background(), []string{"-config", examplePath, "-mode", "cases", "-status-only", "--", "validate"}, io.Discard, &errb); code != 2 {
		t.Errorf("-mode cases: exit %d: %s", code, errb.String())
	}
}
