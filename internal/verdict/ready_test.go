package verdict

import (
	"encoding/json"
	"reflect"
	"testing"
)

func readyFixture() *Readiness {
	held := ReadyCheck{Result: ReadyHeld, Parts: []ReadyPart{{Part: "read", Result: ReadyHeld, Basis: BasisFact}}}
	return &Readiness{Result: ReadyReady, Rules: ReadyRules, Checks: ReadyChecks{Docs: held, Request: held, AuthWall: held}}
}

// keylessRun is a keyless verdict of schema 5 with readiness and the given assertions.
func keylessRun(as ...Assertion) *Run {
	return &Run{SchemaVersion: 5, Keyless: true, Assertions: as, ReadyUpToAuth: readyFixture()}
}

func TestSettleReady(t *testing.T) {
	never := Assertion{Name: "no key in files", Kind: "never", Applied: true, Holds: true}
	errored := Assertion{Name: "check", Applied: true, Errored: true}
	for _, c := range []struct {
		name    string
		v       *Run
		rf      RecordFacts
		want    string // "" for no readiness
		blocked string
	}{
		{"nothing failed: its checks decide", keylessRun(), RecordFacts{}, ReadyReady, ""},
		{"a violated never blocks it", keylessRun(never), RecordFacts{}, ReadyNotReady, "state"},
		{"an errored check: can't tell", keylessRun(errored), RecordFacts{}, ReadyUnknown, ""},
		{"void: none", keylessRun(), RecordFacts{SaveFailed: true}, "", ""},
		{"a pick: none", func() *Run { v := keylessRun(); v.Pick = true; return v }(), RecordFacts{}, "", ""},
	} {
		Settle(c.v, c.rf)
		got := c.v.ReadyUpToAuth
		switch {
		case c.want == "" && got != nil:
			t.Errorf("%s: readiness %+v, want none", c.name, got)
		case c.want != "" && (got == nil || got.Result != c.want || got.BlockedBy != c.blocked):
			t.Errorf("%s: readiness %+v, want %s blocked %q", c.name, got, c.want, c.blocked)
		}
	}
}

// Readers settle a copy of a verdict (results.Run.Settled): settling never changes the Readiness the
// original holds, and settling twice gives the same.
func TestSettleReadyCopies(t *testing.T) {
	orig := keylessRun(Assertion{Name: "no key in files", Kind: "never", Applied: true, Holds: true})
	before, _ := json.Marshal(orig.ReadyUpToAuth)
	cp := *orig
	Settle(&cp, RecordFacts{})
	after, _ := json.Marshal(orig.ReadyUpToAuth)
	if string(before) != string(after) {
		t.Errorf("settling a copy changed the original's readiness:\n%s\n%s", before, after)
	}
	once := *cp.ReadyUpToAuth
	Settle(&cp, RecordFacts{})
	if !reflect.DeepEqual(once, *cp.ReadyUpToAuth) {
		t.Errorf("settling twice: %+v then %+v", once, *cp.ReadyUpToAuth)
	}
}

// A verdict from before readiness has none, and settling it adds none.
func TestSettleReadyOldFiles(t *testing.T) {
	v := &Run{SchemaVersion: 5, Keyless: true}
	Settle(v, RecordFacts{})
	if v.ReadyUpToAuth != nil {
		t.Errorf("an old verdict got a readiness: %+v", v.ReadyUpToAuth)
	}
	b, _ := json.Marshal(v)
	var m map[string]any
	json.Unmarshal(b, &m)
	if _, ok := m["ready_up_to_auth"]; ok {
		t.Error("an old verdict wrote ready_up_to_auth")
	}
}

func TestCombine(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{
		{nil, ReadyUnknown},
		{[]string{ReadyHeld, ReadyNotApplicable}, ReadyHeld},
		{[]string{ReadyHeld, ReadyUnknown}, ReadyUnknown},
		{[]string{ReadyUnknown, ReadyFailed}, ReadyFailed},
	} {
		if got := Combine(c.in...); got != c.want {
			t.Errorf("Combine(%v) = %s, want %s", c.in, got, c.want)
		}
	}
}

// A failed fact beside a check that errored: the errored check wins (a grading error is never
// evidence either way), so the attempt is unknown, its failed part still shown.
func TestSettleReadyErroredOverFailedFact(t *testing.T) {
	v := keylessRun(Assertion{Name: "check", Applied: true, Errored: true})
	v.ReadyUpToAuth.Checks.Docs = ReadyCheck{Result: ReadyFailed, Parts: []ReadyPart{{Part: "read", Result: ReadyFailed, Basis: BasisFact}}}
	Settle(v, RecordFacts{})
	if r := v.ReadyUpToAuth; r.Result != ReadyUnknown || r.Checks.Docs.Result != ReadyFailed {
		t.Errorf("errored beside a failed fact: %+v", r)
	}
}
