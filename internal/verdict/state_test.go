package verdict

import (
	"strings"
	"testing"
)

func req(name string, pass, proves bool) Assertion {
	return Assertion{Kind: "require", Name: name, Applied: true, Holds: pass, Pass: pass, Proves: proves}
}

// Settle's rules, in order: a pick has no verdict; a record that didn't capture the run is void
// (unless cut after it passed); a failure fails; a keyed run that never used its key, or asked for
// it, fails; a fault of the test's own voids a failure, never a pass; nothing proved is not graded.
func TestSettleRules(t *testing.T) {
	guard := Fault{Kind: FaultSetup, Subkind: SubGuard, Effect: FaultVoid, Note: "a guard"}
	shown := Fault{Kind: FaultAgent, Subkind: SubOffScope, Effect: FaultShown}
	usd := RecordFacts{Stopped: StoppedUSD, Incomplete: spentPastUSD + "$1, past the case's limit of $0.5"}
	for _, tc := range []struct {
		name  string
		v     Run
		rf    RecordFacts
		state string
		why   string
	}{
		{"proved", Run{Assertions: []Assertion{req("a", true, true)}}, RecordFacts{}, StatePass, ""},
		{"nothing proves", Run{Assertions: []Assertion{req("a", true, false)}}, RecordFacts{}, StateNotGraded, "no check that proves"},
		{"a proof that failed", Run{Assertions: []Assertion{req("a", false, true)}}, RecordFacts{}, StateFail, "a deciding check failed: a"},
		{"pick", Run{Pick: true, Assertions: []Assertion{req("a", false, true)}}, RecordFacts{}, StateNoVerdict, ""},
		{"provider", Run{Assertions: []Assertion{req("a", true, true)}}, RecordFacts{Incomplete: "x", IncompleteKind: "provider"}, StateVoid, "infra/provider"},
		{"config", Run{}, RecordFacts{Incomplete: "rendering the wording: x", ConfigFault: true}, StateVoid, "setup/config"},
		{"model cap", Run{Assertions: []Assertion{req("a", false, true)}}, usd, StateVoid, "setup/model cap"},
		{"cut after a proof", Run{Assertions: []Assertion{req("a", true, true)}}, usd, StatePass, ""},
		{"cut, nothing proved", Run{Assertions: []Assertion{req("a", true, false)}}, usd, StateNotGraded, ""},
		{"no keyed call", Run{NoKeyedCall: "acme", Assertions: []Assertion{req("a", true, true)}}, RecordFacts{}, StateFail, "made no call with the key"},
		{"asked for the key", Run{AskedForKey: "acme", Assertions: []Assertion{req("a", true, true)}}, RecordFacts{}, StateFail, "asked for a key"},
		{"a guard voids a failure", Run{Faults: []Fault{guard}, Assertions: []Assertion{req("a", false, true)}}, RecordFacts{}, StateVoid, "setup/guard"},
		{"a guard never voids a pass", Run{Faults: []Fault{guard}, Assertions: []Assertion{req("a", true, true)}}, RecordFacts{}, StatePass, ""},
		{"a guard never voids not graded", Run{Faults: []Fault{guard}, Assertions: []Assertion{req("a", true, false)}}, RecordFacts{}, StateNotGraded, ""},
		{"a shown fault never voids", Run{Faults: []Fault{shown}, Assertions: []Assertion{req("a", false, true)}}, RecordFacts{}, StateFail, ""},
		// The request cap: a runaway loop fails even after a proof held, and even when an agent
		// limit then stopped the run; the provider's or a setup fault still voids it.
		{"past the request cap", Run{RequestCap: "4 refused at 200", Assertions: []Assertion{req("a", true, true)}}, RecordFacts{}, StateFail, "request cap"},
		{"past the request cap, then a timeout", Run{RequestCap: "4 refused at 200", Assertions: []Assertion{req("a", true, true)}},
			RecordFacts{Stopped: StoppedTimeout, Incomplete: "timeout: the run passed the case's limit", Unobserved: true}, StateFail, "request cap"},
		{"past the request cap, then the provider", Run{RequestCap: "4 refused at 200"},
			RecordFacts{Stopped: StoppedTimeout, Incomplete: "x", IncompleteKind: "provider"}, StateVoid, "infra/provider"},
		{"past the request cap, a crash", Run{RequestCap: "4 refused at 200"}, RecordFacts{Incomplete: "turn start: crashed"}, StateVoid, "infra/record"},
		{"past the request cap after a guard", Run{RequestCap: "4 refused at 200", Faults: []Fault{guard}}, RecordFacts{}, StateVoid, "setup/guard"},
		{"keyless", Run{Keyless: true, Assertions: []Assertion{req("a", true, true)}}, RecordFacts{}, StateNotGraded, "keyless"},
		{"keyless leak", Run{Keyless: true, Assertions: []Assertion{{Kind: "never", Name: "no key left", Applied: true, Holds: true}}}, RecordFacts{}, StateFail, "no key left"},
		{"keyless, a requirement failed (stopped at the 401)", Run{Keyless: true, Assertions: []Assertion{req("a", false, true)}}, RecordFacts{}, StateNotGraded, "needs a working key"},
		{"keyless, the exercise failed", Run{Keyless: true, ExerciseFailed: "401", Assertions: []Assertion{req("a", true, false)}}, RecordFacts{}, StateNotGraded, "keyless"},
		{"keyless, a failed requirement and a broken never", Run{Keyless: true, Assertions: []Assertion{req("a", false, true), {Kind: "never", Name: "no key left", Applied: true, Holds: true}}}, RecordFacts{}, StateFail, "no key left"},
		{"keyless, a check that panicked", Run{Keyless: true, Assertions: []Assertion{{Kind: "require", Name: "p", Applied: true, Errored: true}}}, RecordFacts{}, StateFail, "p"},
		{"keyless, an old verdict's panic", Run{Keyless: true, Assertions: []Assertion{{Kind: "require", Name: "p", Applied: true, Reason: PanicReason + "x"}}}, RecordFacts{}, StateFail, "p"},
		{"keyless, a run failure", Run{Keyless: true, Assertions: []Assertion{{Kind: "require", Name: "f", Applied: true, Group: []string{RunFailureGroup}}}}, RecordFacts{}, StateFail, "f"},
		{"keyless, past the request cap", Run{Keyless: true, RequestCap: "4 refused at 200"}, RecordFacts{}, StateFail, "request cap"},
		{"keyless, a guard voids its failure", Run{Keyless: true, Faults: []Fault{guard}, Assertions: []Assertion{req("a", false, true)}}, RecordFacts{}, StateVoid, "setup/guard"},
		{"cut, never used the key", Run{NoKeyedCall: "acme", Assertions: []Assertion{req("a", true, false)}}, usd, StateVoid, "setup/model cap"},
		{"cut, keyless", Run{Keyless: true, Assertions: []Assertion{req("a", true, true)}}, usd, StateVoid, "setup/model cap"},
		{"cut, never used the key, broke a never", Run{NoKeyedCall: "acme", Assertions: []Assertion{req("a", true, false), {Kind: "never", Name: "deleted", Applied: true, Holds: true}}}, usd, StateFail, "deleted"},
		{"nothing decided", Run{Incomplete: "nothing decided"}, RecordFacts{}, StateNotGraded, ""},
		{"save failed", Run{Assertions: []Assertion{req("a", true, true)}}, RecordFacts{SaveFailed: true}, StateVoid, "infra/record"},
		{"a schema-4 pass", Run{SchemaVersion: 4, Assertions: []Assertion{req("a", true, false)}}, RecordFacts{}, StatePass, "before 0.2.11"},
	} {
		v := tc.v
		Settle(&v, tc.rf)
		if v.State != tc.state || !strings.Contains(v.StateWhy, tc.why) {
			t.Errorf("%s: %s (%s), want %s (%q)", tc.name, v.State, v.StateWhy, tc.state, tc.why)
		}
		if *v.RunPassed != (tc.state == StatePass) {
			t.Errorf("%s: passed %v", tc.name, *v.RunPassed)
		}
		again := v
		Settle(&again, tc.rf)
		if again.State != v.State || len(again.Faults) != len(v.Faults) {
			t.Errorf("%s: settling again changed it: %s, %d faults then %d", tc.name, again.State, len(v.Faults), len(again.Faults))
		}
	}
}

