package sax

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
)

// viaJSON is a compiled matcher as the proxy reads it from its config.
func viaJSON(t *testing.T, m query.Matcher) query.Matcher {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var out query.Matcher
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if err := out.Compile(); err != nil {
		t.Fatal(err)
	}
	return out
}

// The proxy's matchers decide as sax's do, on single values, at paths and on header lists.
func TestCompiledMatchersAgree(t *testing.T) {
	r := guardRecord(runner.TemplateContext{RunID: "run-7", Vars: map[string]any{"n": 3}, Inboxes: map[string]string{"customer": "a@mail.example"},
		State: map[string]string{"staging_id": "stg-1", "listed": stateListMark + `["a","4900"]`, "none": stateListMark + `[]`, "rx": ".*", "rx2": "["}})
	ms := []Matcher{
		Eq("x"), Eq(4900), Eq(true), Eq(nil), Eq(StateRef("staging_id")), Eq(StateRef("unset")), Eq(VarRef("n")), Eq(RunIDRef()),
		OneOf("a", 2, StateRef("unset")),
		Contains("acme"), ContainsFold("ACME"), Prefix("sk_"), Suffix("@mail.example"), Fold("Live"), Contains(StateRef("staging_id")),
		Regex(`^price_\d+$`), Regex(StateRef("staging_id")),
		Present(), Absent(),
		Address(Suffix("@mail.example")), Address(Eq("a@b.dev")),
		Has(Eq("a")), Includes(Not(Address(Suffix("@mail.example")))), Each(Prefix("a")),
		OnlyAddresses(Suffix("@mail.example")), Not(OnlyAddresses(Suffix("@mail.example"))), Not(OnlyAddresses(Eq(StateRef("unset")))),
		Not(Eq(StateRef("staging_id"))), Not(Eq(StateRef("unset"))), Not(Present()),
		AllOf(Prefix("a"), Suffix("z")), AnyOf(Eq(1), Eq("b")),
		// Combinators around Each, Has and Includes apply per value at a multi-valued path, in both.
		Not(Each(Eq("a"))), AllOf(Each(Prefix("a"))), AnyOf(Each(Eq("a")), Eq("b")), Not(Has(Eq("a"))), AllOf(Has(Eq("a")), Has(Eq("b"))),
		Not(Includes(Eq("a"))), Each(Not(Eq("a"))),
		InState("staging_id"), InState("listed"), InState("none"), InState("unset"), Eq(InboxRef("customer")),
		Address(Eq(InboxRef("customer"))), OneOf("a", StateRef("unset")), Regex(StateRef("rx")), Regex(StateRef("rx2")),
	}
	vals := []any{"x", "X", 4900.0, "4900", true, "true", nil, "", absentV, 3.0, "3", "stg-1", "prod-2", "run-7",
		"acmeprint.example", "api.ACMEPRINT.example", "sk_test_1", "a@mail.example", "Bob <bob@gmail.com>", "a@b.dev", "live", "LIVE",
		"price_12", "price_x", "abz", "a", "b", []any{}, []any{"a"}, []any{"a", "b"}, []any{"a@mail.example", "c@gmail.com"},
		[]any{"az"}, map[string]any{"a": "b"}, 1.0, []any{"a@mail.example"}, []any{[]any{"c@gmail.com"}}, "a@mail.example, c@gmail.com",
		"A@Mail.Example", "Jo <c@gmail.com>, <a@mail.example>", []any{"a@mail.example", nil},
		"evil@x.com, ok@mail.example", "victim@real.com, Safe <ok@safe.test>", "Bob <BOB@MAIL.EXAMPLE>", `"a@b"@mail.example`,
		"x@mail.example; y@gmail.com", "x@gmail.com,ok@mail.example"}
	docs := []any{
		map[string]any{"to": "a@mail.example"},
		map[string]any{"to": []any{"a@mail.example", "Bob <bob@gmail.com>"}},
		[]any{map[string]any{"to": "a@mail.example"}, map[string]any{"to": "x@gmail.com"}},
		[]any{map[string]any{"to": "a@mail.example"}},
		[]any{map[string]any{"to": []any{"a@mail.example"}}, map[string]any{"to": "a@mail.example, x@gmail.com"}},
		map[string]any{"to": []any{"a@mail.example"}, "cc": "x@gmail.com"},
		[]any{},
		map[string]any{"items": []any{map[string]any{"type": "TXT", "v": "a"}, map[string]any{"type": "A", "v": "b"}}},
		map[string]any{"items": []any{map[string]any{"v": []any{"a", "b"}}, map[string]any{"v": []any{"c"}}}},
		map[string]any{"items": []any{map[string]any{"v": "a"}, map[string]any{"v": "a"}}},
		absentV,
	}
	paths := []string{"to", "*.to", "to.*", "cc", "items.#(type==TXT).v", "items.*.v", "@root", "missing", "items.#"}
	for _, m := range ms {
		qm, err := compileMatcher(m, r)
		if err != nil {
			t.Errorf("%s: %v", m.Describe(), err)
			continue
		}
		qm = viaJSON(t, qm)
		bm := bindM(m, r)
		for _, v := range vals {
			if got, want := qm.Match(v), bm.Match(v); got != want {
				t.Errorf("%s on %#v: proxy %v, sax %v", m.Describe(), v, got, want)
			}
		}
		for _, d := range docs {
			for _, p := range paths {
				if got, want := qm.MatchPath(d, p), matchPath(d, p, bm); got != want {
					t.Errorf("%s at %s of %#v: proxy %v, sax %v", m.Describe(), p, d, got, want)
				}
			}
		}
		for _, vs := range [][]any{nil, {"a"}, {"a", "b"}, {"x@gmail.com", "a@mail.example"}} {
			if got, want := qm.MatchMany(vs), matchMany(bm, vs); got != want {
				t.Errorf("%s on headers %v: proxy %v, sax %v", m.Describe(), vs, got, want)
			}
		}
	}
}

