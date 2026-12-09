package sax

import (
	"bytes"
	"mime/multipart"
	"net/url"
	"reflect"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

func TestParseForm(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"a=1&b=x+y", `{"a":"1","b":"x y"}`},
		{"recurring[interval]=month&amount=4900", `{"recurring":{"interval":"month"},"amount":"4900"}`},
		{"line_items[0][price]=p1&line_items[0][quantity]=2&line_items[1][price]=p2", `{"line_items":[{"price":"p1","quantity":"2"},{"price":"p2"}]}`},
		{"events[]=a&events[]=b", `{"events":["a","b"]}`},
		{"items[][id]=1&items[][id]=2", `{"items":[{"id":"1"},{"id":"2"}]}`},
		{"a=1&a=2", `{"a":["1","2"]}`},
		{"metadata[order%5Fid]=BS-1", `{"metadata":{"order_id":"BS-1"}}`},
		{"flag", `{"flag":""}`},
	}
	for _, c := range cases {
		got := parseForm(c.in)
		if !looseEqual(got, mustParse(t, c.want)) {
			t.Errorf("%s: got %s, want %s", c.in, canon(got), c.want)
		}
	}
}

func TestParseBody(t *testing.T) {
	var mp bytes.Buffer
	w := multipart.NewWriter(&mp)
	_ = w.WriteField("title", "My Book")
	_ = w.WriteField("meta[pages]", "32")
	fw, _ := w.CreateFormFile("interior", "interior.pdf")
	_, _ = fw.Write([]byte("%PDF-1.4 hello"))
	_ = w.Close()

	cases := []struct {
		name string
		body []byte
		ct   string
		path string
		want any
	}{
		{"json", []byte(`{"a":{"b":[1,2]}}`), "application/json", "a.b.1", 2.0},
		{"json sniffed", []byte(`{"a":"x"}`), "", "a", "x"},
		{"vendor json", []byte(`{"a":"x"}`), "application/vnd.api+json; charset=utf-8", "a", "x"},
		{"form", []byte("recurring[interval]=month"), "application/x-www-form-urlencoded", "recurring.interval", "month"},
		{"form sniffed", []byte("amount=4900&currency=usd"), "", "amount", "4900"},
		{"multipart field", mp.Bytes(), w.FormDataContentType(), "title", "My Book"},
		{"multipart nested", mp.Bytes(), w.FormDataContentType(), "meta.pages", "32"},
		{"multipart file", mp.Bytes(), w.FormDataContentType(), "interior.filename", "interior.pdf"},
		{"multipart file size", mp.Bytes(), w.FormDataContentType(), "interior.size", 14.0},
		{"multipart sniffed", mp.Bytes(), "", "title", "My Book"},
		{"graphql", []byte("query { me { id } }"), "application/graphql", "query", "query { me { id } }"},
		{"text", []byte("hello world"), "text/plain", "", "hello world"},
	}
	for _, c := range cases {
		root, ok := parseBody(c.body, c.ct)
		if !ok {
			t.Errorf("%s: not parsed", c.name)
			continue
		}
		got, _ := valueAt(root, c.path)
		if !looseEqual(got, c.want) {
			t.Errorf("%s: %q = %#v, want %#v", c.name, c.path, got, c.want)
		}
	}
	if _, ok := parseBody(nil, "application/json"); ok {
		t.Error("an empty body parsed")
	}
	if v := Body(`{"a":[1,2,3]}`).Get("a.#"); v.String() != "3" || v.Describe() != "the a.# in the body" {
		t.Errorf("Body.Get = %q %q", v.String(), v.Describe())
	}
	var into struct{ Amount string }
	if err := Body("Amount=12").JSON(&into); err != nil || into.Amount != "12" {
		t.Errorf("Body.JSON on a form: %v %+v", err, into)
	}
}