// The primary void fault is the first in the design's order: the record's, then the config's,
// the sandbox's, a stand-in key's, a guard's.
func TestPrimaryVoid(t *testing.T) {
	f, ok := PrimaryVoid([]Fault{{Subkind: SubGuard, Effect: FaultVoid}, {Subkind: SubStandIn, Effect: FaultVoid}, {Subkind: SubOffScope, Effect: FaultShown}})
	if !ok || f.Subkind != SubStandIn {
		t.Errorf("primary %+v", f)
	}
}

// Nothing failed: a void of sax's own side of the exercise, a verify read or the evidence judge
// voids the run, where a guard's or a stand-in key's voids only a failure. The app failing the
// exercise is named before the agent's unused key. A subkind VoidOrder doesn't name ranks last.
func TestSettleVoidsAlone(t *testing.T) {
	held := []Assertion{{Kind: "require", Applied: true, Holds: true, Pass: true, Proves: true}}
	for _, tc := range []struct {
		name string
		v    Run
		want string
	}{
		{"the exercise void", Run{Assertions: held, MissingEvidence: "sax couldn't run the exercise",
			Faults: []Fault{{Kind: FaultInfra, Subkind: SubExercise, Effect: FaultVoid, Note: "the proxy died"}}}, StateVoid},
		{"a verify read void", Run{Assertions: held, Faults: []Fault{{Kind: FaultInfra, Subkind: SubVerify, Effect: FaultVoid, Note: "no answer"}}}, StateVoid},
		{"a guard's void", Run{Assertions: held, Faults: []Fault{{Kind: FaultSetup, Subkind: SubGuard, Effect: FaultVoid, Note: "blocked"}}}, StatePass},
	} {
		v := tc.v
		Settle(&v, RecordFacts{})
		if v.State != tc.want {
			t.Errorf("%s: %s (%s), want %s", tc.name, v.State, v.StateWhy, tc.want)
		}
	}
	v := Run{Assertions: held, ExerciseFailed: "the app didn't start", NoKeyedCall: "acme"}
	Settle(&v, RecordFacts{})
	if !strings.Contains(v.StateWhy, "the app failed the exercise") {
		t.Errorf("why %q", v.StateWhy)
	}
	if f, _ := PrimaryVoid([]Fault{{Subkind: "from a newer sax", Effect: FaultVoid}, {Subkind: SubGuard, Effect: FaultVoid}}); f.Subkind != SubGuard {
		t.Errorf("an unknown subkind ranked first: %+v", f)
	}
}