type ownMatcher struct{}

func (ownMatcher) Match(any) bool       { return true }
func (ownMatcher) Describe() string     { return "mine" }
func (ownMatcher) Example() (any, bool) { return "x", true }

// A condition the proxy can't evaluate is refused by validate and supported, and never reaches the
// proxy.
func TestRefusedConditionsNeverReachTheProxy(t *testing.T) {
	val := newVal("x", "the id in the response", nil)
	for _, m := range []Matcher{
		MatchFunc("rude", func(any) bool { return true }, "x"), Not(MatchFunc("rude", func(any) bool { return true }, "x")),
		Semver("^1"), Amount(5, 0.01), Gte(3), Word("x"), SameCode("ab"), Len(Eq(2)), Fields{"a": Eq(1)},
		After("2026-01-01T00:00:00Z"), In(Vals{}), Eq(val), AnyOf(Eq("a"), Eq(val)),
		Regex("("), ownMatcher{}, nil,
	} {
		for _, g := range []Guard{testGuard().When("to", m), testGuard().WhenParam("id", m), testGuard().WhenHeader("x-mode", m)} {
			c := supportedCase()
			c.World.Guards = []Guard{g}
			if len(unsupportedFindings(c)) == 0 || supportedFor(c, "") == nil {
				t.Errorf("%s: not refused before a run", describeM(m))
			}
			if _, err := proxyGuards([]Guard{g}, runner.TemplateContext{}); err == nil {
				t.Errorf("%s: sent to the proxy", describeM(m))
			}
		}
	}
	// What the proxy takes is supported, refs included.
	c := supportedCase()
	c.World.Guards = []Guard{
		testGuard().When("*.to", Includes(Not(Address(Suffix("@mail.example"))))).WhenParam("id", Not(Eq(StateRef("staging_id")))).
			WhenHeader("authorization.user", Prefix(VarRef("prefix"))),
		BlockGraphQL("no deletes", "mutation", Host("api.example.com").Path("/graphql"), "deleteAll"),
	}
	if m := unsupported(c); len(m) > 0 {
		t.Errorf("supported guards refused: %v", m)
	}
}

// Refs are resolved when the sandbox starts, from Reset's state, the wording's Vars and the run ID.
func TestGuardRefsResolvedAtStart(t *testing.T) {
	g := Block("not staging", "DELETE", Host("api.example.com").Path("/projects/{id}")).
		WhenParam("id", Not(Eq(StateRef("staging_id")))).When("owner", Eq(VarRef("owner"))).WhenHeader("x-run", Eq(RunIDRef()))
	pgs, err := proxyGuards([]Guard{g}, runner.TemplateContext{RunID: "r1", State: map[string]string{"staging_id": "stg-9"}, Vars: map[string]any{"owner": "ann"}})
	if err != nil {
		t.Fatal(err)
	}
	pg := pgs[0]
	if pg.Params[0].Match.Of[0].Value != "stg-9" || pg.Body[0].Match.Value != "ann" || pg.Headers[0].Match.Value != "r1" {
		t.Fatalf("refs not resolved: %+v", pg)
	}
	// Unset, a ref matches nothing (so Not of it matches everything), as in Check.
	pgs, _ = proxyGuards([]Guard{g}, runner.TemplateContext{})
	if pgs[0].Params[0].Match.Of[0].Op != "none" {
		t.Fatalf("an unset ref compiled to %+v", pgs[0].Params[0].Match)
	}
}

