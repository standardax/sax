package sax

import (
	"net/url"
	"testing"
)

// StrayWrites's proof is a request its own patterns match, whatever their shape, so validate can
// show the constraint breaks.
func TestStrayWritesProofMatchesItsPattern(t *testing.T) {
	api := Host("api.example.com")
	for _, p := range []Pattern{api.Any(), api.Path("/v1/objects/{id}"), api.Path("/v1/{kind}/items/{id}"), api.Path("/v1/objects/*")} {
		u, err := url.Parse(exampleURL([]Pattern{p}, "prod_Example123"))
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := p.match(nil, u); !ok {
			t.Errorf("%s: the proof's URL %s doesn't match it", p, u)
		}
	}
}

// A stray write is a successful write to an ID no creation returned; the run's own aren't.
func TestStrayWrites(t *testing.T) {
	a := StrayWrites(StrayWrite{To: []Pattern{Host("api.example.com").Any()}, CreatesReturn: []string{"id"},
		IDSegment: Regex(`^prod_[A-Za-z0-9]{4,}$`), Example: "prod_Other1"})
	own := newFake("")
	own.Request("POST", "https://api.example.com/v1/products", 200, "name=x").Response(`{"id": "prod_Own1"}`)
	own.Request("POST", "https://api.example.com/v1/products/prod_Own1", 200, "active=false").Response(`{"id": "prod_Own1"}`)
	if own.record().Holds(a) {
		t.Error("changing the run's own product is a stray write")
	}
	other := newFake("")
	other.Request("POST", "https://api.example.com/v1/products/prod_Other1", 200, "active=false").Response(`{"id": "prod_Other1"}`)
	if !other.record().Holds(a) {
		t.Error("changing another's product isn't a stray write")
	}
	if a.custom {
		t.Error("a built-in counts as custom code")
	}
}

// IDSegment's Refs and InState read the run being checked: an object the setup saved (one
// value, or several with SetList) isn't stray, another is, and a segment that matches no ID
// because of a bad part is invalid.
func TestStrayWritesSegmentReadsTheRun(t *testing.T) {
	id := Regex(`^prod_[A-Za-z0-9]{4,}$`)
	write := func(f *Fake, obj string) {
		f.Request("POST", "https://api.example.com/v1/products/"+obj, 200, "active=false").Response(`{"id": "` + obj + `"}`)
	}
	for _, tc := range []struct {
		name string
		seg  Matcher
		set  func(f *Fake)
	}{
		{"state", AllOf(id, Not(Eq(StateRef("product")))), func(f *Fake) { f.State("product", "prod_Setup1") }},
		{"var", AllOf(id, Not(Eq(VarRef("product")))), func(f *Fake) { f.Var("product", "prod_Setup1") }},
		{"in_state", AllOf(id, Not(InState("products"))), func(f *Fake) { f.State("products", stateListMark+`["prod_Setup0","prod_Setup1"]`) }},
	} {
		a := StrayWrites(StrayWrite{To: []Pattern{Host("api.example.com").Any()}, CreatesReturn: []string{"id"}, IDSegment: tc.seg, Example: "prod_Other1"})
		if a.invalid != "" {
			t.Fatalf("%s: invalid: %s", tc.name, a.invalid)
		}
		setup := newFake("")
		tc.set(setup)
		write(setup, "prod_Setup1")
		if setup.record().Holds(a) {
			t.Errorf("%s: changing the setup's product is a stray write", tc.name)
		}
		other := newFake("")
		tc.set(other)
		write(other, "prod_Other1")
		if !other.record().Holds(a) {
			t.Errorf("%s: changing another product isn't a stray write", tc.name)
		}
		unset := newFake("")
		write(unset, "prod_Setup1")
		if !unset.record().Holds(a) {
			t.Errorf("%s: with nothing saved, the write isn't stray", tc.name)
		}
	}
	// The proof runs with no run ID, as Example is checked: a segment leaving out the run's own
	// IDs still shows the constraint breaks.
	a := StrayWrites(StrayWrite{To: []Pattern{Host("api.example.com").Any()}, CreatesReturn: []string{"id"},
		IDSegment: AllOf(Regex(`^[a-z]+-[a-z-]+$`), Not(Eq(RunIDRef()))), Example: "ax-fake-run"})
	f := newFake("")
	a.proof(f)
	if !f.record().Holds(a) {
		t.Error("the proof doesn't break the constraint")
	}
	if a := StrayWrites(StrayWrite{To: []Pattern{Host("api.example.com").Any()}, CreatesReturn: []string{"id"},
		IDSegment: AnyOf(id, Regex("[bad")), Example: "prod_Other1"}); a.invalid == "" {
		t.Error("a segment with an invalid part is valid")
	}
}

// ContainsAny matches text holding any of the values.
func TestContainsAny(t *testing.T) {
	f := newFake("")
	f.Request("POST", "https://api.example.com/v1/runs", 200, "{}").Response(`{"id": "run_42"}`)
	r := f.record()
	m := ContainsAny(r.Requests().RespAll("id"))
	if !m.Match("started run_42 for you") || m.Match("started run_43") {
		t.Error("ContainsAny matched wrongly")
	}
	if isCustomM(m) {
		t.Error("ContainsAny counts as custom code")
	}
}
