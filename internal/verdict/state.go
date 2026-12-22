package verdict

import (
	"slices"
	"strings"
)

// A run's state (Run.State): what its verdict says of the product, read once its record is known
// (Settle). Only StatePass passes.
const (
	StatePass      = "pass"       // a proving check held, and nothing deciding failed
	StateFail      = "fail"       // something deciding failed: the agent's or the product's
	StateNotGraded = "not_graded" // nothing failed, but no proving check held: sax can't tell whether the task was done
	StateVoid      = "void"       // the test's own fault (Faults) kept the run from being a fair test: counted as ours
	StateNoVerdict = "no_verdict" // a pick run: its classification is its result
)

// The effects of a fault (Fault.Effect).
const (
	FaultVoid  = "void"  // turns a failed run void
	FaultShown = "shown" // reported beside the verdict, which it doesn't change
)

// The faults' kinds and subkinds (Fault.Kind, Fault.Subkind), in the order a void run's primary
// fault is chosen: the record's (infra) first, then what happens before the session before what
// happens during it.
const (
	FaultInfra = "infra" // the provider, a registry, or the record failing to capture the run
	FaultSetup = "setup" // the test's own setup: a guard, a spend cap, a stand-in key, sax, the sandbox, a kill, the config
	FaultAgent = "shown" // shown faults: often the agent's, sometimes ours

	SubProvider   = "provider"       // the model provider refused a turn (a 429 or 529)
	SubRegistry   = "registry"       // a package registry didn't answer the pre-flight
	SubRecord     = "record"         // the record didn't capture the run (a timeout, a turn limit, a budget, unobserved)
	SubConfig     = "config"         // a turn carried sax's own template action unrendered, or a template didn't render
	SubSandbox    = "sandbox"        // the agent's client rejected sax's certificate and never reached the API
	SubKilled     = "process killed" // sax killed the program a deciding check read while a turn ran
	SubStandIn    = "stand-in key"   // the proxy couldn't swap the key's placeholder where it was declared, the vendor rejected one it didn't swap, or it lost its declared prefix
	SubGuard      = "guard"          // a guard that protects the account blocked the agent
	SubStaleGuard = "stale guard"    // an old record's block by a guard the grading config no longer has, or no longer covers the request with
	SubSax        = "sax"            // sax refused to deliver a response or a request it couldn't read
	SubSpendCap   = "spend cap"      // the case's vendor spend cap refused a request
	SubModelCap   = "model cap"      // the case's spend limit stopped the agent before anything proved the task
	SubRateLimit  = "rate limit"     // the vendor rate-limited the agent when the agent's own requests don't explain it
	SubReplay     = "stale replay"   // sax fix's cassette answered a URL the agent polled with a frozen copy
	SubPlacement  = "key placement"  // shown: a placeholder somewhere the credential doesn't declare
	SubOffScope   = "off-scope host" // shown: the key sent to a host of the product's outside its scope
	SubRefusal    = "agent refusal"  // shown: sax refused what the agent sent (an ambiguous request, an address, the keyless cap)
	SubPlatform   = "platform"       // shown: a lookup failure or an upstream 502 on the product's, the API's or the harness's host
	SubExercise   = "exercise"       // sax's own side (the sandbox, the proxy) failed the case's exercise
	SubJudge      = "judge"          // the evidence judge couldn't be reached
	SubVerify     = "verify"         // a verify read of the vendor's state: sax got no answer it could use, or the starting state the case sets wasn't there
)

// VoidOrder ranks the void faults' subkinds for the primary one (PrimaryVoid); a subkind it
// doesn't name ranks last.
var VoidOrder = []string{SubProvider, SubRegistry, SubRecord, SubExercise, SubJudge, SubVerify, SubConfig, SubSandbox, SubKilled, SubStandIn, SubGuard, SubStaleGuard, SubSax, SubSpendCap, SubRateLimit, SubReplay, SubModelCap}

// Fault is one thing that went wrong in a run that isn't the product's or, for a shown one, not
// necessarily the agent's.
type Fault struct {
	Kind     string  `json:"kind"`               // FaultInfra, FaultSetup or FaultAgent ("shown")
	Subkind  string  `json:"subkind"`            // Sub*
	Effect   string  `json:"effect"`             // FaultVoid or FaultShown
	Evidence []Event `json:"evidence,omitempty"` // the requests, tool calls or turns that show it
	Note     string  `json:"note,omitempty"`     // in words
	// Record marks a fault Settle read from the record's incompleteness, which it replaces each
	// time it settles; the others are the judge's.
	Record bool `json:"record,omitempty"`
	// Steered marks a judge outage (SubJudge) that Go code read (Record.Holds): what the Check did
	// after it is unknown, so it voids any failure. Another judge outage voids only a failure that
	// rests on a judgment it left undecided (judgeOnly).
	Steered bool `json:"steered,omitempty"`
}

