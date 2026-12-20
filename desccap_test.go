package sax

import (
	"strings"
	"testing"
)

// A combined description stops at its cap, at a character's start, and two long ones that differ
// still read apart (S2-SA2-3).
func TestCapDesc(t *testing.T) {
	if got := capDesc(strings.Repeat("é", maxDesc)); len(got) > maxDesc+40 || !strings.Contains(got, "… (#") {
		t.Errorf("capDesc: %d bytes", len(got))
	}
	if capDesc(strings.Repeat("a", maxDesc)+"b") == capDesc(strings.Repeat("a", maxDesc)+"c") {
		t.Error("two long descriptions read alike")
	}
	if d := "either a; or b"; capDesc(d) != d {
		t.Error("a short description changed")
	}
	a := Assertion{desc: strings.Repeat("x", maxDesc)}
	if got := eitherA([]Assertion{a, a}).desc; len(got) > maxDesc+40 {
		t.Errorf("either: %d bytes", len(got))
	}
}
