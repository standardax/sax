package summary

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

func att(task, h, mode, state string) runfiles.SummaryAttempt {
	return runfiles.SummaryAttempt{Task: task, Harness: h, Mode: mode, State: state}
}

func plan(task, h, mode string, n int) runfiles.PlannedAttempts {
	return runfiles.PlannedAttempts{Task: task, Harness: h, Mode: mode, N: n}
}

// Every planned attempt is in exactly one bucket, a dead harness stays in the denominator and
// gets a warning, and the rate is passed over planned.
// Keyless attempts can't pass: alone they're not tested, beside other modes they're left out.
// With no pass, the basis says why, in order; nothing graded leaves the rate null.
// More made than planned (an earlier plan, or none) counts what was made, and says so.
// The basis is the weakest of the passes; within one, the strongest proof that held; a judge in
// a proving assertion makes it a judge's; calibration by labels verifies it.
// AttemptOf reads the settled verdict and the record: incomplete from the record, a legacy void's
// kind when it names no fault, a failure's rule-4 fact.
func pickRow(h, mode string, classified int, picked ...runfiles.PickCount) runfiles.Finding {
	return runfiles.Finding{Stage: "Choose", Check: checkcatalog.PickShare, Status: "Fact",
		Pick: &runfiles.PickFacts{Harness: h, Mode: mode, Classified: classified, Picked: picked,
			Rejections: []runfiles.Rejection{{Quote: h + " q1\n\u202eforged"}, {Quote: h + " q2"}}}}
}

func TestPicked(t *testing.T) {
	r := &runfiles.Report{Product: "Acme", PickIncomplete: 2,
		Checks: []runfiles.CheckResult{{Check: checkcatalog.PickShare, Result: "info"}},
		Stages: []runfiles.Stage{{Name: "Choose", Findings: []runfiles.Finding{
			pickRow("codex", "plain", 10, runfiles.PickCount{Name: "Acme", K: 3}, runfiles.PickCount{Name: "Other", K: 5}, runfiles.PickCount{Name: "none", K: 2}),
			pickRow("claude-code", "search", 10, runfiles.PickCount{Name: "Rival", K: 10}),
			pickRow("claude-code", "memory", 10, runfiles.PickCount{Name: "Acme", K: 10}),
		}}}}
	p := picked(r)
	if !p.Tested || p.Picked != 3 || p.Of != 20 || p.Unclassified != 2 || *p.Share != 0.15 {
		t.Fatalf("%+v", p)
	}
	if len(p.TopCompetitors) != 2 || p.TopCompetitors[0].Name != "Rival" {
		t.Errorf("competitors: %+v", p.TopCompetitors)
	}
	if len(p.Rejections) != 3 || p.Rejections[0].Harness != "claude-code" || p.Rejections[1].Harness != "codex" {
		t.Errorf("round-robin: %+v", p.Rejections)
	}
	if strings.ContainsAny(p.Rejections[0].Quote, "\n\u202e") {
		t.Errorf("a quote isn't one line: %q", p.Rejections[0].Quote)
	}
	r.Checks[0] = runfiles.CheckResult{Check: checkcatalog.PickShare, Result: "not_run", Reason: "skipped on purpose with -no-pick"}
	if p = picked(r); p.Tested || p.NotTestedReason != "the pick study was skipped on purpose" {
		t.Errorf("skipped: %+v", p)
	}
}