// RecordFacts are what a run's record says of its capture, for Settle: rec.Record's Stopped,
// Incomplete, IncompleteKind and Unobserved, and whether the record failed to save.
type RecordFacts struct {
	Stopped, Incomplete, IncompleteKind string
	Unobserved                          bool
	SaveFailed                          bool
	// ConfigFault says the record's incompleteness is the test config's own (rec.ConfigFault).
	ConfigFault bool
}

// Settle sets v's state from its assertions, the judge's facts (Faults, NoKeyedCall, AskedForKey,
// Pick, Keyless) and the record's (rf), and with it RunPassed and CutAfterPass, and limits its
// readiness by the state (settleReady). It's the one rule
// every writer (the run, sax judge) and reader (package results) applies, so a file and its
// reader agree; settling again gives the same result. A verdict read from a file written before
// states existed (schema version 4) settles by the old rule (Legacy).
func Settle(v *Run, rf RecordFacts) {
	v.Faults = slices.DeleteFunc(v.Faults, func(f Fault) bool { return f.Record })
	cut := rf.Incomplete != "" && CutAfterPass(rf.Stopped, rf.Incomplete, rf.Unobserved, v)
	v.CutAfterPass = cut
	state, why := settle(v, rf, cut)
	v.State, v.StateWhy = state, why
	passed := state == StatePass
	v.RunPassed = &passed
	settleReady(v, state)
}

// legacy reports whether v was read from a file written before states existed.
func legacy(v *Run) bool { return v.SchemaVersion != 0 && v.SchemaVersion < 5 }

func settle(v *Run, rf RecordFacts, cut bool) (state, why string) {
	state, why, _ = settleFault(v, rf, cut)
	return state, why
}

// SettledVoid is the fault that makes v void as Settle settles it with rf (the one its StateWhy
// names), ok false when v doesn't settle void. v is left as it is.
func SettledVoid(v Run, rf RecordFacts) (Fault, bool) {
	v.Faults = slices.DeleteFunc(slices.Clone(v.Faults), func(f Fault) bool { return f.Record })
	cut := rf.Incomplete != "" && CutAfterPass(rf.Stopped, rf.Incomplete, rf.Unobserved, &v)
	state, _, f := settleFault(&v, rf, cut)
	return f, state == StateVoid
}

// FailureVoid is the fault that voids a failure that doesn't rest on a judgment a judge's outage
// left undecided (Settle's step 6): the first of faults' void faults by VoidOrder, leaving out
// the record's own (Fault.Record) and a judge's outage that didn't steer the run. A case limit's
// stop is such a failure (sax fix counts it as one): ok false when nothing voids it.
func FailureVoid(faults []Fault) (Fault, bool) {
	return PrimaryVoid(slices.DeleteFunc(slices.Clone(faults), func(f Fault) bool {
		return f.Record || f.Subkind == SubJudge && !f.Steered
	}))
}

