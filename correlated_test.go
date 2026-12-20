package sax

import (
	"math/rand"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// correlatedByPaths is correlated as it was first written: over every alternative, listed.
func correlatedByPaths(sp *setSpec) bool {
	if sp == nil {
		return false
	}
	alts := sp.alternatives()
	for _, path := range alts {
		phased, sent := false, false
		for _, n := range path {
			if len(n.phases) > 0 {
				phased = true
				for _, p := range n.phases {
					if id, ok := strings.CutPrefix(p, rec.PhaseRequestPrefix); !ok || id == "" || id == "*" {
						return false
					}
				}
			}
			sent = sent || n.sent
		}
		if !phased || !sent {
			return false
		}
	}
	return len(alts) > 0
}

// randomSpec is a small spec of random filters and Ors, depth deep at most.
func randomSpec(r *rand.Rand, depth int) *setSpec {
	if r.Intn(8) == 0 {
		return nil
	}
	sp := &setSpec{kind: "requests"}
	for range r.Intn(4) {
		if depth > 0 && r.Intn(3) == 0 {
			sp.nodes = append(sp.nodes, node{or: &orNode{left: randomSpec(r, depth-1), right: randomSpec(r, depth-1)}})
			continue
		}
		var n node
		switch r.Intn(4) {
		case 0:
			n.phases = []string{rec.PhaseRequestPrefix + "signup"}
		case 1:
			n.phases = []string{"startup"}
		}
		n.sent = r.Intn(2) == 0
		sp.nodes = append(sp.nodes, n)
	}
	return sp
}

// correlated reads the alternatives without listing them, and agrees with listing them.
func TestCorrelatedWithoutListing(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for i := range 20000 {
		sp := randomSpec(r, 3)
		if got, want := sp.correlated(), correlatedByPaths(sp); got != want {
			t.Fatalf("spec %d: %v, listing says %v", i, got, want)
		}
	}
	// An Or of Ors forty deep: read at once.
	sp := &setSpec{kind: "requests", nodes: []node{{phrase: phrase{phases: []string{rec.PhaseRequestPrefix + "a"}, sent: true}}}}
	for range 40 {
		sp = &setSpec{kind: "requests", nodes: []node{{or: &orNode{left: sp, right: sp}}, {or: &orNode{left: sp, right: sp}}}}
	}
	if !sp.correlated() {
		t.Error("a deep Or of correlated sides")
	}
	// Listing them stops at maxAlternatives (a tree of 2^12 ways here).
	sp = &setSpec{kind: "requests", nodes: []node{{phrase: phrase{sent: true}}}}
	for range 6 {
		sp = &setSpec{kind: "requests", nodes: []node{{or: &orNode{left: sp, right: sp}}, {or: &orNode{left: sp, right: sp}}}}
	}
	if n := len(sp.alternatives()); n != maxAlternatives {
		t.Errorf("%d alternatives", n)
	}
}
