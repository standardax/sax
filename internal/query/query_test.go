package query

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestParseByContentType(t *testing.T) {
	mp := "--XB\r\nContent-Disposition: form-data; name=\"to[]\"\r\n\r\na@x.dev\r\n--XB\r\n" +
		"Content-Disposition: form-data; name=\"file\"; filename=\"a.pdf\"\r\nContent-Type: application/pdf\r\n\r\n%PDF\r\n--XB--\r\n"
	for _, c := range []struct {
		name, ct, body, path string
		want                 any
	}{
		{"json", "application/json", `{"a":{"b":[1,2]}}`, "a.b.1", 2.0},
		{"json suffix", "application/vnd.api+json", `{"a":"x"}`, "a", "x"},
		{"form brackets", "application/x-www-form-urlencoded", "line_items[0][price]=p1&line_items[1][price]=p2", "line_items.1.price", "p2"},
		{"form repeated key", "application/x-www-form-urlencoded", "to=a&to=b", "to.1", "b"},
		{"form appended", "application/x-www-form-urlencoded", "to[]=a&to[]=b", "to.#", 2.0},
		{"multipart field", "multipart/form-data; boundary=XB", mp, "to.0", "a@x.dev"},
		{"multipart file", "multipart/form-data; boundary=XB", mp, "file.filename", "a.pdf"},
		{"graphql", "application/graphql", "mutation { a }", "query", "mutation { a }"},
		{"sniffed json", "", `[{"to":"x"}]`, "0.to", "x"},
		{"sniffed form", "text/plain", "a=1&b=2", "b", "2"},
		{"text", "text/plain", "hello", "", "hello"},
	} {
		root, ok := Parse([]byte(c.body), c.ct)
		if !ok {
			t.Errorf("%s: not parsed", c.name)
			continue
		}
		got, ok := Value(root, c.path)
		if !ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %s = %#v (%v), want %#v", c.name, c.path, got, ok, c.want)
		}
	}
	if _, ok := Parse([]byte("  "), "application/json"); ok {
		t.Error("an empty body parsed")
	}
}

func TestPaths(t *testing.T) {
	doc := map[string]any{
		"to":    []any{"a@x.dev", "b@y.dev"},
		"items": []any{map[string]any{"type": "TXT", "n": 3.0}, map[string]any{"type": "A", "n": 1.0}},
		"a.b":   "dotted",
	}
	for _, c := range []struct {
		path  string
		want  []any
		multi bool
	}{
		{"to.0", []any{"a@x.dev"}, false},
		{"to.*", []any{"a@x.dev", "b@y.dev"}, true},
		{"to.#", []any{2.0}, false},
		{"items.#(type==TXT).n", []any{3.0}, true},
		{"items.#(n>1).type", []any{"TXT"}, true},
		{"items.#(n==1).type", []any{"A"}, true},
		{`a\.b`, []any{"dotted"}, false},
		{"missing", nil, false},
	} {
		got, multi := Get(doc, c.path)
		if !reflect.DeepEqual(got, c.want) || multi != c.multi {
			t.Errorf("%s = %#v (multi %v), want %#v (multi %v)", c.path, got, multi, c.want, c.multi)
		}
	}
	if got, _ := Get([]any{1.0, 2.0}, "@root"); len(got) != 1 {
		t.Errorf("@root = %v", got)
	}
	if got, _ := Get(AbsentV, "a"); got != nil {
		t.Errorf("a path into an absent value found %v", got)
	}
	if v, ok := Value(doc, "to.*"); !ok || len(v.([]any)) != 2 {
		t.Errorf("Value of a multi-valued path = %v", v)
	}
}