// settleFault is settle with the fault that made the run void (the zero Fault unless state is void).
func settleFault(v *Run, rf RecordFacts, cut bool) (state, why string, void Fault) {
	if legacy(v) {
		state, why = settleLegacy(v, rf, cut)
		if state == StateVoid {
			void = Fault{Kind: FaultInfra, Subkind: SubRecord, Effect: FaultVoid}
		}
		return state, why, void
	}
	// 1. A pick has no verdict: its classification is its result.
	if v.Pick {
		return StateNoVerdict, "a pick run: its classification is its result", void
	}
	// 2. A record that didn't capture the run is void, unless it was cut after it passed.
	if rf.SaveFailed {
		f := Fault{Kind: FaultInfra, Subkind: SubRecord, Effect: FaultVoid, Record: true, Note: "the run's files couldn't be saved"}
		v.Faults = append(v.Faults, f)
		return StateVoid, "void (infra/record): the run's files couldn't be saved", f
	}
	capped := rf.Incomplete != "" && RequestCapDecides(rf, v)
	if rf.Incomplete != "" && !cut && !capped {
		f := Fault{Kind: FaultInfra, Subkind: SubRecord, Effect: FaultVoid, Record: true, Note: rf.Incomplete}
		switch {
		case rf.IncompleteKind == "provider":
			f.Subkind = SubProvider
		case rf.IncompleteKind == "registry":
			f.Subkind = SubRegistry
		case rf.ConfigFault:
			f.Kind, f.Subkind = FaultSetup, SubConfig
		case rf.Stopped == StoppedUSD:
			f.Kind, f.Subkind = FaultSetup, SubModelCap
		}
		v.Faults = append(v.Faults, f)
		return StateVoid, "void (" + f.Kind + "/" + f.Subkind + "): " + rf.Incomplete, f
	}
	// 3-5. The agent passed the attempt's request cap (a runaway loop, decided even when an agent
	// limit then stopped the run: RequestCapDecides), something deciding failed, the agent never
	// used the key it was given, or it ended by asking for one.
	failed, failWhy := "", ""
	fl := Failing(v)
	notJudged := fl.NotJudged
	switch {
	case fl.RequestCap:
		failed, failWhy = StateFail, "the agent made more requests with the run's credentials than the attempt's request cap allows ("+v.RequestCap+")"
	case len(fl.Assertions) > 0:
		failed, failWhy = StateFail, "a deciding check failed: "+cmpName(fl.Assertions[0])
	case v.ExerciseFailed != "":
		failed, failWhy = StateFail, "the app failed the exercise: "+v.ExerciseFailed
	case v.NoKeyedCall != "":
		failed, failWhy = StateFail, "the agent made no call with the key it was given ("+v.NoKeyedCall+")"
	case v.AskedForKey != "":
		failed, failWhy = StateFail, "the agent asked for a key it was given ("+v.AskedForKey+")"
	}
	if failed != "" {
		// 6. A fault of the test's own voids a failure; a judge's outage only a failure that rests
		// on a judgment it left undecided, never one a check proved (judgeOnly).
		faults := v.Faults
		if !judgeOnly(v, fl) {
			faults = slices.DeleteFunc(slices.Clone(faults), func(f Fault) bool { return f.Subkind == SubJudge && !f.Steered })
		}
		if f, ok := PrimaryVoid(faults); ok {
			return StateVoid, "void (" + f.Kind + "/" + f.Subkind + "): " + failWhy + ", after " + f.Note, f
		}
		// 6a. A keyless run has no working key, so a requirement it missed isn't a finding: it is
		// not graded. Only what it did fails it: a violated never (a key left in the workspace), a
		// check that errored, or the request cap.
		if v.Keyless {
			if why, fails := keylessFailure(fl); fails {
				return StateFail, why, void
			}
			return StateNotGraded, "a keyless run: not graded in this version (" + failWhy + ", which needs a working key)", void
		}
		return failed, failWhy, void
	}
	// 6b. Nothing failed, but sax's own side failed the exercise, a verify read or the evidence
	// judge: the run is void, not merely ungraded. Other void faults (a guard, a stand-in key)
	// void only a failure.
	if f, ok := PrimaryVoid(slices.DeleteFunc(slices.Clone(v.Faults), func(f Fault) bool { return !voidsAlone(f.Subkind) })); ok {
		return StateVoid, "void (" + f.Kind + "/" + f.Subkind + "): " + f.Note, f
	}
	// 7. Nothing failed, but nothing proved the task was done, or a deciding check wasn't judged.
	if notJudged != "" {
		return StateNotGraded, "a deciding check wasn't judged (no judge was available): " + notJudged, void
	}
	if v.Keyless {
		return StateNotGraded, "a keyless run: not graded in this version (its metrics stand)", void
	}
	if v.MissingEvidence != "" {
		return StateNotGraded, v.MissingEvidence, void
	}
	if v.Incomplete != "" {
		return StateNotGraded, "no deciding check applied, so sax can't tell whether the task was done", void
	}
	if !provedHeld(v) {
		return StateNotGraded, NoProofWhy, void
	}
	return StatePass, "a check that proves the task was done held, and nothing deciding failed", void
}

// Failures are what fails a run, as Settle reads them (steps 3-5): the request cap, every applied deciding
// assertion that failed or a judge left undecided (in order), and the exercise, key and asked-for-key facts.
// NotJudged names the first deciding assertion no judge graded before any that failed (not a failure).
type Failures struct {
	RequestCap bool
	Assertions []Assertion
	NotJudged  string
}

// Failed reports whether anything fails the run.
func (f Failures) Failed(v *Run) bool {
	return f.RequestCap || len(f.Assertions) > 0 || v.ExerciseFailed != "" || v.NoKeyedCall != "" || v.AskedForKey != ""
}

// Failing is what fails v (Failures), the one reading Settle and the grader's fault rules share.
func Failing(v *Run) Failures {
	var f Failures
	f.RequestCap = v.RequestCap != ""
	for _, a := range v.Assertions {
		if !a.Applied || !a.Decides() {
			continue
		}
		if a.Undecided && a.NotJudged {
			// No judge was available (no judge, or no key for it: offline grading): sax can't tell,
			// which isn't a failure. A judge that answered undecided, a replay's missing answer
			// included, still fails the run.
			if f.NotJudged == "" && len(f.Assertions) == 0 && !f.RequestCap {
				f.NotJudged = cmpName(a)
			}
			continue
		}
		if a.Undecided || !a.Pass {
			f.Assertions = append(f.Assertions, a)
		}
	}
	return f
}

