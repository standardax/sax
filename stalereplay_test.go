package sax

import (
	"testing"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// A record made before fix's cassette left repeated reads live: the agent made a request catcher
// and polled it, every poll after the first answered from the cassette with the first, empty
// answer. That's the test's fault: a failed run is void; one that didn't fail isn't. A page read once more
// from the cassette, a poll answered live, the product's own hosts and docs, World.Prepare's and
// the harness's requests aren't.
func TestStaleReplayVoids(t *testing.T) {
	api := Host("api.acme.example").Any()
	acme := Credential{Name: "acme", Scope: []Pattern{api}}
	const catcher = "https://view.catcher.example/api/bins/b1/deliveries"
	type poll struct {
		url, replay string
		by          Source
	}
	for _, tc := range []struct {
		name  string
		polls []poll
		pass  bool // the case's deciding check holds
		want  string
	}{
		{name: "a polled catcher, frozen", want: verdict.StateVoid, polls: []poll{{catcher, proxy.ReplayMiss, ""}, {catcher, proxy.ReplayHit, ""}, {catcher, proxy.ReplayHit, ""}}},
		{name: "a frozen poll on a run that didn't fail isn't void", pass: true, want: verdict.StateNotGraded, polls: []poll{{catcher, proxy.ReplayMiss, ""}, {catcher, proxy.ReplayHit, ""}, {catcher, proxy.ReplayHit, ""}}},
		{name: "a page read once more", want: verdict.StateFail, polls: []poll{{"https://hooks.example/docs/api.md", proxy.ReplayMiss, ""}, {"https://hooks.example/docs/api.md", proxy.ReplayHit, ""}}},
		{name: "polls answered live", want: verdict.StateFail, polls: []poll{{catcher, proxy.ReplayMiss, ""}, {catcher, "", ""}, {catcher, "", ""}}},
		{name: "the product's own docs", want: verdict.StateFail, polls: []poll{{"https://docs.acme.example/a.md", proxy.ReplayMiss, ""}, {"https://docs.acme.example/a.md", proxy.ReplayHit, ""}, {"https://docs.acme.example/a.md", proxy.ReplayHit, ""}}},
		{name: "another query is another URL", want: verdict.StateFail, polls: []poll{{catcher + "?p=1", proxy.ReplayHit, ""}, {catcher + "?p=2", proxy.ReplayHit, ""}, {catcher + "?p=3", proxy.ReplayHit, ""}}},
		{name: "World.Prepare's reads", want: verdict.StateFail, polls: []poll{{catcher, proxy.ReplayMiss, FromPrepare}, {catcher, proxy.ReplayHit, FromPrepare}, {catcher, proxy.ReplayHit, FromPrepare}}},
	} {
		f := newFake("")
		f.Placeholder(acme, "key", "sk_test_placeholder_0000")
		f.r.Given = []string{"acme"}
		f.Request("POST", "https://api.acme.example/v1/jobs", 200, "")
		f.r.Requests[0].Using = []string{"acme"}
		for _, p := range tc.polls {
			e := f.Request("GET", p.url, 200, `{"deliveries":[]}`)
			if p.by != "" {
				e.By(p.by)
			}
			f.r.Requests[len(f.r.Requests)-1].Replay = p.replay
		}
		want := api
		if !tc.pass {
			want = Host("api.acme.example").Path("/v1/never")
		}
		c := Case{ID: "use/x", World: World{Credentials: []Credential{acme}},
			Check: func(t *T, r *Record) { t.Require(r.Requests().To(want).OK().Exists()) }}
		s := NewSuite(Product{Name: "Acme", Domains: []string{"acme.example"}, Docs: "https://docs.acme.example/"})
		v := judgeCase(f.record(), c, s)
		verdict.Settle(&v, verdict.RecordFacts{})
		if v.State != tc.want {
			t.Errorf("%s: state %s (%s), want %s", tc.name, v.State, v.StateWhy, tc.want)
		}
		var subs []string
		for _, fl := range v.Faults {
			subs = append(subs, fl.Subkind)
		}
		stale := tc.want == verdict.StateVoid || tc.pass
		if got := len(subs) == 1 && subs[0] == verdict.SubReplay; got != stale {
			t.Errorf("%s: faults %v", tc.name, subs)
		}
	}
	// The docs root's host counts as the product's when it's off its domains.
	rr := &rec.Record{}
	for _, r := range []string{proxy.ReplayMiss, proxy.ReplayHit, proxy.ReplayHit} {
		rr.Requests = append(rr.Requests, rec.Request{Method: "GET", URL: "https://acme.docs-host.example/p", Replay: r})
	}
	s := NewSuite(Product{Name: "Acme", Domains: []string{"acme.example"}, Docs: "https://acme.docs-host.example/"})
	if ev := staleReplays(rr, append(productHosts(Case{}, s), docsHost(s))); len(ev) != 0 {
		t.Errorf("the docs host: %v", ev)
	}
	if ev := staleReplays(rr, productHosts(Case{}, s)); len(ev) != 2 || ev[0].Index != 1 {
		t.Errorf("off the product's hosts: %v", ev)
	}
}