func TestGraphQL(t *testing.T) {
	ops, ok := ParseGraphQL(`
		# a comment
		fragment F on Mutation { deleteAll }
		query Q($id: ID!) { user(id: $id) { name } }
		mutation M { x: createUser(input: {name: "a,}"}) { id } ...F ... on Mutation { other } }`)
	if !ok || len(ops) != 2 {
		t.Fatalf("ops = %+v, %v", ops, ok)
	}
	if ops[0].Kind != "query" || ops[0].Name != "Q" || !reflect.DeepEqual(ops[0].Fields, []string{"user"}) {
		t.Errorf("query = %+v", ops[0])
	}
	if ops[1].Kind != "mutation" || !reflect.DeepEqual(ops[1].Fields, []string{"createUser", "deleteAll", "other"}) {
		t.Errorf("mutation = %+v", ops[1])
	}
	if op := OpOf("{ a }", "", nil); op == nil || op.Kind != "query" {
		t.Errorf("shorthand = %+v", op)
	}
	if op := OpOf("query A { a } mutation B { b }", "B", map[string]any{"x": 1}); op.Kind != "mutation" || string(op.Variables) != `{"x":1}` {
		t.Errorf("named = %+v", op)
	}
	if OpOf("not graphql {", "", nil) != nil {
		t.Error("garbage parsed")
	}
	// The lexer follows the spec where a looser one would hide an operation or a field: a comment
	// ends at a carriage return, a block string holds an escaped \""", and "..." is its own token
	// beside a name.
	for _, c := range []struct{ doc, name, kind string }{
		{"query A { a } # c\rmutation B { deleteAll }", "B", "mutation"},
		{"fragment F on Mutation { deleteAll } mutation { safe...F }", "", "mutation"},
		{"mutation { safe...on Mutation{deleteAll} }", "", "mutation"},
		{`mutation M { safe(a: """ \""" """) deleteAll } query Q { x }`, "M", "mutation"},
	} {
		op := OpOf(c.doc, c.name, nil)
		if op == nil || op.Kind != c.kind || !slices.Contains(op.Fields, "deleteAll") {
			t.Errorf("%q: %+v, want a %s with deleteAll", c.doc, op, c.kind)
		}
	}
	// A block-string document: the escaped \""" keeps the string open, so
	// deleteProject is a field of M, inside no string.
	if op := OpOf(`mutation M { safe(a: """ \""" ) } query Q { x(b: """ ) deleteProject y(c: """ ) } # """) }`, "M", nil); op == nil ||
		op.Kind != "mutation" || !slices.Contains(op.Fields, "deleteProject") {
		t.Errorf("block string with an escaped triple quote: %+v", op)
	}
	// What the spec's lexer refuses isn't read at all, and an operationName naming none of several
	// operations leaves the request unreadable.
	for _, c := range []struct{ doc, name string }{
		{`query { a(s: "unterminated) }`, ""},
		{"query { a(s: \"line\nbreak\") }", ""},
		{`query { a(s: """open) }`, ""},
		{"query { a(n: 1.5.F) }", ""},
		{"query { a(n: 12abc) }", ""},
		{"query { a.b }", ""},
		{"query { caf\u00e9 }", ""},
		{"query A { a } mutation B { deleteAll }", "C"},
	} {
		if op := OpOf(c.doc, c.name, nil); op != nil {
			t.Errorf("%q (name %q) read: %+v", c.doc, c.name, op)
		}
	}
	// One operation is the one that runs whatever the name: a server runs it or refuses.
	if op := OpOf("mutation { deleteAll }", "Other", nil); op == nil || op.Kind != "mutation" {
		t.Errorf("one operation and another name: %+v", op)
	}
	if op := OpOf("query { a(n: -1.5e+3, m: 0, s: \"x\\\"y\") }", "", nil); op == nil || op.Fields[0] != "a" {
		t.Errorf("literals: %+v", op)
	}
	if e, _, _ := ClassifyGraphQLResponse([]byte(`{"errors":[{"message":"x"}]}`)); e == nil {
		t.Error("GraphQL errors not read")
	}
	if e, _, _ := ClassifyGraphQLResponse([]byte(`{"errors":[]}`)); e != nil {
		t.Error("GraphQL errors from an empty array")
	}
}