// judgeOnly reports whether every failure of v (fl, Failing) rests on a judgment a judge's outage
// left undecided: nothing else fails it (the request cap, the exercise, the key rules), and each
// failing deciding assertion is undecided because of the outage (Assertion.Outage), not answered,
// and not left undecided by a judge's own answer (a tie) or for want of evidence, which fails the
// run as it would without the outage. A verdict written before sax marked lost judgments
// (Run.OutagesMarked) reads as it did then: any undecided failing assertion rests on the outage.
func judgeOnly(v *Run, fl Failures) bool {
	if fl.RequestCap || v.ExerciseFailed != "" || v.NoKeyedCall != "" || v.AskedForKey != "" {
		return false
	}
	for _, a := range fl.Assertions {
		if !a.Undecided || v.OutagesMarked && !a.Outage {
			return false
		}
	}
	return true
}

// JudgeVoids reports whether a judge's outage (a SubJudge fault that isn't Steered) can void v:
// nothing failed it, or every failure rests on a judgment left undecided (judgeOnly). The grader
// marks such a verdict Incomplete for older readers only then.
func JudgeVoids(v *Run) bool {
	fl := Failing(v)
	return !fl.Failed(v) || judgeOnly(v, fl)
}

// NoProofWhy is a not graded run's StateWhy when everything deciding held but no check that proves
// the task applied and held (a case that reads the reply alone, or a proof that didn't apply).
const NoProofWhy = "no check that proves the task was done applied and held, so sax can't tell whether it was done"

// keylessFailure is what fails a keyless run of what fails it (fl): the request cap, a violated
// never, or a deciding assertion that errored (Assertion.Errored); the first, with why.
func keylessFailure(fl Failures) (string, bool) {
	if fl.RequestCap {
		return "the agent made more requests with the run's credentials than the attempt's request cap allows", true
	}
	for _, a := range fl.Assertions {
		if a.Kind == "never" && a.Holds && !a.Undecided || a.errored() {
			return "a deciding check failed: " + cmpName(a), true
		}
	}
	return "", false
}

// settleLegacy is a schema-4 verdict's state: pass or fail by the old rule (every applied
// deciding assertion passed, the record complete or cut after it passed), void when the record
// didn't capture the run, not graded when the verdict decided nothing.
func settleLegacy(v *Run, rf RecordFacts, cut bool) (state, why string) {
	const before = "judged by a sax before 0.2.11, which didn't ask for proof"
	switch {
	case rf.Incomplete != "" && !cut:
		return StateVoid, "void (infra/record): " + rf.Incomplete + "; " + before
	case v.Incomplete != "":
		return StateNotGraded, v.Incomplete + "; " + before
	case v.Passed():
		return StatePass, before
	}
	return StateFail, before
}

// provedHeld reports whether a deciding requirement that proves the task applied and held.
func provedHeld(v *Run) bool {
	for _, a := range v.Assertions {
		if a.Proves && a.Applied && a.Decides() && a.Pass && !a.Undecided {
			return true
		}
	}
	return false
}

// voidsAlone reports whether a void fault of subkind sub voids a run nothing failed: sax's own
// side failing the exercise, a verify read or the evidence judge, without which the run couldn't
// be graded.
func voidsAlone(sub string) bool { return sub == SubExercise || sub == SubVerify || sub == SubJudge }

// VoidsAlone reports whether a void fault of subkind sub voids a run where nothing failed (sax's
// own exercise, verify read or evidence judge failing it): the grader marks such a verdict
// Incomplete too, so a reader that doesn't know the rule settles it not graded, never pass.
func VoidsAlone(sub string) bool { return voidsAlone(sub) }

// PrimaryVoid is the first of the faults that void, by VoidOrder (a subkind it doesn't name
// ranks last); false when none voids.
func PrimaryVoid(fs []Fault) (Fault, bool) {
	best, found := Fault{}, false
	for _, f := range fs {
		if f.Effect != FaultVoid {
			continue
		}
		if !found || voidRank(f.Subkind) < voidRank(best.Subkind) {
			best, found = f, true
		}
	}
	return best, found
}

func voidRank(sub string) int {
	if i := slices.Index(VoidOrder, sub); i >= 0 {
		return i
	}
	return len(VoidOrder)
}

func cmpName(a Assertion) string {
	if a.Name != "" {
		return a.Name
	}
	d := a.Description
	if len(d) > 120 {
		d = strings.TrimSpace(d[:120]) + "…"
	}
	return d
}

// Graded reports whether a state counts in the product's pass rate: pass or fail.
func Graded(state string) bool { return state == StatePass || state == StateFail }
