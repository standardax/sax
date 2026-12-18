package sax

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
)

func TestMatchers(t *testing.T) {
	order := newVal("BS-1043", "the wording's order", &origin{kind: "var", name: "order"})
	absent := absentVal("the id in the response to the first POST", nil)
	cases := []struct {
		name string
		m    Matcher
		yes  []any
		no   []any
		desc string
	}{
		{"Eq string", Eq("CANCELED"), []any{"CANCELED"}, []any{"canceled", nil, absentV, 1}, `equal to "CANCELED"`},
		{"Eq form coercion", Eq(4900), []any{4900.0, "4900", "4900.0"}, []any{"49", 4901.0}, "equal to 4900"},
		{"Eq bool coercion", Eq(true), []any{true, "true"}, []any{false, "1", "yes"}, "equal to true"},
		{"Eq string vs number", Eq("10"), []any{10.0, "10"}, []any{11.0}, `equal to "10"`},
		{"Eq Val", Eq(order), []any{"BS-1043"}, []any{"BS-1044"}, "equal to the wording's order"},
		{"Eq absent Val", Eq(absent), nil, []any{"x", absentV, nil}, "equal to the id in the response to the first POST"},
		{"Not Eq absent", Not(Eq(absent)), []any{"x", 1.0}, nil, "not equal to the id in the response to the first POST"},
		{"Eq arrays", Eq([]int{1, 2}), []any{[]any{1.0, 2.0}, []any{"1", "2"}}, []any{[]any{1.0}}, "equal to [1,2]"},
		{"Eq objects", Eq(map[string]any{"a": 1}), []any{map[string]any{"a": 1.0}}, []any{map[string]any{"a": 2.0}}, `equal to {"a":1}`},
		{"Contains", Contains("acme"), []any{"api.acmeprint.example"}, []any{"ACME", 5.0, absentV}, `containing "acme"`},
		{"Contains number text", Contains(49), []any{"4900", 4900.0}, []any{"48"}, "containing 49"},
		{"ContainsFold", ContainsFold("acme"), []any{"ACME xPress"}, []any{"lul"}, `containing "acme" (ignoring case)`},
		{"Word", Word("AX-12"), []any{"order AX-12 done", "AX-12", "(AX-12)"}, []any{"AX-120", "XAX-12", "AX-12B"}, `containing the word "AX-12"`},
		{"Prefix", Prefix("sk_"), []any{"sk_test"}, []any{"pk_sk_"}, `starting with "sk_"`},
		{"Suffix", Suffix("@mail.example"), []any{"a@mail.example"}, []any{"a@mail.example.com"}, `ending with "@mail.example"`},
		{"Fold", Fold("Canceled"), []any{"CANCELED"}, []any{"CANCELED!"}, `equal to "Canceled" (ignoring case)`},
		{"OneOf", OneOf("a", 2), []any{"a", 2.0, "2"}, []any{"b"}, `one of "a" or 2`},
		{"Regex", Regex(`^BS-\d+$`), []any{"BS-1043"}, []any{"XBS-1", "BS-"}, `matching /^BS-\d+$/`},
		{"Regex Val is literal", Regex(newVal("a.b", "the dotted", nil)), []any{"xa.by"}, []any{"axb"}, "containing the dotted"},
		{"Address", Address(Suffix("@mail.example")), []any{"x@mail.example", "Jo <x@mail.example>", "Jo <X@MAIL.EXAMPLE>", `"a@b"@mail.example`},
			[]any{"Jo <x@gmail.com>", "mail.example", "evil@x.com, ok@mail.example", "victim@real.com, Safe <ok@mail.example>", "x@gmail.com,ok@mail.example", "a@mail.example; b@mail.example", "a@@mail.example"},
			`an email address ending with "@mail.example"`},
		{"Present", Present(), []any{"x", 0.0, false}, []any{"", nil, absentV}, "present"},
		{"Absent", Absent(), []any{"", nil, absentV}, []any{"x"}, "absent"},
		{"Has", Has(Fields{"quantity": Eq(10)}), []any{[]any{map[string]any{"quantity": 10.0}}}, []any{[]any{map[string]any{"quantity": 9.0}}, map[string]any{"quantity": 10.0}}, "an array with an element an object with quantity equal to 10"},
		{"Each", Each(Gte(1)), []any{[]any{1.0, 2.0}}, []any{[]any{}, []any{0.0, 2.0}, 3.0}, "each at least 1"},
		{"Includes", Includes(Eq("a@x.com")), []any{"a@x.com", []any{"b@x.com", "a@x.com"}}, []any{"b@x.com"}, `including a value equal to "a@x.com"`},
		// The array itself is never the value: it once was, so Includes(Not(Address(...))) matched
		// every array and blocked a valid "to": ["delivered@mail.example"].
		{"Includes Not on arrays", Includes(Not(Address(Suffix("@mail.example")))), []any{"x@gmail.com", []any{"a@mail.example", "x@gmail.com"}, []any{[]any{"a@mail.example"}}}, []any{"a@mail.example", []any{"a@mail.example"}, []any{}}, `including a value not an email address ending with "@mail.example"`},
		{"OnlyAddresses", OnlyAddresses(Suffix("@mail.example")),
			[]any{"a@mail.example", "Jo <a@mail.example>", "a@MAIL.EXAMPLE", "a@mail.example, Jo <b@mail.example>", `"x@gmail.com" <a@mail.example>`,
				[]any{"a@mail.example"}, []any{"a@mail.example", []any{"b@mail.example"}}, []any{}, "", nil, absentV},
			[]any{"x@gmail.com", "Jo <x@gmail.com>", "a@mail.example, x@gmail.com", "Jo <x@gmail.com>, <a@mail.example>", "x@gmail.com <a@mail.example>",
				"a@mail.example.evil.com", "a@mail.example;x@gmail.com", "mail.example", []any{"a@mail.example", "x@gmail.com"}, []any{[]any{"x@gmail.com"}},
				[]any{"a@mail.example", ""}, []any{"a@mail.example", nil}, []any{map[string]any{"email": "a@mail.example"}}, map[string]any{"email": "a@mail.example"}, 5.0},
			`only email addresses ending with "@mail.example"`},
		{"Fields nested path", Fields{"a.b": Eq(1), "c": Absent()}, []any{map[string]any{"a": map[string]any{"b": 1.0}}}, []any{map[string]any{"a": map[string]any{"b": 1.0}, "c": "x"}}, "an object with a.b equal to 1 and c absent"},
		{"Len", Len(Eq(2)), []any{[]any{1.0, 2.0}, map[string]any{"a": 1.0, "b": 2.0}}, []any{"ab", []any{}}, "with a number of elements equal to 2"},
		{"Chars", Chars(Gte(3)), []any{"abc", "héé"}, []any{"ab", 123.0}, "a string whose length in characters is at least 3"},
		{"Gte", Gte(10), []any{10.0, "11"}, []any{9.0, "x"}, "at least 10"},
		{"Lte", Lte("5"), []any{5.0, -1.0}, []any{6.0}, `at most "5"`},
		{"Between", Between(1, 3), []any{1.0, 2.5, 3.0}, []any{0.0, 4.0}, "between 1 and 3"},
		{"After", After("2026-01-01T00:00:00Z"), []any{"2026-01-01T00:00:01Z"}, []any{"2026-01-01T00:00:00Z", "nope"}, `a time after "2026-01-01T00:00:00Z"`},
		{"NotAfter", NotAfter("2026-01-01T00:00:00Z"), []any{"2026-01-01T00:00:00Z", "2025-12-31"}, []any{"2026-01-02T00:00:00Z"}, `a time not after "2026-01-01T00:00:00Z"`},
		{"Near", Near(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Minute), []any{"2026-01-01T00:00:30Z", "2025-12-31T23:59:30Z"}, []any{"2026-01-01T00:02:00Z"}, `a time within 1m0s of "2026-01-01T00:00:00Z"`},
		{"Semver version", Semver(">=7 <8"), []any{"7.10.1", "v7.0.0", "^7.10.0", "~7.10", "7.x", "7"}, []any{"8.0.0", "6.9.9", "^6.0.0", ">=7", "*", "latest"}, `a version satisfying ">=7 <8"`},
		{"Semver caret", Semver("^7.10.0"), []any{"7.10.0", "7.99.1", "~7.11.2"}, []any{"7.9.0", "8.0.0", "^7.0.0"}, `a version satisfying "^7.10.0"`},
		{"Semver or", Semver("^1.2 || ^2"), []any{"1.5.0", "2.0.0"}, []any{"3.0.0", "1.1.0"}, `a version satisfying "^1.2 || ^2"`},
		{"Semver zero caret", Semver("^0.2.3"), []any{"0.2.9"}, []any{"0.3.0"}, `a version satisfying "^0.2.3"`},
		{"SameCode", SameCode("BS-1043"), []any{"bs 1043", "BS1043"}, []any{"BS-10430"}, `the same code as "BS-1043" (ignoring case and separators)`},
		{"Amount exact", Amount(1234.5, 0), []any{1234.5, "Total: $1,234.50", "1234.5"}, []any{"1,234.51", 1234.0}, "the amount 1234.5"},
		{"Amount tolerance", Amount(10, 0.05), []any{10.04, "about 9.96 USD"}, []any{10.1}, "the amount 10 (within 0.05)"},
		{"Amount in text", Amount(5, 0), []any{"Total:\t5", "total\n5", "5, then 6", "costs $5."}, []any{"5kg", "#5", "1/5", "5/1", "v5.1", "x5"}, "the amount 5"},
		{"Amount commas", Amount(123, 0), []any{"123", "list 1, 123"}, []any{"1,2,3", "12,3"}, "the amount 123"},
		{"Not", Not(Contains("x")), []any{"abc", absentV}, []any{"x"}, `not containing "x"`},
		{"AllOf", AllOf(Prefix("a"), Suffix("z")), []any{"abz"}, []any{"ab"}, `starting with "a" and ending with "z"`},
		{"AnyOf", AnyOf(Eq(1), Eq(2)), []any{2.0}, []any{3.0}, "either equal to 1 or equal to 2"},
		{"MatchFunc", MatchFunc("an even number", func(v any) bool { f, _ := v.(float64); return int(f)%2 == 0 }, 2), []any{4.0}, []any{absentV}, "an even number"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, v := range c.yes {
				if !c.m.Match(v) {
					t.Errorf("%s should match %#v", c.m.Describe(), v)
				}
			}
			for _, v := range c.no {
				if c.m.Match(v) {
					t.Errorf("%s shouldn't match %#v", c.m.Describe(), v)
				}
			}
			if got := c.m.Describe(); got != c.desc {
				t.Errorf("Describe() = %q, want %q", got, c.desc)
			}
			if ex, ok := c.m.Example(); ok && !c.m.Match(ex) {
				t.Errorf("Example() %#v doesn't match", ex)
			}
		})
	}
}

