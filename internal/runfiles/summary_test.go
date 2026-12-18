package runfiles

import (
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