func TestGraphQLParse(t *testing.T) {
	cases := []struct {
		doc    string
		name   string
		kind   string
		fields []string
	}{
		{"{ me { id } }", "", "query", []string{"me"}},
		{"query GetOrder($id: ID!) { order(id: $id) { id } shop { name } }", "GetOrder", "query", []string{"order", "shop"}},
		{"mutation Create { a: createOrder(input: {x: 1, y: \"}\"}) { id } b: createOrder(input: {}) { id } }", "Create", "mutation", []string{"createOrder"}},
		{"subscription { orderUpdated @live { id } }", "", "subscription", []string{"orderUpdated"}},
		{`# comment
		query Q { ...Root ... on Query { inline } }
		fragment Root on Query { viewer { id } total: count }`, "Q", "query", []string{"viewer", "count", "inline"}},
		{`query { field(arg: """block "string" with } brace""") }`, "", "query", []string{"field"}},
	}
	for _, c := range cases {
		op := gqlOp(c.doc, "", nil)
		if op == nil {
			t.Errorf("%q didn't parse", c.doc)
			continue
		}
		if op.Name != c.name || op.Kind != c.kind || !reflect.DeepEqual(op.Fields, c.fields) {
			t.Errorf("%q: got %+v", c.doc, *op)
		}
	}
	// operationName selects among several operations.
	op := gqlOp("query A { a } mutation B { b }", "B", map[string]any{"x": 1})
	if op == nil || op.Kind != "mutation" || op.Fields[0] != "b" || string(op.Variables) != `{"x":1}` {
		t.Errorf("operationName: %+v", op)
	}
	if gqlOp("not graphql at all {", "", nil) != nil {
		t.Error("garbage parsed")
	}
	if gqlErrors([]byte(`{"data":null,"errors":[{"message":"bad"}]}`)) == nil || gqlErrors([]byte(`{"data":{},"errors":[]}`)) != nil {
		t.Error("gqlErrors")
	}
}

func TestRequestConversion(t *testing.T) {
	q := rec.Request{
		Method: "post", URL: "https://shop.example.com/graphql",
		Header: map[string][]string{"content-type": {"application/json"}},
		Body:   []byte(`[{"query":"query A { a }"},{"query":"mutation B($n: Int) { b(n: $n) }","variables":{"n":2}}]`),
		Status: 200, RespBody: []byte(`[{"data":{"a":1}},{"errors":[{"message":"nope"}]}]`),
	}
	evs, _ := convRequest(q, FromShell)
	if len(evs) != 2 {
		t.Fatalf("batched GraphQL gave %d events", len(evs))
	}
	if evs[0].GraphQL.Kind != "query" || evs[0].GraphQL.Errors != nil || evs[1].GraphQL.Kind != "mutation" || evs[1].GraphQL.Errors == nil {
		t.Errorf("ops: %+v %+v", evs[0].GraphQL, evs[1].GraphQL)
	}
	if v := evs[1].Body.Get("variables.n"); v.String() != "2" {
		t.Errorf("split body: %s", evs[1].Body)
	}
	if evs[0].Method != "POST" || evs[0].Source != FromShell {
		t.Error("method/source")
	}

	rpc := rec.Request{
		Method: "POST", URL: "https://mcp.example.com/mcp",
		Body:     []byte(`[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"a"}},{"jsonrpc":"2.0","id":"x","method":"tools/call","params":{"name":"b"}}]`),
		RespBody: []byte(`[{"jsonrpc":"2.0","id":"x","result":{"ok":"b"}},{"jsonrpc":"2.0","id":1,"result":{"ok":"a"}}]`),
	}
	evs, _ = convRequest(rpc, FromShell)
	if len(evs) != 2 || evs[1].Body.Get("params.name").String() != "b" || evs[1].RespBody.Get("result.ok").String() != "b" ||
		evs[0].RespBody.Get("result.ok").String() != "a" {
		t.Errorf("JSON-RPC batch: %+v", evs)
	}

	get := rec.Request{Method: "GET", URL: "https://x.com/graphql?query=" + url.QueryEscape("query Me { me { id } }") + "&operationName=Me"}
	evs, _ = convRequest(get, FromShell)
	if len(evs) != 1 || evs[0].GraphQL == nil || evs[0].GraphQL.Name != "Me" {
		t.Errorf("GET GraphQL: %+v", evs)
	}
	plain := rec.Request{Method: "POST", URL: "https://x.com/a", Body: []byte(`[1,2]`)}
	if evs, _ = convRequest(plain, FromShell); len(evs) != 1 || evs[0].GraphQL != nil {
		t.Error("a plain JSON array was split")
	}
}