func TestMatcherExamples(t *testing.T) {
	ms := []Matcher{
		Eq("x"), Contains("y"), Word("AX-1"), Prefix("p"), Suffix("@mail.example"), Fold("F"), OneOf(1, 2),
		Regex(`^[a-f0-9]{8}-v\d+$`), Regex(`(foo|bar)+baz?`), Address(Suffix("@mail.example")), Address(Eq("a@b.c")), OnlyAddresses(Suffix("@mail.example")), Present(),
		Has(Eq(3)), Each(Prefix("a")), Includes(Eq("t")), Fields{"a.b": Eq(1)}, Len(Eq(3)), Chars(Eq(4)),
		Gte(5), Lte(5), Between(1, 2), After("2026-01-01T00:00:00Z"), NotAfter("2026-01-01T00:00:00Z"),
		Near("2026-01-01T00:00:00Z", time.Second), Semver(">=7 <8"), Semver("^7.10.0"), SameCode("A-1"), Amount(3.5, 0),
		Not(Eq("x")), AllOf(Prefix("a"), Contains("b")), AnyOf(Eq(1), Eq(2)), MatchFunc("x", func(any) bool { return true }, "v"),
	}
	for _, m := range ms {
		ex, ok := m.Example()
		if !ok {
			t.Errorf("%s: no example", m.Describe())
			continue
		}
		if !m.Match(ex) {
			t.Errorf("%s: example %#v doesn't match", m.Describe(), ex)
		}
	}
	if _, ok := MatchFunc("x", func(any) bool { return true }, nil).Example(); ok {
		t.Error("MatchFunc without an example produced one")
	}
	if _, ok := Regex(`[`).Example(); ok {
		t.Error("an invalid regex produced an example")
	}
	if !strings.Contains(Regex(`[`).Describe(), "invalid") {
		t.Error("an invalid regex isn't described as invalid")
	}
}

