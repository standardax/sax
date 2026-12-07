package sax

import (
	"strings"
	"testing"
)

func TestInMatcher(t *testing.T) {
	search := Host("api.search.example").Path("/search")
	f := newFake("")
	f.Request("POST", "https://api.search.example/search", 200, `{"query": "x"}`).
		Response(`{"results": [{"url": "https://a.example/1"}, {"url": "https://b.example/2"}]}`)
	f.Request("POST", "https://api.search.example/search", 200, `{"query": "y"}`).
		Response(`{"results": [{"url": "https://c.example/3"}]}`)
	r := f.record()
	urls := r.Requests().Method("POST").To(search).OK().RespAll("results.*.url")
	m := In(urls)
	for _, yes := range []any{"https://a.example/1", "https://c.example/3"} {
		if !m.Match(yes) {
			t.Errorf("In should match %v", yes)
		}
	}
	for _, no := range []any{"https://d.example/4", absentV, nil, 3.0} {
		if m.Match(no) {
			t.Errorf("In shouldn't match %v", no)
		}
	}
	if d := m.Describe(); !strings.HasPrefix(d, "one of the results.*.url in the response to") {
		t.Errorf("describe: %q", d)
	}
	if ex, ok := m.Example(); !ok || ex != "https://a.example/1" {
		t.Errorf("example %v %v", ex, ok)
	}
	if !Each(In(urls)).Match([]any{"https://a.example/1", "https://b.example/2"}) {
		t.Error("Each(In) should match a list of members")
	}
	if Each(In(urls)).Match([]any{"https://a.example/1", "https://made.up/"}) {
		t.Error("Each(In) shouldn't match a list with a stranger")
	}
	empty := newFake("").record()
	if In(empty.Requests().RespAll("results.*.url")).Match("x") {
		t.Error("In over no values matches nothing")
	}
}

// A constraint built with In can be broken by a synthesized record: synthesis makes the search
// return the URL the saved file names.
func TestInSynthesizes(t *testing.T) {
	search := Host("api.search.example").Path("/search")
	c := Case{ID: "in/synth", Wordings: []Wording{{ID: "w", Text: "x"}},
		Check: func(t *T, r *Record) {
			urls := r.Requests().Method("POST").To(search).OK().RespAll("results.*.url")
			t.Require(r.Requests().To(search).Exists())
			t.Never(r.Requests().Method("POST").To(Host("hooks.example.com").Path("/save")).
				WithBody("url", In(urls)).Exists())
		}}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	if f := validateSuite(s); len(f) > 0 {
		t.Fatalf("findings: %v", f)
	}
}
