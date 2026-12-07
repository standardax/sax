package sax

import (
	"math"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/query"
)

// Matcher, value and path edge cases.
func TestMatcherEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  bool
		want bool
	}{
		{"Amount ignores a version", Amount(2.5, 0).Match("use v2.5.1"), false},
		{"Amount ignores the head of a longer number", Amount(2.5, 0).Match("2.5.1"), false},
		{"Amount still reads a price", Amount(2.5, 0).Match("it costs $2.50."), true},
		{"Amount reads after a space", Amount(10, 0.05).Match("about 9.96 USD"), true},
		{"Semver: empty input", Semver(">=0").Match(""), false},
		{"Semver: blank input", Semver("*").Match("   "), false},
		{"Semver: a number after a wildcard", Semver(">=1.0.0").Match("1.x.2"), false},
		{"Semver: a range still works", Semver(">=1.0.0").Match("1.x"), true},
		{"Between reversed matches nothing", Between(10, 5).Match(10.0), false},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, tc.got, tc.want)
		}
	}
	if _, ok := Between(10, 5).Example(); ok {
		t.Error("a reversed Between has an example")
	}
	if !strings.Contains(Between(10, 5).Describe(), invalidConstraint) {
		t.Errorf("a reversed Between's description: %s", Between(10, 5).Describe())
	}
	if ex, ok := Len(Gte(1.5)).Example(); !ok || len(ex.([]any)) != 2 {
		t.Errorf("Len(Gte(1.5)).Example() = %v, want 2 elements", ex)
	}
	for _, f := range []float64{1e30, math.Inf(1), -1e30, 1 << 63} {
		if i, ok := newVal(f, "x", nil).Int(); ok {
			t.Errorf("Val(%g).Int() = %d, true; want false", f, i)
		}
	}
	if i, ok := newVal(float64(-(1 << 63)), "x", nil).Int(); !ok || i != math.MinInt64 {
		t.Errorf("Val(-2^63).Int() = %d, %v", i, ok)
	}
}

func TestPathEdgeCases(t *testing.T) {
	// An unbalanced "(" is a literal: it doesn't swallow the rest of the path.
	if segs := query.ParsePath("a(b.c"); len(segs) != 2 || segs[0].Key != "a(b" || segs[1].Key != "c" {
		t.Errorf("ParsePath(a(b.c) = %+v", segs)
	}
	// A selection splits at its first operator.
	if segs := query.ParsePath("#(k!=a==b)"); len(segs) != 1 || segs[0].SelP != "k" || segs[0].SelOp != "!=" || segs[0].SelV != "a==b" {
		t.Errorf("ParsePath(#(k!=a==b)) = %+v", segs)
	}
	// "+1" isn't an index.
	got, _ := query.Get([]any{"x", "y"}, "+1")
	if len(got) != 0 {
		t.Errorf("Get(+1) = %v", got)
	}
	if got, _ := query.Get([]any{"x", "y"}, "1"); len(got) != 1 || got[0] != "y" {
		t.Errorf("Get(1) = %v", got)
	}
	// Synthesis caps "#" and builds !=, > and < selections.
	if v := setPath(nil, "#", 1e9); len(v.([]any)) != lenExampleMax {
		t.Errorf("setPath(#, 1e9) has %d elements", len(v.([]any)))
	}
	for _, p := range []string{"#(n>3).x", "#(n<3).x", "#(n!=a).x"} {
		v := setPath(nil, p, "ok")
		if got, _ := query.Get(v, p); len(got) != 1 || got[0] != "ok" {
			t.Errorf("setPath(%s) = %v, read back %v", p, v, got)
		}
	}
}

// A "*" among the agent's own data (a command's environment keys) is no wildcard.
func TestSetsEnvStarIsLiteral(t *testing.T) {
	f := newFake("")
	f.Command("env '*=1' true", 0, "")
	r := f.record()
	r.r.Commands[0].EnvKeys = []string{"*"}
	if r.Holds(r.Commands().SetsEnv("API_KEY").Exists()) {
		t.Fatal(`a command setting "*" matched SetsEnv("API_KEY")`)
	}
}