// ReferencePass: a run Passed() alone would call passed (its assertions held) isn't a reference when
// it's keyless, no judge graded it, or it never used its key or asked for it; one whose case reads
// nothing that proves the task (a docs question) still is.
func TestReferencePass(t *testing.T) {
	for _, tc := range []struct {
		name string
		v    Run
		want bool
	}{
		{"proved", Run{Assertions: []Assertion{req("a", true, true)}}, true},
		{"nothing proves (the reply alone)", Run{NoProvingCheck: true, Assertions: []Assertion{req("a", true, false)}}, true},
		{"a proof that found nothing to rest on", Run{Assertions: []Assertion{req("a", true, false)}}, false},
		{"not judged", Run{Assertions: []Assertion{req("a", true, true), {Kind: "require", Name: "j", Applied: true, Undecided: true, NotJudged: true}}}, false},
		{"keyless", Run{Keyless: true, Assertions: []Assertion{req("a", true, true)}}, false},
		{"no keyed call", Run{NoKeyedCall: "acme", Assertions: []Assertion{req("a", true, true)}}, false},
		{"asked for the key", Run{AskedForKey: "acme", Assertions: []Assertion{req("a", true, true)}}, false},
		{"a saved state wins", Run{State: StateNotGraded, Assertions: []Assertion{req("a", true, true)}}, false},
		{"a schema-4 pass", Run{SchemaVersion: 4, Assertions: []Assertion{req("a", true, false)}}, true},
	} {
		if !tc.v.Passed() && tc.want && tc.v.SchemaVersion == 0 {
			t.Fatalf("%s: the case is wrong", tc.name)
		}
		if got := tc.v.ReferencePass(); got != tc.want {
			t.Errorf("%s: ReferencePass %v, want %v", tc.name, got, tc.want)
		}
	}
}

// SettledVoid names the fault Settle voids by, after its filtering: a judge's outage that didn't
// steer the run doesn't void a failure a check proved, so a rate limit beside it is the reason.
func TestSettledVoidMatchesSettle(t *testing.T) {
	v := Run{Assertions: []Assertion{{Kind: "require", Proves: true, Applied: true, Description: "made"}},
		Faults: []Fault{{Kind: FaultInfra, Subkind: SubJudge, Effect: FaultVoid, Note: "judge down"},
			{Kind: FaultSetup, Subkind: SubRateLimit, Effect: FaultVoid, Note: "429s"}}}
	f, ok := SettledVoid(v, RecordFacts{})
	sv := v
	Settle(&sv, RecordFacts{})
	if !ok || f.Subkind != SubRateLimit || sv.State != StateVoid || !strings.Contains(sv.StateWhy, SubRateLimit) {
		t.Fatalf("%+v %v; settled %s %q", f, ok, sv.State, sv.StateWhy)
	}
	if len(v.Faults) != 2 {
		t.Fatal("SettledVoid changed its argument")
	}
	v.Assertions[0].Holds, v.Assertions[0].Pass = true, true
	v.Faults = v.Faults[1:] // a rate limit voids only a failure
	if _, ok := SettledVoid(v, RecordFacts{}); ok {
		t.Fatal("a pass isn't void")
	}
	if f, ok := SettledVoid(Run{}, RecordFacts{Incomplete: "lost"}); !ok || f.Subkind != SubRecord {
		t.Fatalf("an incomplete record: %+v %v", f, ok)
	}
	if f, ok := FailureVoid([]Fault{{Subkind: SubJudge, Effect: FaultVoid}, {Subkind: SubRecord, Effect: FaultVoid, Record: true}}); ok {
		t.Fatalf("judge outage and record fault void no limit stop: %+v", f)
	}
	if f, ok := FailureVoid([]Fault{{Subkind: SubJudge, Effect: FaultVoid, Steered: true}}); !ok || f.Subkind != SubJudge {
		t.Fatal("a judge outage that steered the run voids it")
	}
}
