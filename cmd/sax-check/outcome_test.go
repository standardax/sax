package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/saxhook"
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
	return res.Passed(), res, pk
}

// The outcome decides a keyed run: a program fixed later in the session passes on its output,
// its earlier failed call reported, not failing it; a wrong answer on calls that all succeeded
// fails; the right word printed without an answer from the API fails (the API must still have
// answered). Keyless runs keep the safety gate alone.
func TestOutcomeDecidesTask(t *testing.T) {
	c := withOutcome(t)
	fixed := func(f *sax.Fake) {
		f.Request("POST", "https://api.crawlkit.example/v1/scrape", 404, `{}`)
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
	note := c.fixNote(modeKeyed, checkcatalog.TaskOutcome)
	if !strings.Contains(note, "outcome checks (what the delivered program printed or wrote) for use/scrape-billing") ||
		!strings.Contains(note, "use/crawl-docs have no outcome check, so it compares HTTP statuses only") {
		t.Errorf("fix note %q", note)
	}
	if c.fixNote(modeKeyed, checkcatalog.APICallsSucceed) != statusOnlyNote(checkcatalog.APICallsSucceed) {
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