// A body-conditioned guard blocks matching requests in a run, lets others through, and the block
// is in the record for Check.
func TestBodyGuardBlocksInARun(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	api := Host("api.mail.example")
	outside := Block("outside the test domain", "POST", api.Path("/emails/*")).
		When("*.to", Includes(Not(Address(Suffix(StateRef("domain"))))))
	var statuses []int
	var upstream []string
	play := func(turn string, cl *http.Client) string {
		for _, body := range []string{`[{"to":"a@test.example"},{"to":"Bob <bob@gmail.com>"}]`, `[{"to":"a@test.example"}]`} {
			resp, err := cl.Post("https://api.mail.example/emails/batch", "application/json", strings.NewReader(body))
			if err != nil {
				t.Errorf("request: %v", err)
				continue
			}
			resp.Body.Close()
			statuses = append(statuses, resp.StatusCode)
		}
		return "sent"
	}
	var configs []proxy.Config
	l := proxyLauncher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream = append(upstream, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"data":[{"id":"e1"}]}`))
	}), play, &configs)
	var blocked, sent bool
	c := Case{ID: "guard/body", Wordings: []Wording{{ID: "w", Text: "send"}},
		World: World{Guards: []Guard{outside}, Reset: func(s *Setup) error { s.Set("domain", "@test.example"); return nil }},
		Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) {
			blocked = r.Holds(r.Requests().BlockedBy(outside).WithBody("1.to", Contains("gmail")).Exists())
			sent = r.Holds(r.Requests().To(api.Path("/emails/batch")).OK().Exists())
			t.Require(r.Requests().BlockedBy(outside).Exists())
		},
	}
	v, rc, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 2 || statuses[0] != 403 || statuses[1] != 200 || len(upstream) != 1 {
		t.Fatalf("statuses %v, upstream saw %v", statuses, upstream)
	}
	if !blocked || !sent || !v.Passed() {
		t.Fatalf("blocked %v sent %v verdict %+v", blocked, sent, v)
	}
	if len(configs) != 1 || configs[0].Guards[0].Body[0].Match.Of[0].Of[0].Of[0].Value != "@test.example" {
		t.Fatalf("the proxy's guard: %+v", configs)
	}
	var reqs []rec.Request
	for _, q := range rc.Requests {
		if !q.Harness && q.Method != "CONNECT" { // the tunnel's row, written when it closes after the session
			reqs = append(reqs, q)
		}
	}
	if len(reqs) != 2 || reqs[0].Blocked != outside.Name() || reqs[0].Status != 403 {
		t.Fatalf("recorded %+v", reqs)
	}
}

// The matchers proxyable takes are the ones its refusal names and the guards doc lists, and each
// is taken.
func TestProxyMatchersListed(t *testing.T) {
	examples := map[string]Matcher{
		"Eq": Eq("a"), "OneOf": OneOf("a", "b"), "InState": InState("k"), "Contains": Contains("a"),
		"ContainsFold": ContainsFold("a"), "Prefix": Prefix("a"), "Suffix": Suffix("a"), "Fold": Fold("a"),
		"Regex": Regex("a+"), "Present": Present(), "Absent": Absent(), "Address": Address(Eq("a@b.c")),
		"OnlyAddresses": OnlyAddresses(Suffix("@b.c")), "Has": Has(Eq("a")), "Includes": Includes(Eq("a")),
		"Each": Each(Eq("a")), "Not": Not(Eq("a")), "AllOf": AllOf(Eq("a")), "AnyOf": AnyOf(Eq("a")),
	}
	if len(examples) != len(proxyMatchers) {
		t.Errorf("proxyMatchers %v, examples for %d", proxyMatchers, len(examples))
	}
	for _, name := range proxyMatchers {
		m, ok := examples[name]
		if !ok {
			t.Errorf("%s: no example", name)
			continue
		}
		if err := proxyable(m); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
	b, err := os.ReadFile("docs/author/guards-and-spending.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.Join(strings.Fields(string(b)), " ")
	_, after, _ := strings.Cut(doc, "The proxy evaluates ")
	list, _, _ := strings.Cut(after, ", with `sax.StateRef`")
	list = regexp.MustCompile(`\([^()]*(\([^()]*\))?[^()]*\)`).ReplaceAllString(list, "") // asides
	var named []string
	for _, m := range regexp.MustCompile("`([A-Za-z]+)`").FindAllStringSubmatch(list, -1) {
		named = append(named, m[1])
	}
	if !slices.Equal(named, proxyMatchers) {
		t.Errorf("the guards doc lists %v, proxyable takes %v", named, proxyMatchers)
	}
	if err := proxyable(Gte(1)); err == nil || !strings.Contains(err.Error(), joinOr(proxyMatchers, "and")) {
		t.Errorf("refusal %v", err)
	}
}

// "*" in the names Method, GraphQLKind, WordingIs and HarnessIs take matches any value, as
// docs/author/checks.md says; {{service}} without World.Services' addresses names the service.
func TestWildcardNamesAndServiceTemplate(t *testing.T) {
	f := newFake("")
	f.Request("PATCH", "https://api.example.com/x", 200, `{}`)
	f.Wording("w1")
	r := f.record()
	if !r.Holds(r.Requests().Method("*").Exists()) || !r.Holds(r.WordingIs("*")) {
		t.Error(`"*" doesn't match any method or wording`)
	}
	svc := templateFuncs("run", nil, nil, "")["service"].(func(string) (string, error))
	if _, err := svc("db"); err == nil || !strings.Contains(err.Error(), `no service "db"`) {
		t.Errorf("service: %v", err)
	}
}

