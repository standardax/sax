package sax

import (
	"strings"
	"testing"
	"time"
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
