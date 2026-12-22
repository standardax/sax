package runfiles

import (
	"reflect"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

func att(task, h, mode, state string) SummaryAttempt {
	return SummaryAttempt{Task: task, Harness: h, Mode: mode, State: state}
}

func plan(task, h, mode string, n int) PlannedAttempts {
	return PlannedAttempts{Task: task, Harness: h, Mode: mode, N: n}
}

func TestSucceededBuckets(t *testing.T) {
	pass := att("t1", "claude-code", "keyed", verdict.StatePass)
	pass.Proof = BasisVerified
	fail := att("t1", "claude-code", "keyed", verdict.StateFail)
	fail.Unreached = true
	void := att("t1", "codex", "keyed", verdict.StateVoid)
	void.VoidKind, void.Incomplete = "infra/provider", true
	guard := att("t2", "codex", "keyed", verdict.StateVoid)
	guard.VoidKind = "setup/guard"
	as := []SummaryAttempt{pass, fail, att("t2", "claude-code", "keyed", verdict.StateNotGraded), void, guard}
	s := SummarizeSucceeded(as, []PlannedAttempts{
		plan("t1", "claude-code", "keyed", 2), plan("t2", "claude-code", "keyed", 2),
		plan("t1", "codex", "keyed", 2), plan("t2", "codex", "keyed", 2),
	}, map[string]string{"codex": "Codex"})
	if s.Passed != 1 || s.Of != 8 || s.Failed != 1 || s.NotGraded != 1 || s.Void != 2 || s.NotRun != 3 {
		t.Fatalf("buckets: %+v", s)
	}
	if s.Rate == nil || *s.Rate != 1.0/8 {
		t.Errorf("rate: %v", s.Rate)
	}
	if !s.Tested || !s.Verified || s.Basis != BasisVerified {
		t.Errorf("tested %v verified %v basis %s", s.Tested, s.Verified, s.Basis)
	}
	for _, h := range append(s.ByHarness, s.ByTask...) {
		if h.Passed+h.Failed+h.NotGraded+h.Void+h.NotRun != h.Planned {
			t.Errorf("%+v doesn't add up", h)
		}
	}
	codex := s.ByHarness[1]
	if codex.Harness != "codex" || codex.Incomplete != 1 || codex.Complete != 1 || codex.VoidKinds["infra/provider"] != 1 {
		t.Errorf("codex: %+v", codex)
	}
	if s.ByHarness[0].Unreached != 1 {
		t.Errorf("unreached: %+v", s.ByHarness[0])
	}
	var kinds []string
	for _, w := range s.CoverageWarnings {
		kinds = append(kinds, w.Harness+":"+w.Kind)
		if w.Harness == "codex" && !strings.HasPrefix(w.Text, "Codex: none of 4 planned attempts") {
			t.Errorf("codex's warning: %q", w.Text)
		}
	}
	if got := strings.Join(kinds, ","); got != "claude-code:unreached,codex:no_graded_attempts" {
		t.Errorf("warnings: %s", got)
	}
}

func TestSucceededKeyless(t *testing.T) {
	s := SummarizeSucceeded([]SummaryAttempt{att("t", "h", "keyless", verdict.StateNotGraded)}, []PlannedAttempts{plan("t", "h", "keyless", 2)}, nil)
	if s.Tested || s.Rate != nil || s.Basis != BasisKeyless || s.NotTestedReason == "" {
		t.Errorf("keyless only: %+v", s)
	}
	pass := att("t", "h", "accountless", verdict.StatePass)
	pass.Proof = BasisVerified
	s = SummarizeSucceeded([]SummaryAttempt{pass, att("t", "h", "keyless", verdict.StateNotGraded)},
		[]PlannedAttempts{plan("t", "h", "keyless", 3), plan("t", "h", "accountless", 1)}, nil)
	if s.Of != 1 || s.Passed != 1 || len(s.ByHarness) != 1 {
		t.Errorf("keyless beside accountless: %+v", s)
	}
}

func TestSucceededBasisWithoutPasses(t *testing.T) {
	for _, c := range []struct {
		name  string
		as    []SummaryAttempt
		basis string
		rate  bool
	}{
		{"nothing made", nil, BasisNotRun, false},
		{"failed", []SummaryAttempt{att("t", "h", "keyed", verdict.StateFail)}, BasisNoPass, true},
		{"not graded", []SummaryAttempt{att("t", "h", "keyed", verdict.StateNotGraded)}, BasisNotGraded, false},
		{"void", []SummaryAttempt{att("t", "h", "keyed", verdict.StateVoid)}, BasisNotGraded, false},
	} {
		s := SummarizeSucceeded(c.as, []PlannedAttempts{plan("t", "h", "keyed", 2)}, nil)
		if s.Basis != c.basis || (s.Rate != nil) != c.rate || s.Verified {
			t.Errorf("%s: basis %s rate %v verified %v", c.name, s.Basis, s.Rate, s.Verified)
		}
	}
}

func TestSucceededPlanUnknown(t *testing.T) {
	s := SummarizeSucceeded([]SummaryAttempt{att("t", "h", "keyed", verdict.StateFail), att("t", "h", "keyed", verdict.StateFail)}, nil, nil)
	if s.Of != 2 || s.NotRun != 0 || len(s.CoverageWarnings) != 1 || s.CoverageWarnings[0].Kind != CoveragePlanUnknown {
		t.Errorf("%+v", s)
	}
}

func TestProof(t *testing.T) {
	held := func(reads string, judged bool) verdict.Assertion {
		a := verdict.Assertion{Description: "it worked", Applied: true, Pass: true, Proves: true, Reads: reads}
		if judged {
			a.Source, a.Judge = verdict.SourceJudged, &verdict.JudgeRun{Model: "m"}
		}
		return a
	}
	v := func(as ...verdict.Assertion) verdict.Run { return verdict.Run{SchemaVersion: 5, Assertions: as} }
	for _, c := range []struct {
		name string
		v    verdict.Run
		want string
	}{
		{"vendor state", v(held("vendor_state", false)), BasisVerified},
		{"either of a judge and a file", v(held("workspace", true)), BasisUncalibratedJudge},
		{"a judge beside the vendor's state", v(held("judge", true), held("vendor_state", false)), BasisVerified},
		{"a response", v(held("response", false)), BasisVendorResponse},
		{"a task outcome's answered read", v(held("answer", false)), BasisVendorResponse},
		{"a response beside a workspace file", v(held("workspace", false)), BasisVendorResponse},
		{"legacy status", verdict.Run{SchemaVersion: 4}, BasisHTTPStatus},
		{"a class this sax doesn't know", v(held("judge_evidence_v9", false)), BasisUnknown},
		{"an evidence judge's", v(held(ReadsJudgeEvidence, false)), BasisUncalibratedJudge},
		{"the agent's reply", v(held("reply", false)), BasisUnknown},
		{"an unknown class beside the vendor's state", v(held("from_the_future", false), held("vendor_state", false)), BasisVerified},
	} {
		if got, _ := proofOf(c.v); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	a := SummaryAttempt{Task: "t", State: verdict.StatePass}
	a.Proof, a.Judge = proofOf(v(held("judge", true)))
	as := []SummaryAttempt{a}
	CalibrateAttempts(as, []JudgeCalibration{{Task: "t", Criteria: "it worked", Model: "m", Calibrated: true}})
	if as[0].Proof != BasisVerified {
		t.Errorf("a calibrated judge: %s", as[0].Proof)
	}
	// A judge with too few labels stays a judge's proof, and the summary keeps its labels; one no
	// calibration names has none.
	a.Proof, a.Judge = proofOf(v(held("judge", true)))
	b := a
	b.Task = "u"
	as = []SummaryAttempt{a, a, b}
	CalibrateAttempts(as, []JudgeCalibration{{Task: "t", Criteria: "it worked", Model: "m", Labeled: 3, Agreed: 3, PassLabels: 2, FailLabels: 1}})
	if as[0].Proof != BasisUncalibratedJudge || len(as[0].UncalibratedJudges) != 1 || as[0].UncalibratedJudges[0].Agreed != 3 {
		t.Errorf("too few labels: %+v", as[0])
	}
	if su := SummarizeSucceeded(as, nil, nil); !reflect.DeepEqual(su.UncalibratedJudges, []JudgeLabels{
		{Task: "t", Criteria: "it worked", Model: "m", Labeled: 3, Agreed: 3, PassLabels: 2, FailLabels: 1}, {Task: "u", Criteria: "it worked", Model: "m"}}) {
		t.Errorf("the summary's judges: %+v", su.UncalibratedJudges)
	}
	// No single judge proved it: its deciding judges that aren't calibrated, by their own labels.
	c := SummaryAttempt{Task: "t", State: verdict.StatePass, Proof: BasisUncalibratedJudge, PassBasis: PassJudgeOnly,
		DecidingJudges: []OutcomeJudge{{Criteria: "it worked", Model: "m"}, {Criteria: "it printed", Model: "m"}}}
	as = []SummaryAttempt{c}
	CalibrateAttempts(as, []JudgeCalibration{{Task: "t", Criteria: "it worked", Model: "m", Labeled: 3, Agreed: 3, PassLabels: 2, FailLabels: 1}})
	if j := as[0].UncalibratedJudges; len(j) != 2 || j[0].Labeled != 3 || j[1].Criteria != "it printed" || j[1].Labeled != 0 {
		t.Errorf("two judges: %+v", j)
	}
	pass := func(p string) SummaryAttempt { a := att("t", "h", "keyed", verdict.StatePass); a.Proof = p; return a }
	s := SummarizeSucceeded([]SummaryAttempt{pass(BasisVerified), pass(BasisUncalibratedJudge)}, nil, nil)
	if s.Basis != BasisUncalibratedJudge || s.Verified || s.Proof[BasisVerified] != 1 {
		t.Errorf("weakest across: %+v", s)
	}
}

func TestSummaryAttemptOf(t *testing.T) {
	a := SummaryAttemptOf("t", "h", "keyed", &rec.Record{Incomplete: "timeout"}, &verdict.Run{State: verdict.StateVoid})
	if !a.Incomplete || a.VoidKind != "infra/record" {
		t.Errorf("legacy void: %+v", a)
	}
	a = SummaryAttemptOf("t", "h", "keyed", &rec.Record{}, &verdict.Run{State: verdict.StateVoid,
		Faults: []verdict.Fault{{Kind: "shown", Subkind: verdict.SubOffScope, Effect: verdict.FaultShown}, {Kind: "setup", Subkind: verdict.SubGuard, Effect: verdict.FaultVoid}}})
	if a.Incomplete || a.VoidKind != "setup/guard" || len(a.Shown) != 1 {
		t.Errorf("guard void: %+v", a)
	}
	a = SummaryAttemptOf("t", "h", "keyed", &rec.Record{}, &verdict.Run{State: verdict.StateFail, NoKeyedCall: "key"})
	if !a.Unreached {
		t.Errorf("rule 4: %+v", a)
	}
	if a = SummaryAttemptOf("t", "h", "keyed", &rec.Record{Incomplete: "x"}, nil); a.State != verdict.StateVoid {
		t.Errorf("no verdict, incomplete: %+v", a)
	}
	if a = SummaryAttemptOf("t", "h", "keyed", &rec.Record{}, nil); a.State != verdict.StateNotGraded {
		t.Errorf("no verdict: %+v", a)
	}
}

// The passes are counted by where their deciding checks read the agent's processes; an attempt
// takes its verdict's process basis.
func TestSucceededProcessBasis(t *testing.T) {
	inferred, observed, none := att("t", "codex", "keyed", verdict.StatePass), att("t", "codex", "keyed", verdict.StatePass), att("t", "codex", "keyed", verdict.StatePass)
	inferred.ProcessBasis, observed.ProcessBasis = verdict.BasisInferred, verdict.BasisObserved
	failed := att("t", "codex", "keyed", verdict.StateFail)
	failed.ProcessBasis = verdict.BasisInferred
	s := SummarizeSucceeded([]SummaryAttempt{inferred, observed, none, failed}, nil, nil)
	if s.ProcessBasis[verdict.BasisInferred] != 1 || s.ProcessBasis[verdict.BasisObserved] != 1 || len(s.ProcessBasis) != 2 {
		t.Errorf("process basis %v", s.ProcessBasis)
	}
	if a := SummaryAttemptOf("t", "codex", "keyed", &rec.Record{}, &verdict.Run{State: verdict.StatePass, ProcessBasis: verdict.BasisObserved}); a.ProcessBasis != verdict.BasisObserved {
		t.Errorf("attempt %+v", a)
	}
}

// An evidence judge's rubric names its criteria exactly; another protocol's or another judge's
// rubric names none.
func TestEvidenceCriteria(t *testing.T) {
	r := EvidenceProtocol + "\n\nintro " + EvidenceCriteriaOpen + "the app opened the portal" + EvidenceCriteriaClose + "In \"evidence\"..."
	if c, ok := EvidenceCriteria(r); !ok || c != "the app opened the portal" {
		t.Errorf("%q %v", c, ok)
	}
	for _, r := range []string{"sax-evidence-judge/0\n\n" + EvidenceCriteriaOpen + "x" + EvidenceCriteriaClose, "a v1 rubric"} {
		if _, ok := EvidenceCriteria(r); ok {
			t.Errorf("%q read as an evidence judge's", r)
		}
	}
}

// TestPassBasis: a pass's basis is facts alone, a fact and a deciding judge, a judge alone, or
// legacy and unknown, never a fact on a class sax can't place.
func TestPassBasis(t *testing.T) {
	held := func(reads string, judged, proves bool) verdict.Assertion {
		a := verdict.Assertion{Description: "it worked", Applied: true, Pass: true, Proves: proves, Reads: reads}
		if judged {
			a.Source, a.Judge = verdict.SourceJudged, &verdict.JudgeRun{Model: "m"}
		}
		return a
	}
	armed := func(a verdict.Assertion) verdict.Assertion { a.Branch = []string{"when the account is new"}; return a }
	basis := func(a verdict.Assertion, b string) verdict.Assertion { a.BranchBasis = b; return a }
	advisory := held("judge", true, false)
	advisory.Role = verdict.RoleAdvises
	notApplied := held("judge_evidence", true, true)
	notApplied.Applied = false
	v := func(as ...verdict.Assertion) verdict.Run { return verdict.Run{SchemaVersion: 5, Assertions: as} }
	for _, c := range []struct {
		name string
		v    verdict.Run
		want string
	}{
		{"the vendor's state", v(held("vendor_state", false, true)), PassFact},
		{"a state transition", v(held("state_transition", false, true)), PassFact},
		{"an answered read", v(held("answer", false, true)), PassFact},
		{"a fact beside an advisory judge", v(held("vendor_state", false, true), advisory), PassFact},
		{"a fact beside a judge that didn't apply", v(held("answer", false, true), notApplied), PassFact},
		{"a fact and a deciding judge of the conversation", v(held("answer", false, true), held("reply", true, false)), PassJudgeDependent},
		{"a fact and an evidence judge", v(held("response", false, true), held("judge_evidence", true, true)), PassJudgeDependent},
		{"an evidence judge alone", v(held("judge_evidence", true, true)), PassJudgeOnly},
		{"a judged file", v(held("workspace", true, true)), PassJudgeOnly},
		{"the agent's reply", v(held("reply", false, true)), PassUnknown},
		{"a class this sax doesn't know", v(held("from_the_future", false, true)), PassUnknown},
		{"no proof named", v(held("activity", false, false)), PassLegacy},
		{"a fact under a branch arm", v(armed(held("vendor_state", false, true))), PassUnknown},
		{"a fact under an arm beside one that isn't", v(armed(held("vendor_state", false, true)), held("answer", false, true)), PassUnknown},
		{"a fact beside an arm not taken", v(held("answer", false, true), func() verdict.Assertion {
			a := armed(held("vendor_state", false, true))
			a.Applied, a.Pass = false, false
			return a
		}()), PassUnknown},
		{"a fact under an arm beside a deciding judge", v(armed(held("vendor_state", false, true)), held("reply", true, false)), PassJudgeDependent},
		{"a fact beside a judge under an arm not taken", v(held("answer", false, true), func() verdict.Assertion { a := armed(held("judge_evidence", true, true)); a.Applied = false; return a }()), PassUnknown},
		{"a fact beside a class this sax doesn't know", v(held("answer", false, true), held("from_the_future", false, true)), PassUnknown},
		{"an advisory check under an arm", v(held("answer", false, true), func() verdict.Assertion {
			a := armed(held("vendor_state", false, true))
			a.Role = verdict.RoleAdvises
			return a
		}()), PassFact},
		{"before proof", verdict.Run{SchemaVersion: 4}, PassLegacy},
		// With the arm's basis recorded (O3): code-chosen arms count as unbranched, judge-chosen
		// ones make the pass the judge's, taken or not.
		{"a fact under a code arm", v(basis(armed(held("vendor_state", false, true)), verdict.BranchCode)), PassFact},
		{"a fact beside a code arm not taken", v(held("answer", false, true), func() verdict.Assertion {
			a := basis(armed(held("vendor_state", false, true)), verdict.BranchCode)
			a.Applied, a.Pass = false, false
			return a
		}()), PassFact},
		{"a fact under a judged arm", v(basis(armed(held("vendor_state", false, true)), verdict.BranchJudged)), PassJudgeDependent},
		{"a fact beside a judged arm not taken", v(held("answer", false, true), func() verdict.Assertion {
			a := basis(armed(held("vendor_state", false, false)), verdict.BranchJudged)
			a.Kind, a.Applied = "never", false
			return a
		}()), PassJudgeDependent},
		{"an evidence judge under a judged arm", v(basis(armed(held("judge_evidence", true, true)), verdict.BranchJudged)), PassJudgeOnly},
		{"a fact under a code arm beside a deciding judge", v(basis(armed(held("vendor_state", false, true)), verdict.BranchCode), held("reply", true, false)), PassJudgeDependent},
		{"an advisory check under a judged arm", v(held("answer", false, true), func() verdict.Assertion {
			a := basis(armed(held("vendor_state", false, true)), verdict.BranchJudged)
			a.Role = verdict.RoleAdvises
			return a
		}()), PassFact},
	} {
		if got, _, _ := passBasisOf(c.v); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	// A judge-dependent pass's deciding judge is calibrated by its own criteria and model.
	a := SummaryAttemptOf("t", "h", "keyed", &rec.Record{}, &verdict.Run{SchemaVersion: 5, State: verdict.StatePass,
		Assertions: []verdict.Assertion{held("answer", false, true), held("reply", true, false)}})
	as := []SummaryAttempt{a}
	CalibrateAttempts(as, []JudgeCalibration{{Task: "t", Criteria: "it worked", Model: "m", Calibrated: true}})
	if as[0].PassBasis != PassJudgeDependent || !as[0].JudgeCalibrated || as[0].Proof != BasisVendorResponse {
		t.Errorf("calibrated judge-dependent: %+v", as[0])
	}
	same := SummaryAttemptOf("t", "h", "keyed", &rec.Record{}, &verdict.Run{SchemaVersion: 5, State: verdict.StatePass, JudgeSameModel: true,
		Assertions: []verdict.Assertion{held("judge_evidence", true, true)}})
	// The same-model mark is the evidence judge's: an outcome judge's pass doesn't carry it.
	if other := SummaryAttemptOf("t", "h", "keyed", &rec.Record{}, &verdict.Run{SchemaVersion: 5, State: verdict.StatePass, JudgeSameModel: true,
		Assertions: []verdict.Assertion{held("judge", true, true)}}); other.JudgeSameModel {
		t.Errorf("an outcome judge's pass marked same-model")
	}
	// Two deciding judges, one calibrated: not calibrated.
	two := SummaryAttemptOf("t", "h", "keyed", &rec.Record{}, &verdict.Run{SchemaVersion: 5, State: verdict.StatePass,
		Assertions: []verdict.Assertion{held("answer", false, true), held("reply", true, false), func() verdict.Assertion {
			a := held("judge_evidence", true, true)
			a.Description = "another rubric"
			return a
		}()}})
	twos := []SummaryAttempt{two}
	CalibrateAttempts(twos, []JudgeCalibration{{Task: "t", Criteria: "it worked", Model: "m", Calibrated: true}})
	if twos[0].JudgeCalibrated {
		t.Errorf("one of two judges calibrated: %+v", twos[0])
	}
	pass := func(b string) SummaryAttempt {
		a := att("t", "h", "keyed", verdict.StatePass)
		a.PassBasis = b
		return a
	}
	s := SummarizeSucceeded([]SummaryAttempt{pass(PassFact), pass(PassFact), same, pass(""), att("t", "h", "keyed", verdict.StateFail)}, nil, nil)
	if s.PassBasis[PassFact] != 2 || s.PassBasis[PassJudgeOnly] != 1 || s.PassBasis[PassLegacy] != 1 || s.JudgeOnlySameModel != 1 {
		t.Errorf("counts: %+v", s)
	}
	e := ExperienceOf(s)
	if e.Graded != 5 || e.Passed != 4 || *e.FactPassRate != 0.4 || *e.PassRate != 0.8 || *e.FailRate != 0.2 || e.PassedByBasis[PassJudgeDependent] != 0 ||
		e.PassedByBasis[PassLegacy] != 1 || len(e.PassedByBasis) != 4 {
		t.Errorf("experience: %+v", e)
	}
	if e := ExperienceOf(SummarizeSucceeded(nil, nil, nil)); e.Tested || e.PassRate != nil || len(e.PassedByBasis) != 3 {
		t.Errorf("untested: %+v", e)
	}
	// An untested Experience carries no counts: a keyless-only run's are Discovery's.
	ko := SummarizeSucceeded([]SummaryAttempt{att("t", "h", "keyless", verdict.StateFail)}, []PlannedAttempts{{Task: "t", Harness: "h", Mode: "keyless", N: 2}}, nil)
	if e := ExperienceOf(ko); e.Tested || e.Planned != 0 || e.Failed != 0 || e.Attempted != 0 || e.NotRun != 0 {
		t.Errorf("keyless only: %+v", e)
	}
	// A fact under an arm a judge chose proves as the judge did; under a code arm, as itself.
	if p, _ := proofOf(v(basis(armed(held("vendor_state", false, true)), verdict.BranchJudged))); p != BasisUncalibratedJudge {
		t.Errorf("fact under a judged arm: %s", p)
	}
	if p, _ := proofOf(v(basis(armed(held("vendor_state", false, true)), verdict.BranchCode))); p != BasisVerified {
		t.Errorf("fact under a code arm: %s", p)
	}
	if _, _, evidenceOnly := passBasisOf(v(basis(armed(held("judge_evidence", true, true)), verdict.BranchJudged))); evidenceOnly {
		t.Errorf("an evidence judge under a judged arm counted as the evidence judge alone")
	}
	// A state transition proves a pass as the vendor's state does.
	if p, _ := proofOf(v(held("state_transition", false, true))); p != BasisVerified {
		t.Errorf("transition: %s", p)
	}
	// Two outcome judges with different criteria: each keyed by its own, so one calibration
	// never vouches for both.
	o1, o2 := held("judge", true, true), held("judge", true, true)
	o1.Group, o2.Group, o2.Description = []string{OutcomeGroup}, []string{OutcomeGroup}, "another outcome rubric"
	if _, js, _ := passBasisOf(v(o1, o2)); len(js) != 2 || js[0].Criteria == js[1].Criteria {
		t.Errorf("two outcome judges: %+v", js)
	}
	// Proof's calibration is the proving judge's own: a calibrated outcome judge beside an
	// evidence judge that proved never vouches for it.
	ev := held("judge_evidence", true, true)
	ev.Description = "the evidence rubric"
	out := held("judge", true, false)
	out.Group, out.Description = []string{OutcomeGroup}, "the outcome rubric"
	if j := judgeOf(v(ev, out)); j == nil || j.Criteria != "the evidence rubric" {
		t.Errorf("proving judge: %+v", j)
	}
}

// A run past its request cap that an agent limit then stopped is decided (a fail), not incomplete,
// as results.Run.Incomplete reads it.
func TestSummaryAttemptRequestCapDecides(t *testing.T) {
	r := &rec.Record{Stopped: verdict.StoppedTimeout, Incomplete: "timeout: the run passed the case's limit", Unobserved: true}
	v := &verdict.Run{RequestCap: "4 refused at 200"}
	verdict.Settle(v, Facts(r))
	a := SummaryAttemptOf("use/x", "codex", "keyed", r, v)
	if a.Incomplete || a.State != verdict.StateFail {
		t.Errorf("incomplete %v, state %s", a.Incomplete, a.State)
	}
}