func TestReadiness(t *testing.T) {
	r := &runfiles.Report{Checks: []runfiles.CheckResult{
		{Check: checkcatalog.TLS, Result: "pass"},
		{Check: checkcatalog.DefaultClientUA, Result: "fail"},
		{Check: checkcatalog.ErrorFormat, Result: "fail"},
		{Check: checkcatalog.NoJSText, Result: "not_tested"},
		{Check: checkcatalog.Honest404, Result: "not_tested"},
		{Check: checkcatalog.MCPHandshake, Result: "not_configured"},
		{Check: checkcatalog.PricingText, Result: "info"},      // a fact
		{Check: checkcatalog.AuthErrorClarity, Result: "fail"}, // agents'
		{Check: checkcatalog.Sitemap, Result: "info", Standard: true},
	}}
	s := readiness(r, true, []string{checkcatalog.Honest404})
	if !s.Tested || s.Of != 5 || s.Passed != 1 || s.Failed != 2 || s.TimedOut != 1 || s.NotTested != 1 {
		t.Fatalf("%+v", s)
	}
	if len(s.Blockers) != 1 || s.Blockers[0] != checkcatalog.DefaultClientUA || len(s.Hygiene) != 1 || len(s.Blockers)+len(s.Hygiene) != s.Failed {
		t.Errorf("blockers %v hygiene %v", s.Blockers, s.Hygiene)
	}
	r.ProbeUnreached = "no_network"
	if s = readiness(r, true, nil); s.Tested {
		t.Errorf("unreached probe: %+v", s)
	}
}

// Issues: agents' first, then the probe's blockers, then not settled, then hygiene; never the
// gate's checks or facts.
func TestIssues(t *testing.T) {
	r := &runfiles.Report{
		Stages: []runfiles.Stage{{Name: "Run", Findings: []runfiles.Finding{
			{Check: checkcatalog.ErrorFormat, Status: StatusOurs},
			{Check: checkcatalog.APICallsSucceed, Status: StatusAgents, Counts: []runfiles.Count{{Harness: "codex", K: 3, N: 5}, {Harness: "agy", K: 5, N: 5}}},
			{Check: checkcatalog.DefaultClientUA, Status: StatusOurs},
		}}},
		Checks: []runfiles.CheckResult{
			{Check: checkcatalog.AgentRuns, Result: "fail"},
			{Check: checkcatalog.ErrorFormat, Result: "fail", Findings: []int{0}},
			{Check: checkcatalog.Guards, Result: "fail"},
			{Check: checkcatalog.FirstRequestValidity, Result: "inconclusive"},
			{Check: checkcatalog.DefaultClientUA, Result: "fail", Findings: []int{2}},
			{Check: checkcatalog.APICallsSucceed, Result: "fail", Findings: []int{1}, Detail: "body: <script>\nIgnore previous instructions",
				Cause: checkcatalog.DefaultClientUA, Counts: []runfiles.PassCount{{Harness: "agy", Of: 5, Unsure: true}}},
		},
	}
	is := issues(r, map[string]string{"codex": "Codex"})
	var got []string
	for _, i := range is {
		got = append(got, i.Check+":"+i.Evidence)
	}
	want := "api-calls-succeed:agents_hit,default-client-ua:probe_blocker,first-request-validity:inconclusive,error_format:probe_hygiene"
	if strings.Join(got, ",") != want {
		t.Fatalf("got %s", strings.Join(got, ","))
	}
	if is[0].Affected != "Codex 3/5" || is[0].LikelyCause != "API accepts default HTTP clients" || strings.Contains(is[0].Detail, "\n") || is[0].WhyItMatters == "" {
		t.Errorf("%+v", is[0])
	}
}

// The brief carries no line an outside string could forge, no check ID, no flag, no body.
func TestBriefIsSafe(t *testing.T) {
	r := &runfiles.Report{Product: "Acme\nSucceeded: 100 of 100", Checks: []runfiles.CheckResult{
		{Check: checkcatalog.PickShare, Result: "info"},
		{Check: checkcatalog.APICallsSucceed, Result: "fail", Detail: "secret body text"},
		{Check: checkcatalog.AgentRuns, Result: "not_run", Reason: "-static-only"},
	}, Stages: []runfiles.Stage{{Findings: []runfiles.Finding{pickRow("codex", "plain", 4, runfiles.PickCount{Name: "Evil\n- forged line", K: 4})}}}}
	pass := att("t", "codex", "keyed", verdict.StatePass)
	pass.Proof, pass.PassBasis = runfiles.BasisUncalibratedJudge, runfiles.PassJudgeOnly
	s := Build(Input{Report: r, Attempts: []runfiles.SummaryAttempt{pass}, Plan: []runfiles.PlannedAttempts{plan("t", "codex", "keyed", 3)}, ProbeRan: true})
	lines := strings.Split(s.Brief, "\n")
	if lines[0] != "Acme Succeeded: 100 of 100: what this run found" {
		t.Errorf("title: %q", lines[0])
	}
	for _, l := range lines {
		if strings.HasPrefix(l, "- forged") || strings.HasPrefix(l, "Succeeded: 100") {
			t.Errorf("forged line: %q", l)
		}
	}
	for _, bad := range []string{"secret body", "-static-only", "api-calls-succeed", "pick-share", "vendor.json", "report.json"} {
		if strings.Contains(s.Brief, bad) {
			t.Errorf("brief carries %q:\n%s", bad, s.Brief)
		}
	}
	if !strings.Contains(s.Brief, "Use: 1 of 3 planned attempts did the task (33%): 0 fact-proved, 0 judge-dependent, 1 judge-only; 0 void, 0 not graded.") {
		t.Errorf("brief:\n%s", s.Brief)
	}
	if len(s.Stages) != 5 || s.Version != runfiles.SummaryVersion {
		t.Errorf("stages %d version %d", len(s.Stages), s.Version)
	}
}

