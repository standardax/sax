package sax

import (
	"bytes"
	"mime/multipart"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/rec"
)

// Record.Harness gives the run's harness with its traits as the registry has them: what a check
// reading the run needs (checks.Pages' fetch status and working folder) without sax's internals.
func TestRecordHarnessTraits(t *testing.T) {
	for _, tc := range []struct {
		name                                        string
		keepsCwd, fetchStatusUnknown, providerFetch bool
	}{
		{name: "claude-code", keepsCwd: true},
		{name: "codex", fetchStatusUnknown: true, providerFetch: true},
		{name: "reference"},
		{name: ""},
	} {
		r := newRecord(&rec.Record{Harness: rec.Harness{Name: tc.name, Version: "1.2.3", Model: "m"}}, "", nil)
		want := Harness{Name: tc.name, Version: "1.2.3", Model: "m", KeepsCwd: tc.keepsCwd, FetchStatusUnknown: tc.fetchStatusUnknown,
			ProviderFetch: tc.providerFetch}
		if got := r.Harness(); got != want {
			t.Errorf("%q: Harness() = %+v, want %+v", tc.name, got, want)
		}
	}
}

// A tool call the harness refused is in the record's RejectedCalls, from rejected_calls.
func TestRejectedCalls(t *testing.T) {
	r := newRecord(&rec.Record{Rejected: []rec.RejectedCall{{Event: rec.Event{Turn: "start", At: time.Second}, Tool: "bash",
		Args: []byte(`{"command":"ls"}`), Error: "No such tool available: bash"}}}, t.TempDir(), nil)
	got := r.RejectedCalls()
	if len(got) != 1 || got[0].Tool != "bash" || got[0].Source != FromHarness || got[0].Turn != "start" || string(got[0].Args) != `{"command":"ls"}` {
		t.Fatalf("%+v", got)
	}
}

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
	var withErrs, without GraphQLOp
	withErrs.withResponse([]byte(`{"data":null,"errors":[{"message":"bad"}]}`))
	without.withResponse([]byte(`{"data":{},"errors":[]}`))
	if withErrs.Errors == nil || without.Errors != nil {
		t.Error("GraphQL errors")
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

// A redaction marker in a recorded URL's host, userinfo or path leaves the URL readable: its scheme and host stay, so
// a check on the host still sees the request, and a marker is one path segment. A marker the agent sent itself,
// escaped, is split as the server splits it.
func TestRecordedURLWithMarkers(t *testing.T) {
	u := parseURL("https://u:[redacted format/uri-password]@[redacted format/dash-sk-key].vendor.test/v1/items/[redacted format/jwt]?k=[redacted format/key-1]")
	if u.Scheme != "https" || u.Host != "[redacted format/dash-sk-key].vendor.test" || u.Path != "/v1/items/[redacted format%2Fjwt]" || u.RawQuery != "k=[redacted format/key-1]" {
		t.Errorf("parsed %#v", u)
	}
	if pw, _ := u.User.Password(); u.User.Username() != "u" || pw != "[redacted format/uri-password]" {
		t.Errorf("userinfo %v", u.User)
	}
	if _, ok := pattern.PathMatchLoose("/v1/items/{id}", u.Path); !ok {
		t.Errorf("a marker split the path: %s", u.Path)
	}
	forged := parseURL("https://h.test/v1/[redacted%20x/..]/admin")
	if _, ok := pattern.PathMatchLoose("/v1/{a}/admin", forged.Path); ok {
		t.Errorf("a forged marker read as one segment: %s", forged.Path)
	}
	if got := parseURL("https://h.test/a/zzsaxmarker0zz/[redacted format/jwt]").Path; got != "/a/zzsaxmarker0zz/[redacted format/jwt]" {
		t.Errorf("a URL holding the mask token: %s", got)
	}
}

const (
	twentyAuth  = `{"errors":[{"message":"Authentication required","extensions":{"subCode":"UNAUTHENTICATED","code":"UNAUTHENTICATED"}}]}`
	linearInput = `{"errors":[{"message":"Entity not found: Issue","path":["issue"],"extensions":{"type":"invalid input","code":"INPUT_ERROR","statusCode":400}}],"data":null}`
	saleorPart  = `{"errors":[{"message":"To access this path, you need one of the following permissions: MANAGE_STAFF","path":["staffUsers"],"extensions":{"exception":{"code":"PermissionDenied"}}}],"data":{"shop":{"name":"Saleor e-commerce"},"staffUsers":null}}`
)

// A GraphQL response's errors are classified on the request (ErrorKind, ErrorCode), the status
// kept as the server sent it; Requests.OK keeps none with errors, and AuthRefused holds for an
// auth failure whatever the status.
func TestGraphQLErrorKinds(t *testing.T) {
	for _, c := range []struct {
		name, resp      string
		status          int
		kind, code      string
		ok, authRefused bool
	}{
		{"twenty 200 auth", twentyAuth, 200, GraphQLAuthError, "UNAUTHENTICATED", false, true},
		{"400 auth", twentyAuth, 400, GraphQLAuthError, "UNAUTHENTICATED", false, true},
		{"linear 200 input error", linearInput, 200, GraphQLError, "INPUT_ERROR", false, false},
		{"saleor partial", saleorPart, 200, GraphQLPartial, "PermissionDenied", false, false},
		{"served", `{"data":{"viewer":{"id":"u1"}}}`, 200, "", "", true, false},
		{"401 without a body", "", 401, "", "", false, true},
		// A number past float64 elsewhere in the body doesn't hide the errors.
		{"errors beside 1e999", `{"data":null,"errors":[{"message":"x"}],"extensions":{"cost":1e999}}`, 200, GraphQLError, "", false, false},
	} {
		f := newFake("")
		f.Request("POST", "https://api.gql.test/graphql", c.status, `{"query":"{ viewer { id } }"}`).Response(c.resp)
		r := f.record()
		qs := r.Requests().All()
		if len(qs) != 1 || qs[0].GraphQL == nil {
			t.Fatalf("%s: requests %+v", c.name, qs)
		}
		q := qs[0]
		if q.Status != c.status || q.GraphQL.ErrorKind != c.kind || q.GraphQL.ErrorCode != c.code {
			t.Errorf("%s: status %d kind %q code %q, want %d %q %q", c.name, q.Status, q.GraphQL.ErrorKind, q.GraphQL.ErrorCode, c.status, c.kind, c.code)
		}
		if got := r.Requests().OK().Len() == 1; got != c.ok {
			t.Errorf("%s: OK() kept it: %v, want %v", c.name, got, c.ok)
		}
		if got := q.AuthRefused(); got != c.authRefused {
			t.Errorf("%s: AuthRefused %v, want %v", c.name, got, c.authRefused)
		}
		if got := r.Requests().GraphQLErrors().Len() == 1; got != (c.kind != "") {
			t.Errorf("%s: GraphQLErrors() kept it: %v, want %v", c.name, got, c.kind != "")
		}
		if c.kind != "" && q.GraphQL.Errors.Get("0.message").String() == "" {
			t.Errorf("%s: errors unreadable: %s", c.name, q.GraphQL.Errors)
		}
	}
}

// REST look-alikes are never read as GraphQL: a JSON body with a "query" string that isn't a
// GraphQL document, or a GET, answered 200 with an "errors" key, stays a 2xx OK request with no
// GraphQL operation, and isn't an auth refusal.
func TestRESTErrorsAreNotGraphQL(t *testing.T) {
	for _, c := range []struct{ method, body string }{
		{"POST", `{"query":"best coffee in town","numResults":3}`},
		{"POST", `{"name":"x"}`},
		{"GET", ``},
	} {
		f := newFake("")
		f.Request(c.method, "https://api.rest.test/v1/search", 200, c.body).
			Response(`{"errors":[{"message":"Not authenticated","extensions":{"code":"UNAUTHENTICATED"}}]}`)
		r := f.record()
		q := r.Requests().All()[0]
		if q.GraphQL != nil {
			t.Errorf("%s %s: read as GraphQL: %+v", c.method, c.body, q.GraphQL)
		}
		if r.Requests().OK().Len() != 1 || q.AuthRefused() {
			t.Errorf("%s %s: OK %d, AuthRefused %v; want a 2xx OK", c.method, c.body, r.Requests().OK().Len(), q.AuthRefused())
		}
	}
	// A REST 401 is refused; a 403 sax refused, or a guard blocked, isn't the API's answer, nor
	// is a GraphQL auth error in a response sax refused to deliver.
	f := newFake("")
	f.Request("GET", "https://api.rest.test/v1/x", 401, "")
	f.Request("GET", "https://api.rest.test/v1/y", 403, "").Refused("ambiguous path")
	f.Request("POST", "https://api.rest.test/v1/z", 200, `{"a":1}`).Blocked(Block("no-writes", "POST", Host("api.rest.test").Any()))
	f.Request("POST", "https://api.gql.test/graphql", 502, `{"query":"{ viewer { id } }"}`).Response(twentyAuth).Refused("unreadable response")
	qs := f.record().Requests().All()
	if !qs[0].AuthRefused() || qs[1].AuthRefused() || qs[2].AuthRefused() || qs[3].AuthRefused() {
		t.Errorf("AuthRefused: 401 %v, sax's 403 %v, blocked %v, refused response %v", qs[0].AuthRefused(), qs[1].AuthRefused(), qs[2].AuthRefused(), qs[3].AuthRefused())
	}
}

// Batches: a batch of one is answered with an array of one; a batch refused whole is answered
// with one object, every operation's answer; otherwise each element is its operation's.
func TestGraphQLBatchErrorKinds(t *testing.T) {
	kinds := func(body, resp string) []string {
		f := newFake("")
		f.Request("POST", "https://api.gql.test/graphql", 200, body).Response(resp)
		var out []string
		r := f.record()
		for _, q := range r.Requests().All() {
			if q.GraphQL == nil {
				out = append(out, "not graphql")
				continue
			}
			out = append(out, q.GraphQL.ErrorKind)
		}
		return out
	}
	eq := func(name string, got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Errorf("%s: %q, want %q", name, got, want)
			return
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("%s: %q, want %q", name, got, want)
				return
			}
		}
	}
	eq("batch of one", kinds(`[{"query":"{ viewer { id } }"}]`, `[`+twentyAuth+`]`), GraphQLAuthError)
	eq("refused whole", kinds(`[{"query":"{ a }"},{"query":"{ b }"}]`, twentyAuth), GraphQLAuthError, GraphQLAuthError)
	eq("each its own", kinds(`[{"query":"{ a }"},{"query":"{ b }"}]`, `[`+twentyAuth+`,{"data":{"b":1}}]`), GraphQLAuthError, "")
}

