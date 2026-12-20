package sax

import (
	"strings"
	"testing"
)

// A Transition side that filters by Phase would match the other phase's read and make a change
// from no change: the assertion is invalid (validate says so), and never holds.
func TestTransitionSideWithPhaseIsInvalid(t *testing.T) {
	r := newFake("").record()
	a := r.Transition("sub",
		func(q Requests) Requests { return q.WithResp("status", Present()) },
		func(q Requests) Requests { return q.Phase(PhaseAfter).WithResp("status", Eq("canceled")) })
	if !strings.Contains(a.invalid, "can't filter by Phase") {
		t.Errorf("invalid %q", a.invalid)
	}
	ok := r.Transition("sub",
		func(q Requests) Requests { return q.WithResp("status", Present()) },
		func(q Requests) Requests { return q.WithResp("status", Eq("canceled")) })
	if ok.invalid != "" {
		t.Errorf("a plain transition: invalid %q", ok.invalid)
	}
	if o := a.eval(r); o.ok || o.setup == "" {
		t.Errorf("an invalid transition held (%+v)", o)
	}
}