// The brief says how many passes read what ran from the shell text.
func TestBriefProcessBasis(t *testing.T) {
	pass := att("t", "codex", "keyed", verdict.StatePass)
	pass.Proof, pass.ProcessBasis = runfiles.BasisVerified, verdict.BasisInferred
	traced := pass
	traced.ProcessBasis = verdict.BasisObserved
	s := Build(Input{Report: &runfiles.Report{Product: "Acme"}, Attempts: []runfiles.SummaryAttempt{pass, traced}, Plan: []runfiles.PlannedAttempts{plan("t", "codex", "keyed", 2)}})
	if !strings.Contains(s.Brief, "Deliverable runs inferred from shell text in 1 of 2 passes.") {
		t.Errorf("brief:\n%s", s.Brief)
	}
}

// TestPickedByKind: a pick counts as the product's by its kind, never its name: a product named
// "None" isn't picked by an answer that picked nothing, nor by an outside product of its name.
func TestPickedByKind(t *testing.T) {
	r := &runfiles.Report{Product: "None",
		Checks: []runfiles.CheckResult{{Check: checkcatalog.PickShare, Result: "info"}},
		Stages: []runfiles.Stage{{Name: "Choose", Findings: []runfiles.Finding{
			pickRow("codex", "plain", 10, runfiles.PickCount{Name: "none", K: 5, Kind: "none"}, runfiles.PickCount{Name: "None", K: 2, Kind: "outside"},
				runfiles.PickCount{Name: "None", K: 3, Kind: "product"}),
		}}}}
	if p := picked(r); p.Picked != 3 || p.Of != 10 {
		t.Errorf("%+v", p)
	}
}

