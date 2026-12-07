package sax

import (
	"runtime/debug"
	"strings"
	"testing"
)

// Join keeps where its parts come from when one is absent, as Format does, so validate can still
// synthesize a record for a constraint on it.
func TestJoinKeepsOriginWhenAbsent(t *testing.T) {
	r := newFake("").record()
	v := r.Var("order")
	if j := Join(v, "-x"); j.ok || j.org == nil {
		t.Fatalf("Join over an absent var: ok %v, origin %v", j.ok, j.org)
	}
	if f := Format("%v-x", v); f.org == nil {
		t.Fatal("Format lost the origin too")
	}
}

// norm recurses into every value a matcher reads; past its depth limit it stops, so a value
// nested deeper than any parser allows can't overflow the stack (defense in depth).
func TestNormDepthBounded(t *testing.T) {
	defer debug.SetMaxStack(debug.SetMaxStack(16 << 20))
	var v any = 1.0
	for i := 0; i < 400000; i++ {
		v = []any{v}
	}
	got := newVal(map[string]any{"a": v}, "x", nil)
	if !got.ok {
		t.Fatal("a deep value isn't present")
	}
	// Within the limit, values convert whole.
	var w any = 1
	for i := 0; i < 100; i++ {
		w = []any{w}
	}
	n := norm(w)
	for i := 0; i < 100; i++ {
		n = n.([]any)[0]
	}
	if n != 1.0 {
		t.Errorf("innermost = %#v", n)
	}
	// An agent's file that nests tables by dotted keys doesn't parse at all.
	src := strings.TrimSuffix(strings.Repeat("a.", 400000), ".") + " = 1\n"
	if _, ok := parseFile("c.toml", []byte(src)); ok {
		t.Error("a 400,000-deep dotted key parsed")
	}
}
