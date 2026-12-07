package sax

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/runner"
)

// queryMatchers are query conditions of every kind the proxy runs.
func queryMatchers() []Matcher {
	return []Matcher{
		Eq("1"), Eq(1), Eq(true), Eq("dry run"), Present(), Absent(), Not(Eq("1")), Not(Present()),
		OneOf("1", "2"), Contains("ru"), Prefix("d"), Suffix("n"), Fold("TRUE"), ContainsFold("RUN"),
		Regex(`^\d+$`), Regex("^1$"), AnyOf(Eq("0"), Absent()), AllOf(Present(), Not(Eq("0"))),
	}
}

// Every query condition the proxy can run reaches it as itself, in every pattern it enforces (a
// guard's, Except included, a credential's scope and token URL, a charge's); what it can't run
// (MatchFunc, a pattern that doesn't compile, a value read from the record, a nil matcher) is
// refused before a run, and a ref is refused where nothing resolves it.
func TestProxyQueryConditions(t *testing.T) {
	base := Host("api.x.test").Path("/p")
	places := func(p Pattern) map[string]func(c *Case) {
		return map[string]func(c *Case){
			"guard":      func(c *Case) { c.World.Guards = []Guard{Block("no deletes", "DELETE", p)} },
			"except":     func(c *Case) { c.World.Guards = []Guard{Block("no deletes", "DELETE", base.Except(p))} },
			"guard (gq)": func(c *Case) { c.World.Guards = []Guard{BlockGraphQL("g", "mutation", p, "x")} },
			"scope":      func(c *Case) { c.World.Credentials[0].Scope = []Pattern{p} },
			"token url":  func(c *Case) { c.World.Credentials[0].Flow = ClientCredentials{TokenURL: p} },
			"charge":     func(c *Case) { c.Limits.Charges = []Charge{{Method: "POST", To: p, USD: 1}} },
		}
	}
	for _, m := range queryMatchers() {
		for where, set := range places(base.Query("dry", m)) {
			c := supportedCase()
			set(&c)
			if u := unsupported(c); len(u) > 0 {
				t.Errorf("%s in a %s: refused: %v", describeM(m), where, u)
			}
		}
	}
	val := newVal("x", "the id in the response", nil)
	for _, m := range []Matcher{MatchFunc("any", func(any) bool { return true }, "1"), Regex("("), Eq(val), In(Vals{}), nil} {
		p := base.Query("dry", m)
		for where, set := range places(p) {
			c := supportedCase()
			set(&c)
			if !strings.Contains(strings.Join(unsupported(c), "\n"), `Query("dry"`) || supportedFor(c, "") == nil {
				t.Errorf("%s in a %s: not refused (%v)", describeM(m), where, unsupported(c))
			}
		}
		if _, err := guardBlocks(Block("no deletes", "DELETE", p), httptest.NewRequest("DELETE", "https://api.x.test/p", nil), nil); err == nil {
			t.Errorf("%s: saxtest.Blocks evaluated it", describeM(m))
		}
	}
	// A ref resolves in a guard (at start), and nowhere else.
	p := base.Query("dry", Eq(StateRef("id")))
	for where, set := range places(p) {
		c := supportedCase()
		set(&c)
		refused := len(unsupported(c)) > 0
		if guard := strings.HasPrefix(where, "guard") || where == "except"; refused == guard {
			t.Errorf("a ref in a %s: refused %v", where, refused)
		}
	}
	gs, err := proxyGuards([]Guard{Block("g", "DELETE", p)}, runner.TemplateContext{State: map[string]string{"id": "7"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := viaConfig(t, gs[0].To[0]).Match("api.x.test", "/p", url.Values{"dry": {"7"}}); !ok {
		t.Error("a guard's ref wasn't resolved at start")
	}
}

// Pattern.match (Requests().To) and the proxy's Spec.Match agree on every query condition, sent
// through the proxy's JSON config as a run sends it. Present needs a value: "?dry=" is an empty
// value, which Present doesn't match on either side, and Absent does.
func TestPatternQueryParity(t *testing.T) {
	var ps []Pattern
	for _, m := range queryMatchers() {
		ps = append(ps, Host("api.x.test").Path("/p").Query("dry", m))
	}
	ps = append(ps,
		Host("api.x.test").Path("/p").Query("a", Eq("1")).Query("b", Present()),
		Host("api.x.test").Path("/p").Query("page[size]", Eq("10")),
		Host("api.x.test").Path("/p").Query("tag[]", Includes(Eq("x"))),
		Host("api.x.test").Any().Except(Host("api.x.test").Path("/p").Query("dry", Absent())),
	)
	qs := []string{"", "dry=1", "dry=0", "dry=true", "dry=", "dry", "dry=dry%20run", "dry=dry+run", "dry=01", "dry=%31",
		"a=1&b=2", "a=1", "a=1&b=", "b=2", "other=1", "page[size]=10", "page%5Bsize%5D=10", "tag[]=x&tag[]=y", "tag[]=y"}
	for _, p := range ps {
		spec := viaConfig(t, p.spec())
		for _, q := range qs {
			u, err := url.Parse("https://api.x.test/p?" + q)
			if err != nil {
				t.Fatal(err)
			}
			_, sax := p.match(nil, u)
			_, proxy := spec.Match(u.Host, u.Path, u.Query())
			if sax != proxy {
				t.Errorf("%s on ?%s: sax %v, proxy %v", p.text(), q, sax, proxy)
			}
		}
	}
	// Present and Absent on an empty value, as documented.
	for q, want := range map[string]bool{"dry=": false, "dry": false, "dry=1": true} {
		u, _ := url.Parse("https://api.x.test/p?" + q)
		if _, got := Host("api.x.test").Path("/p").Query("dry", Present()).match(nil, u); got != want {
			t.Errorf("Present on ?%s: %v", q, got)
		}
	}
}

// A key given twice is ambiguous (servers read the first, the last or both): the proxy refuses the
// request when a pattern on its host names the key, so neither side's reading reaches a server.
func TestRepeatedQueryKeyRefused(t *testing.T) {
	g := Block("no deletes", "DELETE", Host("api.x.test").Path("/p").Query("dry", Absent()))
	for q, want := range map[string]bool{"dry=1&dry=0": true, "dry=%zz": true, "dry=1;x=2": true, "dry=1": false, "": true} {
		blocked, err := guardBlocks(g, httptest.NewRequest("DELETE", "https://api.x.test/p?"+q, nil), nil)
		if err != nil {
			t.Fatal(err)
		}
		if blocked != want {
			t.Errorf("?%s: blocked %v, want %v", q, blocked, want)
		}
	}
}

// viaConfig is a spec as the proxy reads it from its JSON config, compiled.
func viaConfig(t *testing.T, s pattern.Spec) pattern.Spec {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var out pattern.Spec
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if err := out.Compile(); err != nil {
		t.Fatal(err)
	}
	return out
}