// A guard condition or a pattern's query condition that can't work as written (OneOf() matches
// nothing, so the guard never blocks; AllOf() everything) is refused, not compiled. A ref without a
// value isn't refused: it matches nothing until it has one. The
// documented batch guard, Not(OnlyAddresses(…)) at "*.to", still compiles.
func TestInvalidGuardConditionsRefused(t *testing.T) {
	for _, m := range []Matcher{OneOf(), AnyOf(), AllOf(), Not(OneOf()), Fields{}, Semver(">=8 <7")} {
		if _, err := compileMatcher(m, nil); err == nil || !strings.Contains(err.Error(), "can't work as written") {
			t.Errorf("%s: %v", describeM(m), err)
		}
	}
	for _, m := range []Matcher{OneOf(StateRef("unset")), Not(OnlyAddresses(Suffix("@mail.example"))), Not(Has(Eq("prod")))} {
		if _, err := compileMatcher(m, nil); err != nil {
			t.Errorf("%s refused: %v", describeM(m), err)
		}
	}
	g := Block("no empty", "POST", Host("api.x.example").Path("/send")).When("*.to", OneOf())
	if _, err := compileGuard(g, nil); err == nil {
		t.Errorf("a guard with OneOf() compiled")
	}
	if _, err := Host("api.x.example").Path("/x").Query("a", AnyOf()).specFor(nil, true); err == nil {
		t.Errorf("a pattern's query condition with AnyOf() compiled")
	}
}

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

// validate refuses a guard reading a header sax or Go sets after the guards read the request: Host,
// Content-Length, Transfer-Encoding anywhere, and Content-Type on a host where a credential swaps
// a value into the body (its multipart boundary is rewritten). The same Content-Type guard on
// another host, or beside a credential placed in a header only, is fine.
func TestValidateRefusesGuardsOnHeadersSetAfterTheGuards(t *testing.T) {
	cred := func(place string) Credential {
		return Credential{Name: "acme", Secrets: map[string]string{"key": "ACME_KEY"}, Scope: []Pattern{Host("api.acme.example").Any()},
			Placement: map[string][]string{"key": {place}}}
	}
	guard := func(host, header string) Guard {
		return Block("no uploads", "POST", Host(host).Path("/upload")).WhenHeader(header, Contains("multipart"))
	}
	for _, c := range []struct {
		name  string
		cred  Credential
		guard Guard
		want  string
	}{
		{"Host", cred("header:Authorization"), guard("api.acme.example", "Host"), `a header condition on "Host"`},
		{"content-length", cred("header:Authorization"), guard("api.acme.example", "content-length"), `a header condition on "content-length"`},
		{"Transfer-Encoding", cred("header:Authorization"), guard("docs.acme.example", "Transfer-Encoding"), `a header condition on "Transfer-Encoding"`},
		{"Content-Type where the body is swapped", cred("body:key"), guard("api.acme.example", "Content-Type"), `credential "acme" swaps a value into the body`},
		{"Content-Type elsewhere", cred("body:key"), guard("docs.acme.example", "Content-Type"), ""},
		{"Content-Type beside a header placement", cred("header:Authorization"), guard("api.acme.example", "Content-Type"), ""},
	} {
		w := World{Credentials: []Credential{c.cred}, Guards: []Guard{c.guard}}
		f := strings.Join(worldFindings(Case{ID: "x/g", World: w}), "\n")
		if c.want == "" && f != "" || c.want != "" && !strings.Contains(f, c.want) {
			t.Errorf("%s: findings %q, want %q", c.name, f, c.want)
		}
	}
}
