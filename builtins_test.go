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