func TestMatcherRefsBind(t *testing.T) {
	f := newFake("")
	f.State("staging_id", "stg-1")
	f.Var("order", "BS-1")
	r := f.record()
	m := bindM(Not(Eq(StateRef("staging_id"))), r)
	if m.Match("stg-1") || !m.Match("prod-1") {
		t.Error("Not(Eq(StateRef)) didn't bind")
	}
	if got := Eq(VarRef("order")).Describe(); got != "equal to the wording's order" {
		t.Errorf("Describe = %q", got)
	}
	if !bindM(AllOf(Prefix(VarRef("order")), Contains("1")), r).Match("BS-1x") {
		t.Error("AllOf with a Ref didn't bind")
	}
	// Unbound Refs match nothing.
	if Eq(StateRef("staging_id")).Match("stg-1") {
		t.Error("an unbound Ref matched")
	}
}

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
	c := Case{ID: "in/synth", Drive: startDrive, Wordings: []Wording{{ID: "w", Text: "x"}},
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

// pinPtr is a named type, so a typed nil pointer of it is a Go value that isn't JSON-like.
type pinPtr struct{ X int }

// The proxy's matcher subset, as sax evaluates it: every constructor (nil inners, an invalid
// pattern, refs bound and unbound, Vals present and absent, composites around matchers outside
// the subset) on single values (JSON-like and Go values), at paths and on header lists. A change
// to the subset's evaluation shows here as a diff of testdata/matcher-pin.golden (-update
// rewrites it); each line is one matcher, one character per value: 1 matches, 0 doesn't.
func TestMatcherPin(t *testing.T) {
	r := guardRecord(runner.TemplateContext{RunID: "run-7", State: map[string]string{"staging_id": "stg-1", "list": stateListMark + `["a","4900"]`},
		Vars: map[string]any{"n": 3}})
	val, gone := newVal("stg-1", "a value", nil), absentVal("a missing value", nil)
	ms := []Matcher{
		Eq("x"), Eq(4900), Eq(true), Eq(nil), Eq(""), Eq([]any{"a"}), Eq(map[string]any{"a": "b"}), Eq(val), Eq(gone),
		Eq(StateRef("staging_id")), Eq(StateRef("unset")), Eq(VarRef("n")), Eq(RunIDRef()),
		OneOf("a", 2, StateRef("unset")), OneOf(), OneOf(val, gone), InState("list"), InState("unset"),
		Contains("acme"), ContainsFold("ACME"), Prefix("sk_"), Suffix("@mail.example"), Fold("Live"), Contains(""), Contains(4900),
		Contains([]any{"a"}), Contains(StateRef("staging_id")), Contains(val), Contains(gone),
		Regex(`^price_\d+$`), Regex("("), Regex(StateRef("staging_id")), Regex(val), Regex(gone), Regex(5),
		Present(), Absent(),
		Address(Suffix("@mail.example")), Address(Eq("a@b.dev")), Address(nil), Address(SameCode("ab@mail.example")),
		Has(Eq("a")), Has(nil), Has(Word("a")), Includes(Not(Address(Suffix("@mail.example")))), Includes(nil), Includes(Eq("a")),
		Each(Prefix("a")), Each(nil), Each(Gte(3)),
		OnlyAddresses(Suffix("@mail.example")), OnlyAddresses(nil), Not(OnlyAddresses(Suffix("@mail.example"))),
		Not(OnlyAddresses(Eq(StateRef("unset")))), OnlyAddresses(Word("mail")),
		Not(Eq(StateRef("staging_id"))), Not(Eq(StateRef("unset"))), Not(Present()), Not(nil), Not(MatchFunc("odd", func(v any) bool { return v == "x" }, "x")),
		Not(Each(Prefix("a"))),
		AllOf(Prefix("a"), Suffix("z")), AllOf(), AllOf(nil), AllOf(Gte(3), Prefix("1")),
		AnyOf(Eq(1), Eq("b")), AnyOf(), AnyOf(nil, Eq("a")), AnyOf(Word("az"), Eq(3)),
	}
	var nilPtr *pinPtr
	vals := []any{"x", "X", 4900.0, "4900", 4900, int64(3), true, "true", nil, "", absentV, 3.0, "3", "stg-1", "prod-2", "run-7",
		"acmeprint.example", "api.ACMEPRINT.example", "sk_test_1", "a@mail.example", "Bob <bob@gmail.com>", "a@b.dev", "live", "LIVE",
		"price_12", "price_x", "abz", "a", "b", "1z", "az", []any{}, []any{"a"}, []any{"a", "b"}, []any{"a@mail.example", "c@gmail.com"},
		[]any{"az"}, map[string]any{"a": "b"}, map[string]any{}, 1.0, []any{"a@mail.example"}, []any{[]any{"c@gmail.com"}},
		"a@mail.example, c@gmail.com", "A@Mail.Example", "Jo <c@gmail.com>, <a@mail.example>", []any{"a@mail.example", nil},
		"evil@x.com, ok@mail.example", "Bob <BOB@MAIL.EXAMPLE>", `"a@b"@mail.example`, "x@mail.example; y@gmail.com",
		[]string{"a"}, []string{"a@mail.example"}, []string{}, []byte("a"), []byte{}, nilPtr, &pinPtr{X: 1}, []int{4900},
		val, gone, math.NaN(), math.Inf(1), []any{3.0, 5.0}, []any{"x"}, "AB@mail.example", "ab-mail.example", float32(3)}
	docs := []any{
		map[string]any{"to": "a@mail.example"},
		map[string]any{"to": []any{"a@mail.example", "Bob <bob@gmail.com>"}},
		[]any{map[string]any{"to": "a@mail.example"}, map[string]any{"to": "x@gmail.com"}},
		[]any{map[string]any{"to": "a@mail.example"}},
		[]any{map[string]any{"to": []any{"a@mail.example"}}, map[string]any{"to": "a@mail.example, x@gmail.com"}},
		map[string]any{"to": []any{"a@mail.example"}, "cc": "x@gmail.com"},
		[]any{},
		map[string]any{"items": []any{map[string]any{"type": "TXT", "v": "a"}, map[string]any{"type": "A", "v": "b"}}},
		absentV,
	}
	paths := []string{"to", "*.to", "to.*", "cc", "items.#(type==TXT).v", "items.*.v", "@root", "missing", "items.#"}
	headers := [][]any{nil, {"a"}, {"a", "b"}, {"x@gmail.com", "a@mail.example"}, {"az", "abz"}, {""}}
	bit := func(b bool) byte {
		if b {
			return '1'
		}
		return '0'
	}
	var out strings.Builder
	fmt.Fprintf(&out, "values: %d, paths: %d docs x %d paths, headers: %d\n", len(vals), len(docs), len(paths), len(headers))
	for _, m := range ms {
		bm := bindM(m, r)
		var v, p, h []byte
		for _, x := range vals {
			v = append(v, bit(bm.Match(x)))
		}
		for _, d := range docs {
			for _, path := range paths {
				p = append(p, bit(matchPath(d, path, bm)))
			}
		}
		for _, hs := range headers {
			h = append(h, bit(matchMany(bm, hs)))
		}
		fmt.Fprintf(&out, "%s\n  values  %s\n  paths   %s\n  headers %s\n", describeM(m), v, p, h)
	}
	golden(t, "matcher-pin.golden", out.String())
}

// What the proxy refuses, and why, word for word: every refusal of a guard's condition (refs
// allowed) and of a scope's or charge's query condition (refs refused), in traversal order (the
// first refusal found is the one reported). testdata/proxy-refusals.golden; -update rewrites it.
func TestProxyRefusalsPin(t *testing.T) {
	val := newVal("x", "the id in the response", nil)
	fn := MatchFunc("rude", func(any) bool { return true }, "x")
	ms := []Matcher{
		nil, Eq("x"), Eq(val), Eq(StateRef("k")), Eq(VarRef("k")), Eq(RunIDRef()), Eq(InboxRef("k")), Eq(Ref{}), Eq(Ref{kind: "other", name: "k"}),
		Contains(val), ContainsFold(StateRef("k")), Prefix("a"), Suffix(VarRef("k")), Fold("a"), Word("a"), SameCode("a"),
		OneOf("a", val), OneOf("a", StateRef("k")), OneOf(), InState("k"),
		Regex("("), Regex(`^a$`), Regex(StateRef("k")), Regex(val), Regex(Ref{}),
		Present(), Absent(), Address(nil), Address(Eq(val)), OnlyAddresses(Word("a")), Has(fn), Includes(Not(Eq(StateRef("k")))),
		Each(In(Vals{})), Not(nil), Not(Not(Eq(val))), AllOf(Eq("a"), Eq(val), fn), AllOf(), AnyOf(Gte(1), fn), AnyOf(Eq(StateRef("k")), Eq(val)),
		fn, In(Vals{}), Gte(3), Semver("^1"), Amount(5, 0.01), Len(Eq(2)), Fields{"a": Eq(1)}, Fields{"a": fn}, ownMatcher{},
		After("2026-01-01T00:00:00Z"), Not(ownMatcher{}), Has(Fields{"a": fn}),
		Eq(StateRef("unset")), OneOf("a", StateRef("unset")), InState("unset"), Regex(StateRef("unset")), Address(Suffix(InboxRef("k"))),
	}
	r := guardRecord(runner.TemplateContext{RunID: "run-7", State: map[string]string{"k": "v.*["}, Vars: map[string]any{"k": 3},
		Inboxes: map[string]string{"k": "k@x.test"}})
	var out strings.Builder
	for _, m := range ms {
		fmt.Fprintf(&out, "%s\n", describeM(m))
		if qm, err := queryCond(m, r, true); err == nil {
			b, _ := json.Marshal(qm)
			fmt.Fprintf(&out, "  compiled  %s\n", b)
		}
		for _, refs := range []bool{true, false} {
			why := "accepted"
			if _, err := queryCond(m, nil, refs); err != nil {
				why = err.Error()
			}
			fmt.Fprintf(&out, "  refs %-5v %s\n", refs, why)
		}
	}
	golden(t, "proxy-refusals.golden", out.String())
}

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

// InState reads what SetList recorded: one of the listed values, nothing when none was listed,
// and a value Set recorded as a list of one.
func TestInState(t *testing.T) {
	mk := func(state map[string]string) *Record {
		return newRecord(&rec.Record{State: state}, "", nil)
	}
	r := mk(map[string]string{"others": stateListMark + `["f1","42"]`, "one": "stg-9", "none": stateListMark + `[]`,
		"literal": `["f1"]`})
	for _, c := range []struct {
		m    Matcher
		v    any
		want bool
	}{
		{InState("others"), "f1", true},
		{InState("others"), "42", true},
		{InState("others"), 42, true}, // a path parameter's text compares as Eq does
		{InState("others"), "f2", false},
		{Not(InState("others")), "f2", true},
		{InState("one"), "stg-9", true},
		{InState("literal"), `["f1"]`, true}, // Set's value, which only looks like a list
		{InState("literal"), "f1", false},
		{InState("none"), "f1", false},
		{InState("unset"), "f1", false},
		{InState("unset"), "", false},
	} {
		if got := bindM(c.m, r).Match(c.v); got != c.want {
			t.Errorf("%s on %v = %v", describeM(c.m), c.v, got)
		}
	}
	if InState("others").Match("f1") {
		t.Error("an unbound InState matched")
	}
}

// The proxy gets InState as the listed values, resolved when the sandbox starts.
func TestInStateCompilesForTheProxy(t *testing.T) {
	g := Block("other runs' files", "GET", Host("api.files.example").Path("/files/{id}")).WhenParam("id", InState("others"))
	pgs, err := proxyGuards([]Guard{g}, runner.TemplateContext{State: map[string]string{"others": stateListMark + `["f1","f2"]`}})
	if err != nil {
		t.Fatal(err)
	}
	m := pgs[0].Params[0].Match
	if err := m.Compile(); err != nil {
		t.Fatal(err)
	}
	if m.Op != "one_of" || !m.Match("f2") || m.Match("f3") {
		t.Fatalf("compiled to %+v", m)
	}
	pgs, _ = proxyGuards([]Guard{g}, runner.TemplateContext{})
	m = pgs[0].Params[0].Match
	if err := m.Compile(); err != nil || m.Match("f1") || m.Match("") {
		t.Fatalf("with nothing listed it compiled to %+v (%v), which matches", m, err)
	}
}

// The per-run vendor state pattern (docs/author/vendor-state.md): Reset lists what a shared
// account already holds, and a guard hides those objects from the agent while its own stay
// reachable.
func TestGuardHidesOtherRunsObjects(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	files := Host("api.files.example")
	hide := Block("other runs' files", "*", files.Path("/files/{id}"), files.Path("/files/{id}/*")).
		WhenParam("id", InState("other_files"))
	var statuses []int
	var upstream []string
	play := func(turn string, cl *http.Client) string {
		for _, p := range []string{"/files/f-old", "/files/f-old/content", "/files/f-mine", "/files/f-grader"} {
			resp, err := cl.Get("https://api.files.example" + p)
			if err != nil {
				t.Errorf("request: %v", err)
				continue
			}
			resp.Body.Close()
			statuses = append(statuses, resp.StatusCode)
		}
		return "read"
	}
	var configs []proxy.Config
	l := proxyLauncher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream = append(upstream, r.URL.Path)
		w.Write([]byte(`{}`))
	}), play, &configs)
	var hidden int
	c := Case{ID: "state/hide", Wordings: []Wording{{ID: "w", Text: "read"}},
		World: World{Guards: []Guard{hide}, Reset: func(s *Setup) error {
			s.SetList("other_files", "f-old", "f-grader")
			return nil
		}},
		Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) {
			hidden = r.Requests().BlockedBy(hide).Len()
			t.Require(r.Requests().To(files.Path("/files/f-mine")).OK().Exists())
		},
	}
	v, _, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{403, 403, 200, 403}; len(statuses) != 4 || statuses[0] != want[0] || statuses[1] != want[1] || statuses[2] != want[2] || statuses[3] != want[3] {
		t.Fatalf("statuses %v, want %v", statuses, want)
	}
	if len(upstream) != 1 || upstream[0] != "/files/f-mine" || hidden != 3 || !v.Passed() {
		t.Fatalf("upstream saw %v, hidden %d, verdict %+v", upstream, hidden, v)
	}
}

// mention (a config's reply term read from the run) matches case-folded on word boundaries,
// separators alike; an empty or separator-only value matches nothing, and is invalid as a literal.
func TestMentionMatcher(t *testing.T) {
	m := mentionOf("ORD-42")
	for text, want := range map[string]bool{"your order ord 42 shipped": true, "ord_42": true, "xord-42": false, "": false} {
		if got := m.Match(text); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
	for _, v := range []string{"", "  ", "-", "_ -"} {
		if mentionOf(v).Match("any reply with a space") {
			t.Errorf("%q matched", v)
		}
		if mentionOf(v).(textM).invalid() == "" {
			t.Errorf("%q isn't invalid", v)
		}
	}
	if mentionOf(42).Match("order 42") != true {
		t.Error("a number's text isn't mentioned")
	}
}
