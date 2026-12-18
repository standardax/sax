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