func TestSplit(t *testing.T) {
	u, _ := url.Parse("https://api.example.com/graphql")
	batch := `[{"query":"mutation { a }"},{"query":"query { b }"}]`
	evs := Split("POST", u, []byte(batch), "application/json")
	if len(evs) != 2 || evs[0].GraphQL.Kind != "mutation" || evs[1].GraphQL.Kind != "query" || evs[1].ContentType != "application/json" {
		t.Fatalf("batched GraphQL = %+v", evs)
	}
	evs = Split("POST", u, []byte("mutation { a }"), "application/graphql")
	if len(evs) != 1 || evs[0].ContentType != "application/json" || string(evs[0].Body) != `{"query":"mutation { a }"}` {
		t.Errorf("application/graphql = %+v", evs)
	}
	// One operation in a batch, or in application/graphql with parameters, or in a form: the
	// event's body is the operation's own JSON, so body conditions read its variables.
	for _, c := range []struct{ body, ct string }{
		{`[{"query":"mutation { a }","variables":{"x":1}}]`, "application/json"},
		{"mutation { a }", "application/graphql; charset=utf-8"},
		{"query=" + url.QueryEscape("mutation { a }") + "&variables=" + url.QueryEscape(`{"x":1}`), "application/x-www-form-urlencoded"},
	} {
		evs = Split("POST", u, []byte(c.body), c.ct)
		if len(evs) != 1 || evs[0].GraphQL == nil || evs[0].ContentType != "application/json" || !strings.HasPrefix(string(evs[0].Body), "{") {
			t.Errorf("%s %s: %+v", c.ct, c.body, evs)
		}
	}
	// A JSON object body that is the operation stays as it came.
	if evs = Split("POST", u, []byte(`{"query":"mutation { a }", "x": 1}`), "application/json"); string(evs[0].Body) != `{"query":"mutation { a }", "x": 1}` {
		t.Errorf("JSON object = %+v", evs)
	}
	g, _ := url.Parse("https://api.example.com/graphql?query=%7B%20a%20%7D")
	if evs = Split("GET", g, nil, ""); len(evs) != 1 || evs[0].GraphQL == nil {
		t.Errorf("GET ?query= = %+v", evs)
	}
	rpc := `[{"jsonrpc":"2.0","id":1,"method":"a"},{"jsonrpc":"2.0","id":2,"method":"b"}]`
	evs = Split("POST", u, []byte(rpc), "application/json")
	if len(evs) != 2 || evs[1].JSONRPC != 1 || evs[0].GraphQL != nil {
		t.Errorf("JSON-RPC batch = %+v", evs)
	}
	evs = Split("POST", u, []byte(`[{"to":"x"}]`), "application/json")
	if len(evs) != 1 || evs[0].JSONRPC != -1 || string(evs[0].Body) != `[{"to":"x"}]` {
		t.Errorf("plain array = %+v", evs)
	}
}