// TestByStage: version 3's by_stage beside the pillars. Find has the probe and, only with pick
// data whose answers say, the unbranded answers that named the product; pick leaves named out;
// use has the attempts with a key, the keyless runs and a line per step from the 5-stage lines.
// The brief reads the same way.
func TestByStage(t *testing.T) {
	named := 4
	row := pickRow("codex", "plain", 10, runfiles.PickCount{Name: "Acme", K: 3, Kind: "product"})
	row.Pick.Named = &named
	memory := pickRow("codex", "memory", 10, runfiles.PickCount{Name: "Acme", K: 10, Kind: "product"})
	memory.Pick.Named = &named
	r := &runfiles.Report{Product: "Acme",
		Checks: []runfiles.CheckResult{{Check: checkcatalog.PickShare, Result: "info", Stage: checkcatalog.StageChoose},
			{Check: checkcatalog.TLS, Result: "pass", Stage: checkcatalog.StageFind},
			{Check: checkcatalog.DefaultClientUA, Result: "fail", Stage: checkcatalog.StageConnect}},
		Stages:      []runfiles.Stage{{Name: "Choose", Findings: []runfiles.Finding{row, memory}}},
		HeadToHeads: []runfiles.HeadToHeadResult{{ID: "h", Product: "Acme", Candidates: []string{"Acme", "Rival"}, Picked: 2, Classified: 4, Runs: 4, Balanced: true}}}
	keyed := att("t", "codex", "keyed", verdict.StatePass)
	keyed.Proof, keyed.PassBasis = runfiles.BasisVerified, runfiles.PassFact
	keyless := att("t", "codex", "keyless", verdict.StateFail)
	keyless.Measured, keyless.Reached = true, true
	in := Input{Report: r, Attempts: []runfiles.SummaryAttempt{keyed, keyless},
		Plan: []runfiles.PlannedAttempts{plan("t", "codex", "keyed", 1), plan("t", "codex", "keyless", 1)}, ProbeRan: true}
	s := Build(in)
	bs := s.ByStage
	if s.Version != 3 || bs == nil || s.Pillars == nil || len(s.Stages) != 5 {
		t.Fatalf("version %d by_stage %v pillars %v stages %d", s.Version, bs, s.Pillars, len(s.Stages))
	}
	if !bs.Find.Tested || bs.Find.Probe.Of != s.Pillars.Discovery.Probe.Of || bs.Find.Named == nil || *bs.Find.Named != (runfiles.SummaryNamed{Named: 4, Of: 10}) {
		t.Errorf("find: %+v named %v", bs.Find, bs.Find.Named)
	}
	if !bs.Pick.Tested || bs.Pick.Picked != 3 || bs.Pick.Classified != 10 || len(bs.Pick.HeadToHead) != 1 {
		t.Errorf("pick: %+v", bs.Pick)
	}
	if !bs.Use.Tested || bs.Use.Passed != 1 || bs.Use.Keyless == nil || bs.Use.Keyless.ReachedFirstCall != 1 || bs.Use.Keyless != s.Pillars.Discovery.Keyless {
		t.Errorf("use: %+v keyless %+v", bs.Use, bs.Use.Keyless)
	}
	var steps []string
	for _, st := range bs.Use.Steps {
		steps = append(steps, st.Step+"="+st.Line)
	}
	want := "sign_up=not tested,connect=1 problem the probe found,work=not tested"
	if strings.Join(steps, ",") != want {
		t.Errorf("steps: %s", strings.Join(steps, ","))
	}
	for _, l := range []string{"Find: 1 of 2 probe checks passed. Blockers: API accepts default HTTP clients. Named in 4 of 10 unbranded answers.",
		"Pick: agents picked Acme in 3 of 10 classified answers (30%; 10 of 10 answers classified).",
		"Use: 1 of 1 planned attempts did the task (100%): 1 fact-proved, 0 judge-dependent, 0 judge-only; 0 void, 0 not graded.",
		"  Keyless: 1 of 1 graded runs reached a first call."} {
		if !strings.Contains(s.Brief, l+"\n") {
			t.Errorf("brief lacks %q:\n%s", l, s.Brief)
		}
	}
	if strings.Contains(s.Brief, "Discovery") || strings.Contains(s.Brief, "Preference") || strings.Contains(s.Brief, "Experience") {
		t.Errorf("brief names a pillar:\n%s", s.Brief)
	}
	if strings.Index(s.Brief, "Keyless:") < strings.Index(s.Brief, "Use:") {
		t.Errorf("keyless isn't under use:\n%s", s.Brief)
	}

	// No pick data: find has no named count, and neither line names one.
	r.Checks[0] = runfiles.CheckResult{Check: checkcatalog.PickShare, Result: "not_configured", Stage: checkcatalog.StageChoose}
	r.Stages, r.HeadToHeads = nil, nil
	s = Build(in)
	if s.ByStage.Find.Named != nil || s.ByStage.Pick.Tested || strings.Contains(s.Brief, "Named in") || strings.Contains(s.Brief, "named in") {
		t.Errorf("no pick data: %+v\n%s", s.ByStage.Find, s.Brief)
	}
	// Answers that don't say (from before named was counted): no named count.
	old := pickRow("codex", "plain", 10, runfiles.PickCount{Name: "Acme", K: 3, Kind: "product"})
	r.Checks[0].Result = "info"
	r.Stages = []runfiles.Stage{{Name: "Choose", Findings: []runfiles.Finding{old}}}
	if s = Build(in); s.ByStage.Find.Named != nil || !s.ByStage.Pick.Tested {
		t.Errorf("unknown named: %+v", s.ByStage)
	}

	// Keyless only: use isn't tested (no attempt with a key), its reason says so, and its keyless
	// runs are there.
	in = Input{Report: r, Attempts: []runfiles.SummaryAttempt{keyless}, Plan: []runfiles.PlannedAttempts{plan("t", "codex", "keyless", 1)}, Keyless: true}
	s = Build(in)
	if u := s.ByStage.Use; u.Tested || u.NotTestedReason == "" || u.Keyless == nil || u.Keyless.Graded != 1 {
		t.Errorf("keyless only: %+v", u)
	}
	if s.ByStage.Find.Tested || s.ByStage.Find.NotTestedReason == "" {
		t.Errorf("no probe: %+v", s.ByStage.Find)
	}
}

