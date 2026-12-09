package sax

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/runner"
)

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