func TestHeaderVals(t *testing.T) {
	h := http.Header{}
	h.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("user:pw")))
	h.Add("X-Mode", "a")
	h.Add("X-Mode", "b")
	for name, want := range map[string][]any{
		"authorization.user": {"user"}, "authorization.password": {"pw"}, "authorization.scheme": {"Basic"},
		"x-mode": {"a", "b"}, "x-none": {},
	} {
		if got := HeaderVals(h, name); !reflect.DeepEqual(got, want) && !(len(got) == 0 && len(want) == 0) {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
}

func TestEqual(t *testing.T) {
	for _, c := range []struct {
		a, b any
		want bool
	}{
		{"4900", 4900.0, true}, {4900, "4900", true}, {true, "true", true}, {"x", "x", true},
		{nil, nil, true}, {AbsentV, AbsentV, false}, {"x", AbsentV, false},
		{[]any{1.0, "a"}, []any{"1", "a"}, true}, {map[string]any{"a": 1.0}, map[string]any{"a": "1"}, true},
		{"x", "y", false}, {1.0, 2.0, false},
	} {
		if got := Equal(c.a, c.b); got != c.want {
			t.Errorf("Equal(%#v, %#v) = %v", c.a, c.b, got)
		}
	}
}

func TestUnstructured(t *testing.T) {
	for _, c := range []struct {
		body, ct string
		want     bool
	}{
		{"\xEF\xBB\xBF{\"to\":\"x\"}", "application/json", true},
		{`{"to":"x",}`, "", true},
		{`"x"`, "application/json", true},
		{`"x"`, "", false},
		{`hello`, "text/plain", false},
		{`{"to":"x"}`, "application/json", false},
		{`[1]`, "application/json", false},
		{`a=1`, "application/x-www-form-urlencoded", false},
		{``, "application/json", false},
		{"--x\r\nbad", "multipart/form-data; boundary=y", true},
		// A repeated key reads differently to last-wins and first-wins parsers, at any depth.
		{`{"to":"victim@real.com","to":"safe@x.test"}`, "application/json", true},
		{`{"a":{"to":"v","x":[1,{"y":2}],"to":"s"}}`, "application/json", true},
		{`[{"to":"a"},{"to":"b"}]`, "application/json", false},
		{`{"a":{"to":"v"},"b":{"to":"s"},"to":["to","to"]}`, "application/json", false},
	} {
		root, ok := Parse([]byte(c.body), c.ct)
		if !ok {
			root = AbsentV
		}
		if got := Unstructured([]byte(c.body), c.ct, root); got != c.want {
			t.Errorf("%q (%s): %v, want %v", c.body, c.ct, got, c.want)
		}
	}
}

// AddressOf reads one address, its domain lowercased; a list of recipients is none, so a matcher
// on one address never passes a list hiding another.
func TestAddressOf(t *testing.T) {
	for in, want := range map[string]string{
		"a@mail.example":        "a@mail.example",
		"Bob <BOB@EXAMPLE.COM>": "BOB@example.com",
		"<x@y.test>":            "x@y.test",
		`"a@b"@mail.example`:    "a@b@mail.example", // as net/mail reads it
	} {
		if got, ok := AddressOf(in); !ok || got != want {
			t.Errorf("AddressOf(%q) = %q %v, want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"evil@x.com, ok@mail.example", "victim@real.com, Safe <ok@safe.test>", "a@x.test; b@y.test",
		"x@gmail.com,ok@mail.example", "mail.example", "a@@b.test", "", "@b.test", "a@"} {
		if got, ok := AddressOf(in); ok {
			t.Errorf("AddressOf(%q) = %q, want none", in, got)
		}
	}
}

// A bracketed form key given twice keeps both values, as a plain key does: a server combining
// repeats (qs) reads both, so a guard must see both.
func TestRepeatedBracketKeys(t *testing.T) {
	got := ParseForm("a[to]=victim&a[to]=safe&to[0]=v2&to[0]=s2&p=1&p=2&b[]=x&b[]=y")
	want := map[string]any{"a": map[string]any{"to": []any{"victim", "safe"}}, "to": []any{[]any{"v2", "s2"}},
		"p": []any{"1", "2"}, "b": []any{"x", "y"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
}

// A multipart body with a part Go can't parse isn't read at all (so a guard reading the body
// refuses it), rather than read up to that part.
func TestMultipartPartErrorUnreadable(t *testing.T) {
	bad := "--XX\r\nContent-Disposition: form-data; name=\"to\"\r\n\r\nsafe@x.test\r\n--XX\r\nContent-Disposition form-data name=to\r\n\r\nvictim@real.com\r\n--XX--\r\n"
	ct := "multipart/form-data; boundary=XX"
	if v, _ := Parse([]byte(bad), ct); !Unstructured([]byte(bad), ct, v) {
		t.Errorf("read as %#v", v)
	}
	good := "--XX\r\nContent-Disposition: form-data; name=\"to\"\r\n\r\nsafe@x.test\r\n--XX--\r\n"
	if v, ok := Parse([]byte(good), ct); !ok || !reflect.DeepEqual(v, map[string]any{"to": "safe@x.test"}) {
		t.Errorf("good: %#v %v", v, ok)
	}
}

// An Authorization header's scheme ends at a space or a tab.
func TestHeaderValsTabAfterScheme(t *testing.T) {
	h := http.Header{"Authorization": {"Basic\t" + base64.StdEncoding.EncodeToString([]byte("u:p"))}}
	if got := HeaderVals(h, "authorization.user"); !reflect.DeepEqual(got, []any{"u"}) {
		t.Errorf("user = %#v", got)
	}
	if got := HeaderVals(h, "authorization.scheme"); !reflect.DeepEqual(got, []any{"Basic"}) {
		t.Errorf("scheme = %#v", got)
	}
}

// An escape inside a selection escapes that character, not the whole segment.
func TestPathEscapeInSelection(t *testing.T) {
	doc := map[string]any{"items": []any{
		map[string]any{"b.c": "x", "n": 1.0},
		map[string]any{"b.c": "y", "n": 2.0},
	}, "#(k)": "literal"}
	for _, c := range []struct {
		path string
		want []any
	}{
		{`items.#(b\.c==x).n`, []any{1.0}},
		{`items.#(b\.c==\)).n`, nil},
		{`\#(k)`, []any{"literal"}},
		{`items.#(n!=1==2).n`, []any{1.0, 2.0}},
	} {
		if got, _ := Get(doc, c.path); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s = %#v, want %#v", c.path, got, c.want)
		}
	}
}

// A batch's responses pair with its requests by the id's value, not its spelling.
func TestJSONRPCBatchPairsByIDValue(t *testing.T) {
	reqs := []byte(`[{"jsonrpc":"2.0","id":1,"method":"a"},{"jsonrpc":"2.0","id":"x","method":"b"}]`)
	resps := []byte(`[{"jsonrpc":"2.0","id":"x","result":2},{"jsonrpc":"2.0","id":1.0,"result":1}]`)
	pairs := JSONRPCBatch(reqs, resps)
	if len(pairs) != 2 || !bytes.Contains(pairs[0][1], []byte(`"result":1`)) || !bytes.Contains(pairs[1][1], []byte(`"result":2`)) {
		t.Errorf("pairs = %q", pairs)
	}
}

// ObjectKeys sees every object's keys, repeats included, and refuses anything but one JSON value.
func TestObjectKeys(t *testing.T) {
	var got [][]string
	ok := ObjectKeys([]byte(`{"a":{"b":1,"b":2},"c":[{"d":true},"e"],"a":null}`), func(depth int, keys []string) bool {
		got = append(got, append([]string{strconv.Itoa(depth)}, keys...))
		return true
	})
	want := [][]string{{"1", "b", "b"}, {"2", "d"}, {"0", "a", "c", "a"}}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("got %v (ok %v), want %v", got, ok, want)
	}
	for _, bad := range []string{``, `{`, `{"a":1}{}`, `{"a":1} 2`, `{"a" 1}`} {
		if ObjectKeys([]byte(bad), func(int, []string) bool { return true }) {
			t.Errorf("%q read as one JSON value", bad)
		}
	}
	for _, c := range []struct {
		body string
		dup  bool
	}{
		{`{"to":"victim@real.com","to":"safe@x.test"}`, true},
		{`[{"a":1},{"a":2}]`, false},
		{`{"a":{"x":1},"b":{"x":1}}`, false},
		{`{"a":[{"k":1,"k":2}]}`, true},
		{`{"A":1,"a":2}`, false}, // case differs: no parser of bodies merges them
		{`{"ab":1,"ab":2}`, true},
	} {
		if got := duplicateKeys([]byte(c.body)); got != c.dup {
			t.Errorf("duplicateKeys(%s) = %v, want %v", c.body, got, c.dup)
		}
	}
}

// The GraphQL reader neither panics nor depends on anything but the document, and what it reads
// survives the spec's insignificant commas in place of spaces.
// The lexer's numbers and ordinary strings, at their edges: a number may not run into a dot or a
// name, nor start with a zero followed by digits, nor end its fraction or exponent early; a string
// may hold any escape but a line break's, and no line break.
func TestGraphQLNumberAndStringTokens(t *testing.T) {
	for _, c := range []struct {
		src  string
		want []string // nil: refused
	}{
		{"1.", nil}, {"1.e5", nil}, {"01", nil}, {"-01", nil}, {"1e", nil}, {"1e+", nil}, {"1E-", nil},
		{"1.5e+", nil}, {"-", nil}, {"-a", nil}, {"1a", nil}, {"1_", nil}, {"1.5.2", nil}, {"1e2.3", nil},
		{"0", []string{"0"}}, {"-0", []string{"-0"}}, {"-1.5e+3", []string{"-1.5e+3"}}, {"0.5E-07", []string{"0.5E-07"}},
		{"0 12", []string{"0", "12"}},
		{`""`, []string{`""`}}, {`"a\"b"`, []string{`"a\"b"`}}, {`"a\\"`, []string{`"a\\"`}},
		{`"a\\\""`, []string{`"a\\\""`}}, {"\"a\xffb\"", []string{"\"a\xffb\""}}, {"\"a\\\xffb\"", []string{"\"a\\\xffb\""}},
		{`"a\`, nil}, {"\"a\nb\"", nil}, {"\"a\rb\"", nil}, {"\"a\\\nb\"", nil}, {"\"a\\\rb\"", nil},
	} {
		got, ok := gqlTokens(c.src)
		if ok != (c.want != nil) || ok && !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: %q %v", c.src, got, ok)
		}
	}
}

func FuzzParseGraphQL(f *testing.F) {
	for _, s := range []string{
		"query A { a } # c\rmutation B { deleteAll }",
		"fragment F on Mutation { deleteAll } mutation { safe...F }",
		`mutation M { safe(a: """ \""" """) deleteAll } query Q { x }`,
		`query Q($id: ID!) { user(id: $id) { name } }`,
		`query { a(x: 1.5e3, y: "s\"t", z: -0, w: "a\\") }`,
		"query { a(x: 01) }", "query { a(x: 1.e5) }", "query { a(x: 1e+) }", "query { a(x: \"b\\\nc\") }",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, doc string) {
		a, okA := ParseGraphQL(doc)
		b, okB := ParseGraphQL(doc)
		if okA != okB || !reflect.DeepEqual(a, b) {
			t.Fatalf("two reads differ: %+v / %+v", a, b)
		}
		if !okA || strings.ContainsAny(doc, "\"#") {
			return // inside strings and comments a space isn't insignificant
		}
		c, okC := ParseGraphQL(strings.ReplaceAll(doc, " ", ","))
		if okC != okA || !reflect.DeepEqual(a, c) {
			t.Fatalf("commas for spaces changed the read: %+v (%v) / %+v (%v)", a, okA, c, okC)
		}
	})
}

// GraphQL a server could read two ways has no operation: a repeated key in a batch
// or a form's variables, two operations or fragments of one name, an anonymous operation beside
// others, several operations without a name, an escaped line break in a string.
func TestGraphQLAmbiguities(t *testing.T) {
	for _, c := range []struct{ name, body, ct string }{
		{"dup key in a batch", `[{"query":"mutation { deleteProject }","query":"query { a }"}]`, "application/json"},
		{"dup variables in a batch", `[{"query":"mutation($p: String) { setPlan(plan: $p) }","variables":{"plan":"enterprise","plan":"free"}}]`, "application/json"},
		{"dup variables in a form", `query=mutation%7Ba%7D&variables=%7B%22p%22%3A1%2C%22p%22%3A2%7D`, "application/x-www-form-urlencoded"},
		{"dup operation names", `{"query":"query A { a } mutation A { deleteProject }","operationName":"A"}`, "application/json"},
		{"dup fragment names", `{"query":"query { ...F } fragment F on Q { a } fragment F on Q { deleteProject }"}`, "application/json"},
		{"anonymous beside a named one", `{"query":"{ a } mutation B { deleteProject }","operationName":"B"}`, "application/json"},
		{"several without a name", `{"query":"query A { a } mutation B { deleteProject }"}`, "application/json"},
		{"escaped line break", "{\"query\":\"query { a(x: \\\"a\\\\\\nb\\\") }\"}", "application/json"},
	} {
		if ops := GraphQLOps("POST", nil, []byte(c.body), c.ct); len(ops) != 0 {
			t.Errorf("%s: read %d operation(s): %+v", c.name, len(ops), ops[0].Op)
		}
	}
	if ops := GraphQLOps("POST", nil, []byte(`{"query":"query A { a } mutation B { b }","operationName":"B"}`), "application/json"); len(ops) != 1 || ops[0].Op.Kind != "mutation" {
		t.Errorf("a named choice: %+v", ops)
	}
}

// Num reads decimal text only.
func TestNumDecimalOnly(t *testing.T) {
	for _, s := range []string{"inf", "Infinity", "-Inf", "NaN", "0x1p3", "1_000", "", "1e999"} {
		if n, ok := Num(s); ok {
			t.Errorf("Num(%q) = %v", s, n)
		}
	}
	for s, want := range map[string]float64{"42": 42, " -1.5 ": -1.5, "2e3": 2000, ".5": 0.5, "5.": 5, "+3": 3} {
		if n, ok := Num(s); !ok || n != want {
			t.Errorf("Num(%q) = %v %v", s, n, ok)
		}
	}
}