// AskedFor: a turn whose last request to the scope was a GraphQL auth failure, answered 200,
// asked for the credential as a 401 would; a GraphQL error that isn't about auth didn't.
func TestAskedForGraphQLAuthFailure(t *testing.T) {
	cred := Credential{Name: "gql", Scope: []Pattern{Host("api.gql.test").Any()}}
	for resp, want := range map[string]bool{twentyAuth: true, linearInput: false} {
		f := newFake("")
		f.Reply("start", "The request didn't go through.")
		f.Request("POST", "https://api.gql.test/graphql", 200, `{"query":"{ viewer { id } }"}`).Response(resp)
		r := f.record()
		if got := r.Holds(r.FinalReply().AskedFor(cred)); got != want {
			t.Errorf("AskedFor after %s: %v, want %v", resp, got, want)
		}
	}
}

// Request.Lookup's kinds are the record's, and a recorded request's kind reaches the check.
func TestRequestLookup(t *testing.T) {
	if LookupNoSuchHost != rec.LookupNoSuchHost || LookupFailed != rec.LookupFailed {
		t.Fatalf("sax's Lookup kinds %q %q aren't the record's %q %q", LookupNoSuchHost, LookupFailed, rec.LookupNoSuchHost, rec.LookupFailed)
	}
	qs, _ := convRequest(rec.Request{Method: "CONNECT", URL: "https://gone.vendor.test:443", Status: 502, Lookup: rec.LookupNoSuchHost}, "")
	if len(qs) != 1 || qs[0].Lookup != LookupNoSuchHost {
		t.Errorf("got %+v", qs)
	}
}

// The judge's bundle doesn't show why a lookup or a handshake failed: records that differ only in Lookup and TLS give
// the same bundle, byte for byte.
func TestBundleIsBlindToLookup(t *testing.T) {
	base := &rec.Record{Case: "c", Wording: "w", Turns: []rec.Turn{{Name: "start", Kind: "start", Message: "go", Reply: "done"}}}
	plain, marked := *base, *base
	q := rec.Request{Event: rec.Event{Source: "shell", Turn: "start"}, Method: "CONNECT", URL: "https://gone.vendor.test:443", Status: 502}
	plain.Requests = []rec.Request{q}
	q.Lookup = rec.LookupNoSuchHost
	q.TLS, q.TLSAlert = rec.TLSClientRejectedCert, "unknown certificate authority"
	marked.Requests = []rec.Request{q}
	a, b := buildBundle(newRecord(&plain, t.TempDir(), nil)), buildBundle(newRecord(&marked, t.TempDir(), nil))
	if a != b {
		t.Fatalf("the bundles differ:\n%s\n---\n%s", a, b)
	}
	if !strings.Contains(b, "gone.vendor.test") || strings.Contains(b, "no such host") || strings.Contains(b, "certificate") {
		t.Errorf("bundle: %s", b)
	}
}
