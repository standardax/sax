package sax

import (
	"encoding/json"
	"reflect"
	"runtime/debug"
	"strings"
	"testing"
)

func mustParse(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestPaths(t *testing.T) {
	doc := mustParse(t, `{
		"a": {"b": {"c": 1}},
		"items": [{"to": "x@a.com", "quantity": 10}, {"to": ["y@b.com", "z@c.com"], "quantity": 2.5}],
		"records": [{"type": "TXT", "value": "v=spf1"}, {"type": "MX", "value": "mx.a.com"}, {"type": "TXT", "value": "google"}],
		"mcpServers": {"acme": {"url": "https://mcp.acmeprint.example"}, "other": {"url": "https://x.dev"}},
		"dependencies": {"@ormkit/client": "^7.1.0", "lodash.get": "4.4.2"},
		"lines": [{"quantity": "10"}, {"quantity": "3"}],
		"empty": []
	}`)
	cases := []struct {
		path  string
		want  []any
		multi bool
	}{
		{"a.b.c", []any{1.0}, false},
		{"a.b", []any{map[string]any{"c": 1.0}}, false},
		{"a.x", nil, false},
		{"items.0.to", []any{"x@a.com"}, false},
		{"items.1.to.1", []any{"z@c.com"}, false},
		{"items.5", nil, false},
		{"items.#", []any{2.0}, false},
		{"empty.#", []any{0.0}, false},
		{"mcpServers.#", []any{2.0}, false},
		{"items.*.quantity", []any{10.0, 2.5}, true},
		{"mcpServers.*.url", []any{"https://mcp.acmeprint.example", "https://x.dev"}, true},
		{"records.#(type==TXT).value", []any{"v=spf1", "google"}, true},
		{"records.#(type!=TXT).value", []any{"mx.a.com"}, true},
		{"items.#(quantity==10).to", []any{"x@a.com"}, true},
		{"items.#(quantity==10.0).to", []any{"x@a.com"}, true},
		{"items.#(quantity>3).to", []any{"x@a.com"}, true},
		{"lines.#(quantity==10).quantity", []any{"10"}, true},
		{"records.#(type==\"MX\").value", []any{"mx.a.com"}, true},
		{"dependencies.@ormkit/client", []any{"^7.1.0"}, false},
		{`dependencies.lodash\.get`, []any{"4.4.2"}, false},
		{"dependencies.lodash.get", nil, false},
		{"", []any{doc}, false},
		{"@root", []any{doc}, false},
	}
	for _, c := range cases {
		got, multi := getPath(doc, c.path)
		if !reflect.DeepEqual(got, c.want) && !(len(got) == 0 && len(c.want) == 0) {
			t.Errorf("%q: got %#v, want %#v", c.path, got, c.want)
		}
		if multi != c.multi {
			t.Errorf("%q: multi = %v", c.path, multi)
		}
	}
}

func TestMatchPath(t *testing.T) {
	doc := mustParse(t, `{"items": [{"to": "a@mail.example"}, {"to": "b@gmail.com"}], "n": "4900"}`)
	cases := []struct {
		path string
		m    Matcher
		want bool
	}{
		{"items.*.to", Suffix("@gmail.com"), true},           // any value
		{"items.*.to", Each(Suffix("@mail.example")), false}, // every value
		{"items.*.to", Each(Contains("@")), true},            // every value
		{"items.*.to", Includes(Not(Address(Suffix("@mail.example")))), true},
		{"items.*.nope", Absent(), true},
		{"items.*.nope", Each(Absent()), false}, // Each needs a value
		{"n", Eq(4900), true},
		{"missing", Absent(), true},
		{"missing", Not(Eq("x")), true},
		{"missing", Eq("x"), false},
	}
	for _, c := range cases {
		if got := matchPath(doc, c.path, c.m); got != c.want {
			t.Errorf("%q %s: got %v", c.path, c.m.Describe(), got)
		}
	}
	if matchPath(absentV, "", Present()) {
		t.Error("an absent root is present")
	}
}

func TestSetPath(t *testing.T) {
	var v any
	v = setPath(v, "a.b", 1)
	v = setPath(v, "items.0.price", "p1")
	v = setPath(v, "list.*.to", "x")
	v = setPath(v, "recs.#(type==TXT).value", "v")
	v = setPath(v, "n.#", 2.0)
	want := mustParse(t, `{"a":{"b":1},"items":[{"price":"p1"}],"list":[{"to":"x"}],"recs":[{"type":"TXT","value":"v"}],"n":["ax","ax"]}`)
	if !looseEqual(v, want) {
		t.Errorf("setPath built %#v", v)
	}
	for _, p := range []string{"a.b", "items.0.price", "list.*.to", "recs.#(type==TXT).value", "n.#"} {
		if vals, _ := getPath(v, p); len(vals) == 0 {
			t.Errorf("%s not readable after setPath", p)
		}
	}
}

func TestValues(t *testing.T) {
	v := newVal(42.0, "the id", nil)
	if n, ok := v.Int(); !ok || n != 42 {
		t.Error("Int")
	}
	if v.String() != "42" {
		t.Errorf("String = %q", v.String())
	}
	if f, ok := newVal("3.5", "", nil).Float(); !ok || f != 3.5 {
		t.Error("Float of a numeric string")
	}
	if b, ok := newVal("true", "", nil).Bool(); !ok || !b {
		t.Error("Bool of a string")
	}
	var zero Val
	if zero.OK() || zero.String() != "" || zero.Raw() != nil || zero.Matches(Present()) || !zero.Matches(Absent()) {
		t.Error("the zero Val isn't absent")
	}
	if zero.Matches(Eq(zero)) {
		t.Error("Eq(absent) matched absent")
	}
	if newVal(map[string]any{"a": 1}, "", nil).String() != `{"a":1}` {
		t.Error("String of an object")
	}

	order := newVal("BS-1", "the wording's order", &origin{kind: "var", name: "order"})
	j := Join("orders/", order, ".json")
	if j.String() != "orders/BS-1.json" || j.Describe() != `"orders/" + the wording's order + ".json"` {
		t.Errorf("Join = %q, %q", j.String(), j.Describe())
	}
	if Join("a", Val{}).OK() {
		t.Error("Join with an absent part is present")
	}
	f := Format("orders/%s-%d.json", order, 3)
	if f.String() != "orders/BS-1-3.json" || f.Describe() != `"orders/%s-%d.json" with the wording's order, 3` {
		t.Errorf("Format = %q, %q", f.String(), f.Describe())
	}
	if !That("the order", order, Eq("BS-1")).eval(nil).ok {
		t.Error("That")
	}
	if got := order.Is(Prefix("BS")).Describe(); got != `the wording's order is starting with "BS"` {
		t.Errorf("Is desc = %q", got)
	}

	vs := Vals{desc: "each amount", vs: []Val{newVal(3.0, "", nil), newVal("4", "", nil), newVal(3.0, "", nil), newVal("x", "", nil)}}
	if vs.Len() != 4 || vs.Distinct().Len() != 3 {
		t.Error("Len/Distinct")
	}
	if n, _ := vs.Count().Int(); n != 4 {
		t.Error("Count")
	}
	if n, _ := vs.Min().Float(); n != 3 {
		t.Error("Min")
	}
	if n, _ := vs.Max().Float(); n != 4 {
		t.Error("Max")
	}
	if n, _ := vs.Sum().Float(); n != 10 {
		t.Error("Sum")
	}
	if vs.Sum().Describe() != "the sum of each amount" {
		t.Error("Sum desc")
	}
	if !vs.Has(Eq("x")).eval(nil).ok || vs.Each(Gte(3)).eval(nil).ok {
		t.Error("Has/Each")
	}
	if !vs.Covers(3, "4").eval(nil).ok || vs.Covers(5).eval(nil).ok {
		t.Error("Covers")
	}
	if (Vals{}).Each(Present()).eval(nil).ok {
		t.Error("Each on no values held")
	}
	if (Vals{}).Min().OK() {
		t.Error("Min of nothing is present")
	}
}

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