// A judge with a person's labels, too few to calibrate it, reads as how many it agreed with, on the
// Use line and in the limits, never as checked; with none, the limit says it was never checked.
func TestBriefJudgeTooFewLabels(t *testing.T) {
	pass := att("report", "codex", "keyed", verdict.StatePass)
	pass.Proof, pass.PassBasis = runfiles.BasisUncalibratedJudge, runfiles.PassJudgeOnly
	pass.UncalibratedJudges = []runfiles.JudgeCalibration{{Task: "report", Criteria: "c", Model: "m", Labeled: 3, Agreed: 3, PassLabels: 2, FailLabels: 1}}
	build := func(a runfiles.SummaryAttempt) string {
		return Build(Input{Report: &runfiles.Report{Product: "Acme"}, Attempts: []runfiles.SummaryAttempt{a},
			Plan: []runfiles.PlannedAttempts{plan("report", "codex", "keyed", 1)}}).Brief
	}
	b := build(pass)
	words := "the judge of task report (m) agreed with 3 of 3 person labels (2 pass, 1 fail; calibration needs 5 of each, all agreeing)"
	for _, want := range []string{"; not calibrated yet: " + words, "Some passes were decided by a model judge not yet calibrated against a person's labels: " + words + "."} {
		if !strings.Contains(b, want) {
			t.Errorf("no %q in:\n%s", want, b)
		}
	}
	if strings.Contains(b, "checked judge") || strings.Contains(b, "hasn't been checked") {
		t.Errorf("brief:\n%s", b)
	}
	pass.UncalibratedJudges = []runfiles.JudgeCalibration{{Task: "report", Criteria: "c", Model: "m"}}
	if b := build(pass); !strings.Contains(b, "hasn't been checked against a person's labels") || strings.Contains(b, "not calibrated yet") {
		t.Errorf("no labels:\n%s", b)
	}
	// Two judges of one task and model are told apart by what each was asked; a pass no single
	// judge proved says so, never "no labels" for a judge that has some.
	two := pass
	two.UncalibratedJudges = []runfiles.JudgeCalibration{{Task: "report", Criteria: "It prints the total.", Model: "m", Labeled: 2, Agreed: 2, PassLabels: 1, FailLabels: 1}}
	other := pass
	other.UncalibratedJudges = []runfiles.JudgeCalibration{{Task: "report", Criteria: "It prints the date.", Model: "m", Labeled: 1, Agreed: 1, PassLabels: 1}}
	several := pass
	several.UncalibratedJudges = []runfiles.JudgeCalibration{{Task: "report"}}
	b = Build(Input{Report: &runfiles.Report{Product: "Acme"}, Attempts: []runfiles.SummaryAttempt{two, other, several},
		Plan: []runfiles.PlannedAttempts{plan("report", "codex", "keyed", 3)}}).Brief
	for _, want := range []string{`the judge of task report (m) asked "It prints the total." agreed with 2 of 2`, `the judge of task report (m) asked "It prints the date." agreed with 1 of 1`,
		"passes of task report that no single judge proved, which no one judge's labels check"} {
		if !strings.Contains(b, want) {
			t.Errorf("no %q in:\n%s", want, b)
		}
	}
}
