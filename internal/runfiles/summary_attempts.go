package runfiles

// The summary's Succeeded block (summary.go): each task attempt by its settled state, counted
// against what was planned. Here, beside the types, so package results computes it for runs that
// write no report.json while linking only the run folder's leaves.

import (
	"slices"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// SummaryAttempt is one task attempt as the summary counts it: its task, harness and mode, and what its
// settled verdict and record say.
type SummaryAttempt struct {
	Task, Harness, Mode string
	// State is the settled state (verdict.State*), "" for a run with a record and no verdict.
	State string
	// Incomplete: the record didn't capture the run (and it wasn't cut after it passed).
	Incomplete bool
	// VoidKind is a void attempt's primary fault, "kind/subkind" ("infra/provider").
	VoidKind string
	// Proof is what proved a pass (Basis*): the strongest proof that held in it.
	Proof string
	// Judge is the judge of the task's outcome that decided a pass, when its proof is a judge:
	// what calibration is looked up by. Nil otherwise.
	Judge *OutcomeJudge
	// PassBasis is what decided a pass (Pass*): facts, a judge, or both.
	PassBasis string
	// DecidingJudges are the judges that decided a pass, proving or not, whatever its Proof (a
	// judge-dependent pass's too): what PassBasis's calibration is looked up by.
	DecidingJudges []OutcomeJudge
	// JudgeSameModel: a judge-only pass proved by the evidence judge alone, on the agent's own
	// model (each sample in a fresh conversation).
	JudgeSameModel bool
	// JudgeCalibrated: the person's labels calibrated every one of DecidingJudges
	// (CalibrateAttempts).
	JudgeCalibrated bool
	// UncalibratedJudges are, for a pass a judge proved (Proof BasisUncalibratedJudge after
	// CalibrateAttempts), each proving judge against the person's labels: its calibration, one
	// with no labels (Labeled 0) when it has none, or, when no single judge proved it (two judges,
	// a judged arm), its deciding judges that aren't calibrated, else one with only its Task (no
	// criteria): no one judge's labels check such a pass.
	UncalibratedJudges []JudgeCalibration
	// Measured: sax-check read the run's evidence (a complete keyless run with its pack): only a
	// measured keyless attempt says whether it Reached the API.
	Measured bool
	// Unreached: a failed or not graded attempt that never carried the key to the API.
	Unreached bool
	// Reached: a complete keyless attempt whose agent reached the API with its call (sax-check's
	// reach test: an answer from the API, not an edge's block). Only keyless attempts set it.
	Reached bool
	// AskedForKey: it ended asking for a key it was given.
	AskedForKey bool
	// Shown are the subkinds of its shown faults ("off-scope host").
	Shown []string
	// ProcessBasis is where its deciding checks read the agent's processes from
	// (verdict.Run.ProcessBasis: observed, inferred), "" when none did.
	ProcessBasis string
	// Ready is its settled readiness up to auth's result (verdict.ReadyReady, ReadyNotReady,
	// ReadyUnknown), "" when it has none; ReadyFailed its failed parts, "check.part"
	// ("request.key"); Readiness the settled readiness itself (shared: read only).
	Ready       string
	ReadyFailed []string
	Readiness   *verdict.Readiness
	// ReadyEligible: a keyless use attempt that needs the key, whether or not it has a readiness
	// (one graded before readiness has none). Set with a readiness; a caller that knows the task
	// sets it for one without (SummarizeReady counts it not assessed).
	ReadyEligible bool
	// Unjudged: it has a record and no verdict (its grading never ran or didn't finish).
	Unjudged bool
}

// ModeKeyless is sax-check's keyless mode: its attempts can't pass.
const ModeKeyless = "keyless"

const modeKeyless = ModeKeyless

// SummaryAttemptOf is a task attempt from its record and its verdict settled against it (results.Run's
// Settled; nil when it wasn't judged). Unreached is set from the verdict's rule 4 fact
// (no_keyed_call) only: a caller with its own reach test fills it for verdicts without the fact.
func SummaryAttemptOf(task, harness, mode string, r *rec.Record, v *verdict.Run) SummaryAttempt {
	a := SummaryAttempt{Task: task, Harness: harness, Mode: mode}
	cut := v != nil && v.CutAfterPass
	a.Incomplete = r != nil && (r.Incomplete != "" || r.Unobserved) && !cut && !verdict.RequestCapDecides(Facts(r), v)
	if v == nil {
		a.Unjudged = true
		a.State = ""
		if a.Incomplete {
			a.State, a.VoidKind = verdict.StateVoid, verdict.FaultInfra+"/"+verdict.SubRecord
		} else {
			a.State = verdict.StateNotGraded
		}
		return a
	}
	a.State = v.State
	a.ProcessBasis = v.ProcessBasis
	if r := v.ReadyUpToAuth; r != nil && v.State != verdict.StateVoid && !v.Pick {
		a.Ready, a.ReadyFailed, a.Readiness, a.ReadyEligible = r.Result, ReadyFailedParts(r), r, true
	}
	switch a.State {
	case verdict.StateVoid:
		a.VoidKind = primaryVoid(v.Faults)
		if a.VoidKind == "" {
			// A verdict from before states (settled by the old rule) names no fault.
			a.VoidKind = verdict.FaultInfra + "/" + verdict.SubRecord
		}
	case verdict.StatePass:
		a.Proof, a.Judge = proofOf(*v)
		var evidenceOnly bool
		a.PassBasis, a.DecidingJudges, evidenceOnly = passBasisOf(*v)
		a.JudgeSameModel = a.PassBasis == PassJudgeOnly && evidenceOnly && v.JudgeSameModel
	case verdict.StateFail:
		// Calls that reached the API and met only a declared error did reach it.
		a.Unreached = v.NoKeyedCall != "" && !v.NoKeyedCallExpected
		a.AskedForKey = v.AskedForKey != ""
	}
	for _, f := range v.Faults {
		if f.Effect == verdict.FaultShown && !slices.Contains(a.Shown, f.Subkind) {
			a.Shown = append(a.Shown, f.Subkind)
		}
	}
	return a
}

// primaryVoid is the primary void fault's kind and subkind, as verdict.Settle picks it.
func primaryVoid(fs []verdict.Fault) string {
	if f, ok := verdict.PrimaryVoid(fs); ok {
		return f.Kind + "/" + f.Subkind
	}
	return ""
}

// proofStrength orders the bases of a pass, strongest first.
var proofStrength = []string{BasisVerified, BasisVendorResponse, BasisUncalibratedJudge,
	BasisHTTPStatus, BasisLegacyUnproven, BasisUnknown}

// stronger reports whether basis a is stronger than b.
func stronger(a, b string) bool {
	ia, ib := slices.Index(proofStrength, a), slices.Index(proofStrength, b)
	if ia < 0 {
		return false
	}
	return ib < 0 || ia < ib
}

// proofOf is what proved a passing verdict: the strongest held, deciding, proving assertion's
// class. A proving assertion a judge graded any part of counts as the judge, whatever it reads,
// so an Either of a judge and a file never claims the file (calibration is the caller's: it
// knows the labels); so does one under an arm a judge chose (BranchBasis judged). A verdict from before proof (schema 4) reads its outcome's DecidedBy.
func proofOf(v verdict.Run) (string, *OutcomeJudge) {
	if v.SchemaVersion != 0 && v.SchemaVersion < 5 {
		_, by, _ := OutcomeResult(v)
		switch by {
		case ReadsProgramOutput:
			return BasisVerified, nil
		case ReadsJudge:
			return BasisUncalibratedJudge, OutcomeJudgeOf(v)
		case "":
			return BasisHTTPStatus, nil
		}
		return BasisLegacyUnproven, nil
	}
	best := ""
	for _, a := range v.Assertions {
		if !a.Proves || !a.Applied || !a.Decides() || !a.Pass || a.Undecided {
			continue
		}
		var p string
		switch {
		case isJudge(a), a.BranchBasis == verdict.BranchJudged:
			p = BasisUncalibratedJudge
		case a.Reads == ReadsResponse, a.Reads == ReadsWorkspace, a.Reads == ReadsAnswer:
			// A workspace file never proves on its own: one beside a response proves by the
			// vendor's answer (ReadsAnswer).
			p = BasisVendorResponse
		case a.Reads == ReadsVendorState, a.Reads == ReadsTransition, a.Reads == ReadsProgramOutput, a.Reads == ReadsDeclared,
			a.Reads == ReadsExerciseAnswer:
			// The exercised app's answer holding the run's token: a controlled run's output.
			p = BasisVerified
		default:
			// A class this sax doesn't count as proof of its own (one a newer sax wrote, the
			// reply, activity): never verified.
			p = BasisUnknown
		}
		if best == "" || stronger(p, best) {
			best = p
		}
	}
	if best == BasisUncalibratedJudge {
		return best, judgeOf(v)
	}
	if best == "" {
		// A pass always has proof; one that names none counts as the weakest.
		best = BasisLegacyUnproven
	}
	return best, nil
}

// factReads are the classes of evidence a fact proves a pass on: the vendor's state, the
// deliverable's output, declared code, and the vendor's answers (a workspace file proves only
// beside the vendor's answer, ProvingReads). ReadsAnswer and ReadsTransition are what a fact
// proves, not what it reads; they're listed so a verdict that names them still counts.
var factReads = []string{ReadsVendorState, ReadsTransition, ReadsProgramOutput, ReadsDeclared, ReadsResponse, ReadsWorkspace, ReadsAnswer,
	ReadsExerciseAnswer}

// isJudge reports whether a is a judge's: an outcome judge, an evidence judge (criteria), a judge
// of the conversation, or any assertion a judge graded part of (an either of a code check and a
// judge counts as the judge: the safe side for the fact-only rate).
func isJudge(a verdict.Assertion) bool {
	return a.Judged() || a.Judge != nil || a.Reads == ReadsJudge || a.Reads == ReadsJudgeEvidence
}

// passBasisOf is what decided a passing verdict (Pass*), the deciding judges, and whether a judge
// alone proved it on the run's evidence (criteria). A deciding judge counts whether or not it
// proves (a judge of the conversation decides without proving); a fact counts only when it
// proves, held, and reads a class factReads lists. A deciding assertion under a Branch or When
// arm, taken or not, counts by its BranchBasis: under arms code chose, as if unbranched; under one
// a judge chose, the pass depends on that judge (judge-dependent beside a fact, judge-only when a
// judge alone proved it); with no basis recorded (a verdict from before it), the pass is unknown
// (judge-dependent when a judge also decided), since a judge may have chosen the arm. A proving
// class this sax can't place beside a fact makes it unknown too. A verdict from before proof (schema 4) is legacy
// unless its judge decided its outcome.
func passBasisOf(v verdict.Run) (basis string, judges []OutcomeJudge, evidenceOnly bool) {
	if v.SchemaVersion != 0 && v.SchemaVersion < 5 {
		if _, by, _ := OutcomeResult(v); by == ReadsJudge {
			if j := OutcomeJudgeOf(v); j != nil {
				judges = append(judges, *j)
			}
			return PassJudgeOnly, judges, false
		}
		return PassLegacy, nil, false
	}
	var fact, armed, judgedArm, other, judgeProves, evidenceProves, otherJudgeProves bool
	outcome := OutcomeJudgeOf(v)
	for _, a := range v.Assertions {
		if a.Decides() && len(a.Branch) > 0 {
			// Under a Branch or When arm, taken or not: who chose the arm decides what the pass
			// rests on.
			switch a.BranchBasis {
			case verdict.BranchCode:
			case verdict.BranchJudged:
				judgedArm = true
			default:
				// A verdict from before BranchBasis: a judge may have chosen the arm.
				armed = true
			}
		}
		if !a.Applied || !a.Decides() {
			continue
		}
		if isJudge(a) {
			j := OutcomeJudge{Criteria: a.Description, Pass: a.Pass, Graded: a.Judge != nil}
			if a.Judge != nil {
				j.Model = a.Judge.Model
			}
			if outcome != nil && a.Reads == ReadsJudge && a.Description == outcome.Criteria {
				// The task's outcome judge, as calibration names it (by its criteria text: an
				// assertion's Description is its criteria, never its label). Another judge keeps
				// its own criteria, so one calibration never vouches for two.
				j = *outcome
			}
			judges = append(judges, j)
			if a.Proves && a.Pass && !a.Undecided {
				judgeProves = true
				if a.Reads == ReadsJudgeEvidence {
					evidenceProves = true
				} else {
					otherJudgeProves = true
				}
			}
			continue
		}
		if !a.Proves || !a.Pass || a.Undecided {
			continue
		}
		switch {
		case !slices.Contains(factReads, a.Reads):
			other = true
		case len(a.Branch) > 0 && a.BranchBasis == "":
		default:
			fact = true
		}
	}
	evidenceOnly = evidenceProves && !otherJudgeProves
	switch {
	case other && fact:
		// A proving class this sax can't place beside a fact: the fact alone may not be what
		// proved it.
		return PassUnknown, judges, false
	case armed && (len(judges) > 0 || judgedArm):
		return PassJudgeDependent, judges, false
	case armed:
		return PassUnknown, judges, false
	case fact && (len(judges) > 0 || judgedArm):
		// A judge decided beside the fact, or chose an arm a deciding assertion sits under.
		return PassJudgeDependent, judges, false
	case fact:
		return PassFact, nil, false
	case judgeProves:
		// A judge alone proved it; one that chose an arm too isn't the evidence judge alone.
		return PassJudgeOnly, judges, evidenceOnly && !judgedArm
	case judgedArm || other:
		return PassUnknown, judges, false
	}
	return PassLegacy, nil, false
}

// judgeOf is the judge that decided v: its outcome's judge, or else the first held, proving,
// judged assertion's (criteria and model), for calibration.
func judgeOf(v verdict.Run) *OutcomeJudge {
	// The judges that proved it, each by its own criteria and model: calibration vouches for the
	// one that proved, never another (an outcome judge beside an evidence judge). Two different
	// ones: none (no single calibration covers both).
	var found *OutcomeJudge
	outcome := OutcomeJudgeOf(v)
	for _, a := range v.Assertions {
		if !a.Proves || !a.Applied || !a.Pass || a.Undecided || !a.Decides() || !isJudge(a) {
			continue
		}
		j := &OutcomeJudge{Criteria: a.Description, Pass: true, Graded: a.Judge != nil}
		if a.Judge != nil {
			j.Model = a.Judge.Model
		}
		if outcome != nil && outcome.Criteria == a.Description {
			j = outcome
		}
		if found != nil && (found.Criteria != j.Criteria || found.Model != j.Model) {
			return nil
		}
		found = j
	}
	return found
}

// CalibrateAttempts turns each pass a judge proved into a verified one when the person's labels
// calibrated that judge (its task, criteria and model: Calibrate).
func CalibrateAttempts(as []SummaryAttempt, cal []JudgeCalibration) {
	for i := range as {
		a := &as[i]
		if len(a.DecidingJudges) > 0 && (a.PassBasis == PassJudgeOnly || a.PassBasis == PassJudgeDependent) {
			a.JudgeCalibrated = true
			for _, j := range a.DecidingJudges {
				a.JudgeCalibrated = a.JudgeCalibrated && slices.ContainsFunc(cal, func(c JudgeCalibration) bool {
					return c.Calibrated && c.Task == a.Task && c.Criteria == j.Criteria && c.Model == j.Model
				})
			}
		}
		if a.Proof != BasisUncalibratedJudge || a.Judge == nil {
			continue
		}
		if slices.ContainsFunc(cal, func(c JudgeCalibration) bool {
			return c.Calibrated && c.Task == a.Task && c.Criteria == a.Judge.Criteria && c.Model == a.Judge.Model
		}) {
			a.Proof = BasisVerified
		}
	}
	for i := range as {
		a := &as[i]
		a.UncalibratedJudges = nil
		if a.Proof != BasisUncalibratedJudge {
			continue
		}
		lookup := func(j OutcomeJudge) JudgeCalibration {
			c := JudgeCalibration{Task: a.Task, Criteria: j.Criteria, Model: j.Model}
			if k := slices.IndexFunc(cal, func(c JudgeCalibration) bool {
				return c.Task == a.Task && c.Criteria == j.Criteria && c.Model == j.Model
			}); k >= 0 {
				c = cal[k]
				c.Disagreements = nil
			}
			return c
		}
		if a.Judge != nil {
			a.UncalibratedJudges = []JudgeCalibration{lookup(*a.Judge)}
			continue
		}
		// Two judges proved it, or a judged arm: no one calibration covers it. Name the deciding
		// judges not calibrated; with none, the pass itself.
		for _, j := range a.DecidingJudges {
			if c := lookup(j); !c.Calibrated {
				a.UncalibratedJudges = append(a.UncalibratedJudges, c)
			}
		}
		if len(a.UncalibratedJudges) == 0 {
			a.UncalibratedJudges = []JudgeCalibration{{Task: a.Task}}
		}
	}
}
