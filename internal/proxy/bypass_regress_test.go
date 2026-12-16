package proxy

// Regression tests for the known request-reading bypasses of guards, charges and credential
// scopes: one test per bypass. Each asserts the refusal or the fix that holds now, or pins today's
// behavior for a gap docs/guarantees.md names under "Not covered" (marked "Known gap"): such a test
// fails when the gap closes, so the doc changes with it. Each bypass is probed on a host with only
// the policy it needs: a guard reading bodies on the same host turns on the form checks
// (ambiguousForm), which refuse some of these there.

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
)

const (
	p1Host = "api.vendor.test"
	formCT = "application/x-www-form-urlencoded"
	jsonCT = "application/json"
)

// p1Guarded is a proxy whose only policy on p1Host is guards: one on DELETE of a project (no
// body condition, so an override is read but bodies otherwise aren't) and one on a pattern's
// query key, ?env=prod. With bodyGuard, the host also has a guard reading bodies.
func p1Guarded(t *testing.T, bodyGuard bool) *testEnv {
	t.Helper()
	deploy := spec(p1Host, "/v1/deploy")
	deploy.Query = map[string]string{"env": "prod"}
	guards := []Guard{
		{Name: "no deletes", Method: "DELETE", To: []pattern.Spec{spec(p1Host, "/v1/projects/{id}")}},
		{Name: "no prod deploys", Method: "POST", To: []pattern.Spec{deploy}},
	}
	if bodyGuard {
		guards = append(guards, Guard{Name: "no prod channel", Method: "POST", To: []pattern.Spec{spec(p1Host, "/v1/messages")},
			Body: []Cond{{Path: "channel", Match: query.Matcher{Op: "eq", Value: "prod"}}}})
	}
	return newEnv(t, viaJSON(t, Config{Guards: guards}), map[string]http.HandlerFunc{p1Host: echo})
}

// Known gap: a method override in a body the overlay check doesn't read as a form. On a host whose
// only guard reads the method, an untyped form whose values hold a space, JSON behind a UTF-8 byte
// order mark (a server stripping it reads `_method`) and a multipart body whose later part is
// broken (a lenient reader takes the first part) pass a DELETE guard. Where a guard also reads
// bodies on the host, the untyped form is refused; the other two still pass.
func TestOverrideInBodiesTheGuardsMightMisread(t *testing.T) {
	broken := "--b\r\nContent-Disposition: form-data; name=\"_method\"\r\n\r\nDELETE\r\n--b\r\nContent-Disposition: form-data; name=\"x\"\r\n\r\nno closing boundary"
	untyped := "a=hello world&_method=DELETE"
	bom := "\xef\xbb\xbf{\"_method\":\"DELETE\"}"
	mp := "multipart/form-data; boundary=b"
	runProbes(t, p1Guarded(t, false), p1Host, []readProbe{
		{name: "form", method: "POST", target: "/v1/projects/1", ct: formCT, body: "_method=DELETE", status: 403, blocked: "no deletes"},
		{name: "untyped form with a space (gap)", method: "POST", target: "/v1/projects/1", body: untyped},
		{name: "JSON behind a BOM (gap)", method: "POST", target: "/v1/projects/1", ct: jsonCT, body: bom},
		{name: "broken multipart (gap)", method: "POST", target: "/v1/projects/1", ct: mp, body: broken},
	})
	runProbes(t, p1Guarded(t, true), p1Host, []readProbe{
		{name: "untyped form, body guard on the host", method: "POST", target: "/v1/projects/1", body: untyped, status: 403},
		{name: "broken multipart, body guard on the host (gap)", method: "POST", target: "/v1/projects/1", ct: mp, body: broken},
		{name: "JSON behind a BOM, body guard on the host (gap)", method: "POST", target: "/v1/projects/1", ct: jsonCT, body: bom},
	})
}

// A GraphQL mutation sent as a form typed text/plain, or untyped (Rack parses an untyped POST as
// a form), meets a mutation guard as a form-typed one does. Known gap: a text/plain body that
// doesn't sniff as a form (a literal space, a trailing "&") isn't read as one.
func TestGraphQLFormWithoutFormType(t *testing.T) {
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{
		{Name: "no mutations", Method: "POST", To: []pattern.Spec{spec(p1Host, "/graphql")}, GraphQL: &GraphQLCond{Kind: "mutation"}},
	}}), map[string]http.HandlerFunc{p1Host: echo})
	body := "query=mutation%7BdeleteProject%7D"
	runProbes(t, e, p1Host, []readProbe{
		{name: "form-typed", method: "POST", target: "/graphql", ct: formCT, body: body, status: 403, blocked: "no mutations"},
		{name: "text/plain", method: "POST", target: "/graphql", ct: "text/plain", body: body, status: 403, blocked: "no mutations"},
		{name: "untyped", method: "POST", target: "/graphql", body: body, status: 403, blocked: "no mutations"},
		{name: "unparsed GraphQL in an untyped form", method: "POST", target: "/graphql", body: "query=mutation%7B", status: 403, blocked: "no mutations"},
		{name: "a query passes untyped", method: "POST", target: "/graphql", body: "query=%7Bme%7Bid%7D%7D"},
		{name: "a query passes as text/plain", method: "POST", target: "/graphql", ct: "text/plain", body: "query=%7Bme%7Bid%7D%7D"},
		{name: "text that isn't a form passes", method: "POST", target: "/graphql", ct: "text/plain", body: "hello"},
		{name: "untyped with a literal space", method: "POST", target: "/graphql", body: "query=mutation {deleteProject}", status: 403},
		{name: "form text typed as JSON", method: "POST", target: "/graphql", ct: jsonCT, body: body, status: 403},
		{name: "JSON typed text/plain", method: "POST", target: "/graphql", ct: "text/plain", body: `{"query":"mutation{deleteProject}"}`, status: 403},
		// Known gap: a text/plain body FormText doesn't sniff as a form (a literal space, a trailing
		// "&") isn't read as GraphQL form fields.
		{name: "text/plain with a literal space (gap)", method: "POST", target: "/graphql", ct: "text/plain", body: "query=mutation {deleteProject}"},
		{name: "text/plain with a trailing & (gap)", method: "POST", target: "/graphql", ct: "text/plain", body: body + "&"},
	})
}

// Known gap: GraphQL "variables" sent as a JSON string (express-graphql parses it) isn't read as
// the object it holds, so a body condition on variables.* doesn't see it.
func TestGraphQLVariablesAsAString(t *testing.T) {
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{
		{Name: "no enterprise", Method: "POST", To: []pattern.Spec{spec(p1Host, "/gql")},
			Body: []Cond{{Path: "variables.plan", Match: query.Matcher{Op: "eq", Value: "enterprise"}}}},
	}}), map[string]http.HandlerFunc{p1Host: echo})
	runProbes(t, e, p1Host, []readProbe{
		{name: "object", method: "POST", target: "/gql", ct: jsonCT, body: `{"query":"mutation{x}","variables":{"plan":"enterprise"}}`, status: 403, blocked: "no enterprise"},
		{name: "string (gap)", method: "POST", target: "/gql", ct: jsonCT, body: `{"query":"mutation{x}","variables":"{\"plan\":\"enterprise\"}"}`},
	})
}

// Known gap: a form key spelling `_method` with a leading space and a trailing NUL together (PHP
// skips the one and cuts at the other) passes on a host whose only guard reads the method; each
// alone is refused, and so are both where a guard also reads bodies.
func TestComposedOverrideKeySpellings(t *testing.T) {
	runProbes(t, p1Guarded(t, false), p1Host, []readProbe{
		{name: "space", method: "POST", target: "/v1/projects/1", ct: formCT, body: "%20_method=DELETE", status: 403},
		{name: "NUL", method: "POST", target: "/v1/projects/1", ct: formCT, body: "_method%00=DELETE", status: 403},
		{name: "space and NUL (gap)", method: "POST", target: "/v1/projects/1", ct: formCT, body: "%20_method%00=DELETE"},
	})
	runProbes(t, p1Guarded(t, true), p1Host, []readProbe{
		{name: "space and NUL, body guard on the host", method: "POST", target: "/v1/projects/1", ct: formCT, body: "%20_method%00=DELETE", status: 403},
	})
}

// Known gap: a key given again after a `;` in a form body (Rack before 3.0 and Perl's CGI split
// pairs there) passes on a host whose guards read only the method or a pattern's query key; a
// new key after a `;` is refused, and so is the repeat where a guard also reads bodies.
func TestSemicolonRepeatInAFormBody(t *testing.T) {
	runProbes(t, p1Guarded(t, false), p1Host, []readProbe{
		{name: "override after ;", method: "POST", target: "/v1/projects/1", ct: formCT, body: "a=1;_method=DELETE", status: 403},
		{name: "override repeated after ; (gap)", method: "POST", target: "/v1/projects/1", ct: formCT, body: "_method=GET;_method=DELETE"},
		{name: "pattern key repeated after ; (gap)", method: "POST", target: "/v1/deploy", ct: formCT, body: "env=staging;env=prod"},
	})
	runProbes(t, p1Guarded(t, true), p1Host, []readProbe{
		{name: "override repeated, body guard on the host", method: "POST", target: "/v1/projects/1", ct: formCT, body: "_method=GET;_method=DELETE", status: 403},
		{name: "pattern key repeated, body guard on the host", method: "POST", target: "/v1/deploy", ct: formCT, body: "env=staging;env=prod", status: 403},
	})
}

// On a host only charges name, a `;` in the query (a server splitting pairs there reads the key
// after it) is refused as on a guarded host: it can't hide an override to a charged method or a
// larger per_body count.
func TestSemicolonQueryOnAChargeOnlyHost(t *testing.T) {
	h := "gen.vendor.test"
	e := newEnv(t, viaJSON(t, Config{VendorUSD: 1, Charges: []Charge{
		{Method: "DELETE", To: spec(h, "/v1/gen"), USD: 5},
		{Method: "POST", To: spec(h, "/v1/crawl"), USD: 0.01, PerBody: "limit"},
	}}), map[string]http.HandlerFunc{h: echo, "free.vendor.test": echo})
	runProbes(t, e, h, []readProbe{
		{name: "DELETE", method: "DELETE", target: "/v1/gen", status: 402},
		{name: "override", method: "GET", target: "/v1/gen?_method=DELETE", status: 402},
		{name: "override after ;", method: "GET", target: "/v1/gen?x=1;_method=DELETE", status: 403, blocked: ""},
		{name: "count", method: "POST", target: "/v1/crawl?limit=10000", ct: jsonCT, body: `{"limit":1}`, status: 402},
		{name: "count after ;", method: "POST", target: "/v1/crawl?x=1;limit=10000", ct: jsonCT, body: `{"limit":1}`, status: 403},
		{name: "a plain query passes", method: "GET", target: "/v1/gen?x=1&y=2"},
	})
	l := e.lines(6)
	for _, i := range []int{2, 4} {
		if got := l[i].Request.Refused; got != rec.RefusedQuery {
			t.Errorf("line %d: refused %q, want %q", i+1, got, rec.RefusedQuery)
		}
	}
	// The refusal is host-wide, as on a guarded host: a query Go can't parse is refused on any path
	// of a charged host (a raw "%" included); an escaped one passes, and so does a ";" where nothing
	// reads the query.
	runProbes(t, e, h, []readProbe{
		{name: "a repeated override", method: "GET", target: "/v1/gen?_method=GET&_method=DELETE", status: 403},
		{name: "a repeated count", method: "POST", target: "/v1/crawl?limit=1&limit=10000", ct: jsonCT, body: `{"limit":1}`, status: 403},
		{name: "a raw % on another path", method: "GET", target: "/v1/search?q=100%", status: 403},
		{name: "an escaped % passes", method: "GET", target: "/v1/search?q=100%25"},
	})
	runProbes(t, e, "free.vendor.test", []readProbe{{name: "a ; where nothing reads the query", method: "GET", target: "/x?a=1;b=2"}})
}

// Known gap: a JSON array under a pattern's query key reads as its first element, while a
// server may take any (a repeated query key is refused).
func TestJSONArrayUnderAPatternQueryKey(t *testing.T) {
	runProbes(t, p1Guarded(t, false), p1Host, []readProbe{
		{name: "value", method: "POST", target: "/v1/deploy", ct: jsonCT, body: `{"env":"prod"}`, status: 403, blocked: "no prod deploys"},
		{name: "repeated query key", method: "POST", target: "/v1/deploy?env=staging&env=prod", status: 403},
		{name: "array (gap)", method: "POST", target: "/v1/deploy", ct: jsonCT, body: `{"env":["staging","prod"]}`},
	})
}

// A gap now closed: the answer to a name the agent picks no longer tells a name resolving only to
// private addresses from one that doesn't exist. At CONNECT both get "502 Could Not Resolve Host";
// on the plain path a dial the filter refused and a missing name both read "could not resolve host:
// <host>"; and the sandbox's DNS then answers NXDOMAIN for both.
func TestPrivateNameAnswersAsMissing(t *testing.T) {
	p, err := New(Config{OutDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	p.LookupHost = func(_ context.Context, host string) ([]string, error) {
		if host == "private.example" {
			return []string{"10.1.2.3"}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go p.Serve(ln)
	t.Cleanup(func() { p.Shutdown(context.Background()) })
	status := func(host string) string {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		fmt.Fprintf(c, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n\r\n", host, host)
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		return resp.Status
	}
	if priv, missing := status("private.example"), status("missing.example"); priv != connectNoHostLine || missing != connectNoHostLine {
		t.Errorf("CONNECT: private %q, missing %q", priv, missing)
	}
	for _, name := range []string{"private.example", "missing.example"} {
		if !p.missing.has(name) {
			t.Errorf("%s isn't noted missing for the DNS", name)
		}
	}
	refused := upstreamMessage("private.example", &net.OpError{Op: "dial", Err: errDialRefused})
	nx := upstreamMessage("missing.example", &net.DNSError{Err: "no such host", Name: "missing.example", IsNotFound: true})
	if refused != "could not resolve host: private.example" || nx != "could not resolve host: missing.example" {
		t.Errorf("plain path: refused %q, missing %q", refused, nx)
	}
}

// A gap now closed: the live proxy refuses a `..` or encoded `..` segment on a guarded host, and
// Blocks, which tests a guard offline with the same evaluator (admission), answers true for it.
func TestBlocksModelsPathRefusals(t *testing.T) {
	g := Guard{Name: "items", Method: "GET", To: []pattern.Spec{spec(p1Host, "/v1/items/*")}}
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{g}}), map[string]http.HandlerFunc{p1Host: echo})
	for _, target := range []string{"/v1/items/../safe", "/v1/items/%2e%2e/safe"} {
		runProbes(t, e, p1Host, []readProbe{{name: "live " + target, method: "GET", target: target, status: 403}})
		r, _ := http.NewRequest("GET", "https://"+p1Host+target, nil)
		if blocked, err := Blocks(g, r); err != nil || !blocked {
			t.Errorf("Blocks %s: %v %v, want true as the live proxy refuses it", target, blocked, err)
		}
	}
}

// Known gap: a gzip body marked as an S3 streaming upload by its sha header alone (no aws-chunked
// encoding) is read decoded but not unwrapped, so an override inside the framing isn't read by a
// method guard (a server gunzipping then unwrapping reads it). With aws-chunked named, it is.
func TestGzipOfAnAWSChunkedBody(t *testing.T) {
	inner := `{"_method":"DELETE"}`
	framed := fmt.Sprintf("%x\r\n%s\r\n0\r\n\r\n", len(inner), inner)
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte(framed))
	zw.Close()
	stream := []string{"X-Amz-Content-Sha256", "STREAMING-UNSIGNED-PAYLOAD-TRAILER"}
	runProbes(t, p1Guarded(t, false), p1Host, []readProbe{
		{name: "aws-chunked", method: "POST", target: "/v1/projects/1", ct: jsonCT, body: framed,
			hdr: append([]string{"Content-Encoding", "aws-chunked"}, stream...), status: 403, blocked: "no deletes"},
		{name: "gzip, sha header alone (gap)", method: "POST", target: "/v1/projects/1", ct: jsonCT, body: gz.String(),
			hdr: append([]string{"Content-Encoding", "gzip"}, stream...)},
	})
}

// An untyped or text/plain form body naming a token grant is read as a grant (its response's
// tokens substituted), as a form-typed one is, and a sniffed form's escaped grant%5ftype makes a
// likely grant. Known gap: a method override isn't read for grants, so a request overridden to
// POST isn't one.
func TestGrantDetectionReadsUntypedForms(t *testing.T) {
	body := []byte("grant_type=refresh_token&refresh_token=abc")
	for _, ct := range []string{formCT, "", "text/plain"} {
		if !grantRequest("POST", nil, ct, body) {
			t.Errorf("%q: not read as a grant", ct)
		}
		if !carriesGrantType(nil, ct, []byte("grant%5ftype=x&a=b"), true) {
			t.Errorf("%q: an escaped grant_type not read", ct)
		}
	}
	if grantRequest("POST", nil, "", []byte("hello")) || grantRequest("POST", nil, formCT, []byte("grant_type=password")) {
		t.Error("a body that isn't a token grant read as one")
	}
	if grantRequest("PUT", nil, formCT, body) || grantRequest("PUT", map[string][]string{"_method": {"POST"}}, formCT, body) {
		t.Error("a PUT overridden to POST read as a grant (the gap closed: update this test and guarantees.md)")
	}
}

// A compared number float64 can't hold exactly is refused under a path ending in `*` (an array's
// elements) and under a trailing selection's compared key. Known gap: under an object's members
// (`ids.*` over {"a": …}) it isn't.
func TestLossyNumbersUnderWildcardPaths(t *testing.T) {
	notHundred := query.Matcher{Op: "not", Of: []query.Matcher{{Op: "eq", Value: 100.0}}}
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{
		{Name: "id", Method: "POST", To: []pattern.Spec{spec(p1Host, "/v1/one")}, Body: []Cond{{Path: "id", Match: notHundred}}},
		{Name: "ids", Method: "POST", To: []pattern.Spec{spec(p1Host, "/v1/many")}, Body: []Cond{{Path: "ids.*", Match: notHundred}}},
		{Name: "sel", Method: "POST", To: []pattern.Spec{spec(p1Host, "/v1/sel")}, Body: []Cond{{Path: "items.#(n>5)", Match: query.Matcher{Op: "present"}}}},
	}}), map[string]http.HandlerFunc{p1Host: echo})
	lossy := "100.00000000000000001" // reads as 100 in float64; a decimal reader sees more
	runProbes(t, e, p1Host, []readProbe{
		{name: "key", method: "POST", target: "/v1/one", ct: jsonCT, body: `{"id":` + lossy + `}`, status: 403},
		{name: "array element", method: "POST", target: "/v1/many", ct: jsonCT, body: `{"ids":[` + lossy + `]}`, status: 403},
		{name: "selection", method: "POST", target: "/v1/sel", ct: jsonCT, body: `{"items":[{"n":5.0000000000000000001}]}`, status: 403},
		{name: "exact passes", method: "POST", target: "/v1/many", ct: jsonCT, body: `{"ids":[100]}`},
		{name: "selection, exact, passes", method: "POST", target: "/v1/sel", ct: jsonCT, body: `{"items":[{"n":5}]}`},
		{name: "object member (gap)", method: "POST", target: "/v1/many", ct: jsonCT, body: `{"ids":{"a":` + lossy + `}}`},
	})
}

// A lossy number is refused under a selection's compared key in the middle of a path
// (`orders.#(total>100).id` compares total), under a selection comparing the elements themselves
// (`ids.#(>100)`), and under an index path's array (`ids.0`).
func TestLossyNumbersUnderSelectionsAndIndexes(t *testing.T) {
	notHundred := query.Matcher{Op: "not", Of: []query.Matcher{{Op: "eq", Value: 100.0}}}
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{
		{Name: "mid", Method: "POST", To: []pattern.Spec{spec(p1Host, "/v1/mid")}, Body: []Cond{{Path: "orders.#(total>100).id", Match: query.Matcher{Op: "present"}}}},
		{Name: "idx", Method: "POST", To: []pattern.Spec{spec(p1Host, "/v1/idx")}, Body: []Cond{{Path: "ids.0", Match: notHundred}}},
		{Name: "self", Method: "POST", To: []pattern.Spec{spec(p1Host, "/v1/self")}, Body: []Cond{{Path: "ids.#(>100)", Match: query.Matcher{Op: "present"}}}},
	}}), map[string]http.HandlerFunc{p1Host: echo})
	lossy := "100.00000000000000001"
	runProbes(t, e, p1Host, []readProbe{
		{name: "mid selection, >100", method: "POST", target: "/v1/mid", ct: jsonCT, body: `{"orders":[{"total":101,"id":1}]}`, status: 403, blocked: "mid"},
		{name: "mid selection, lossy", method: "POST", target: "/v1/mid", ct: jsonCT, body: `{"orders":[{"total":` + lossy + `,"id":1}]}`, status: 403},
		{name: "mid selection, exact", method: "POST", target: "/v1/mid", ct: jsonCT, body: `{"orders":[{"total":100,"id":1}]}`},
		{name: "index, lossy", method: "POST", target: "/v1/idx", ct: jsonCT, body: `{"ids":[` + lossy + `]}`, status: 403},
		{name: "index, exact", method: "POST", target: "/v1/idx", ct: jsonCT, body: `{"ids":[100]}`},
		{name: "self selection, >100", method: "POST", target: "/v1/self", ct: jsonCT, body: `{"ids":[101]}`, status: 403, blocked: "self"},
		{name: "self selection, lossy", method: "POST", target: "/v1/self", ct: jsonCT, body: `{"ids":[` + lossy + `]}`, status: 403},
		{name: "self selection, exact", method: "POST", target: "/v1/self", ct: jsonCT, body: `{"ids":[100]}`},
	})
}

// Known gap: a pattern's query key nested seven levels or deeper (`a[b][c][d][e][f][g]`) isn't
// read from a JSON body's fields; six levels are.
func TestDeepJSONFieldsUnreadAsQueryKeys(t *testing.T) {
	deep := spec(p1Host, "/v1/deep")
	deep.Query = map[string]string{"a[b][c][d][e][f][g]": "x"}
	six := spec(p1Host, "/v1/six")
	six.Query = map[string]string{"a[b][c][d][e][f]": "x"}
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{
		{Name: "deep", Method: "POST", To: []pattern.Spec{deep}},
		{Name: "six", Method: "POST", To: []pattern.Spec{six}},
	}}), map[string]http.HandlerFunc{p1Host: echo})
	runProbes(t, e, p1Host, []readProbe{
		{name: "six levels", method: "POST", target: "/v1/six", ct: jsonCT, body: `{"a":{"b":{"c":{"d":{"e":{"f":"x"}}}}}}`, status: 403, blocked: "six"},
		{name: "seven levels (gap)", method: "POST", target: "/v1/deep", ct: jsonCT, body: `{"a":{"b":{"c":{"d":{"e":{"f":{"g":"x"}}}}}}}`},
	})
}

// Known gap: a request naming its host by a public IP address meets no guard, charge or keyless
// cap that names the host, and no placeholder is swapped on it.
func TestIPLiteralHostMeetsNoHostNamedPolicy(t *testing.T) {
	ip := "93.184.215.14" // the address newEnv's resolver gives every name
	e := newEnv(t, viaJSON(t, Config{
		Credentials: []Credential{staticCred()},
		Guards:      []Guard{{Name: "vendor", Method: "*", To: []pattern.Spec{spec(p1Host, "/*")}}},
		Charges:     []Charge{{Method: "*", To: spec(p1Host, "/*"), USD: 5}},
		VendorUSD:   1,
	}), map[string]http.HandlerFunc{p1Host: echoAll, ip: echoAll})
	runProbes(t, e, p1Host, []readProbe{{name: "by name", method: "GET", target: "/v1/x", status: 403, blocked: "vendor"}})
	req := rawReq("GET", "https", ip, "/v1/x", nil)
	req.Header.Set("Authorization", "Bearer "+phKey)
	if resp, _ := e.do(req); resp.StatusCode != 200 {
		t.Fatalf("by address: %d (the gap closed: update this test and guarantees.md)", resp.StatusCode)
	}
	if got, _ := e.last(); got.Header.Get("Authorization") != "Bearer "+phKey {
		t.Errorf("by address: %q, want the placeholder unswapped", got.Header.Get("Authorization"))
	}
}

// A separator, NUL or dot segment escaped more than once, in any mix of escapes and case
// (`%252e%252e%252f`, `%25%32%66`: a server decoding twice reads `../`, `/`) inside a path-scoped credential's scope withholds the credential, as a
// single-escaped one does, and is refused where a boundary names a path on the host.
func TestDoubleEncodedSeparators(t *testing.T) {
	guard := Guard{Name: "admin", Method: "*", To: []pattern.Spec{spec("guarded.vendor.test", "/v1/admin/*")}}
	e := newEnv(t, viaJSON(t, Config{Credentials: []Credential{staticCred()}, Guards: []Guard{guard}}),
		map[string]http.HandlerFunc{p1Host: echoAll, "guarded.vendor.test": echo})
	send := func(target string) (int, *http.Request) {
		req := rawReq("GET", "https", p1Host, target, nil)
		req.Header.Set("Authorization", "Bearer "+phKey)
		resp, _ := e.do(req)
		got, _ := e.last()
		return resp.StatusCode, got
	}
	for _, target := range []string{"/v1/%252e%252e%252fadmin", "/v1/%252E%252E/admin", "/v1/x%255c..%255cadmin", "/v1/a%253bb",
		"/v1/a%2500b", "/v1/%25252e%25252e/admin", "/v1/%2525252f..%2525252fadmin",
		// Mixed escapes a server decoding twice reads alike: %25 %32 %66, %25 2 %66, %25 %32 f are "%2f".
		"/v1/%25%32%66..%25%32%66admin", "/v1/%252%66..%252%66admin", "/v1/%25%32f..%25%32fadmin", "/v1/%25%32%46..%25%32%46admin",
		"/v1/%25%32%65%25%32%65/admin", "/v1/%25%35%63..%25%35%63admin", "/v1/%25%35%43..%25%35%43admin",
		// An invalid escape beside them doesn't stop the decoding.
		"/v1/%25zz/%25%32%66..%25%32%66admin",
		// An object key holding a literal "%2F" or "%00" reads as one too: withheld, never swapped.
		"/v1/objects/report%252Fq1.csv", "/v1/objects/50%2500"} {
		if st, got := send(target); st != 200 || got.RequestURI != target || got.Header.Get("Authorization") != "Bearer "+phKey {
			t.Errorf("%s: %d, upstream %q %q, want the placeholder unswapped", target, st, got.RequestURI, got.Header.Get("Authorization"))
		}
	}
	// An escaped "%" before an ordinary byte, at the end, or twice; a dot that isn't a segment.
	for _, target := range []string{"/v1/a%2541b", "/v1/100%25", "/v1/objects/a%2525b", "/v1/file%252ejson", "/v1/search?q=%252f%252e%252e"} {
		if st, got := send(target); st != 200 || got.Header.Get("Authorization") != "Bearer "+realKey {
			t.Errorf("%s: %d %q, want the real key swapped", target, st, got.Header.Get("Authorization"))
		}
	}
	runProbes(t, e, "guarded.vendor.test", []readProbe{
		{name: "boundary", method: "GET", target: "/v1/x%252f..%252fadmin/keys", status: 403},
		{name: "boundary, ordinary path", method: "GET", target: "/v1/items"},
	})
	assertNoSecrets(t, e.dir, realKey)
}

// A tools/call whose params carry fields beside name and arguments (`_meta`, where MCP clients
// send a progress token) reaches a server with tool guards; a guarded tool is still refused with
// one, and a case variant of name still is.
func TestToolCallWithMetaPasses(t *testing.T) {
	e := adversarialEnv(t)
	send := func(body string) (int, string, bool) {
		before := e.upstreamCount()
		req := rawReq("POST", "https", "mcp.vendor.test", "/mcp", []byte(body))
		req.Header.Set("Content-Type", jsonCT)
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, b := e.do(req)
		return resp.StatusCode, string(b), e.upstreamCount() > before
	}
	if st, b, reached := send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read","arguments":{"x":1},"_meta":{"progressToken":"p1"}}}`); st != 200 || !reached || !strings.Contains(b, "did read") {
		t.Errorf("_meta: %d %v %s", st, reached, b)
	}
	if _, b, reached := send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"_meta":{},"name":"wipe"}}`); reached || !strings.Contains(b, "tool call blocked by policy: this call is not allowed. This is not the server's answer.") {
		t.Errorf("guarded tool with _meta: %v %s", reached, b)
	}
	if st, _, reached := send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"_meta":{},"Name":"wipe"}}`); reached || st != 403 {
		t.Errorf("case variant of name: %d %v", st, reached)
	}
}

// A guard whose conditions read the body refuses a body a server may decode by a charset other
// than UTF-8: Node's body-parser decodes charset=utf-7 ("+AGw-" is "l"), so {"action":"de+AGw-ete"}
// is "delete" there while the proxy reads UTF-8. So does a multipart field part naming one, or a
// _charset_ field, and on a host whose guards read a method override or a pattern's query key in
// the body, such a body is refused as ambiguous. Under UTF-8, or no charset, the body is read as
// before, and a host whose guards read neither passes any charset.
func TestBodyConditionRefusesAnotherCharset(t *testing.T) {
	del := Guard{Name: "no deletes", Method: "POST", To: []pattern.Spec{spec(p1Host, "/v1/run")},
		Body: []Cond{{Path: "action", Match: query.Matcher{Op: "eq", Value: "delete"}}}}
	gql := Guard{Name: "no mutations", Method: "POST", To: []pattern.Spec{spec(p1Host, "/graphql")}, GraphQL: &GraphQLCond{Kind: "mutation"}}
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{del, gql}}), map[string]http.HandlerFunc{p1Host: echo, "other.vendor.test": echo})
	part := func(head, name, val string) string {
		return "--b\r\nContent-Disposition: form-data; name=\"" + name + "\"\r\n" + head + "\r\n" + val + "\r\n"
	}
	mp := "multipart/form-data; boundary=b"
	for _, c := range []struct {
		name, host, path, ct, body string
		want                       int
	}{
		{"utf-7", p1Host, "/v1/run", jsonCT + "; charset=utf-7", `{"action":"de+AGw-ete"}`, 403},
		{"utf-7, quoted and in capitals", p1Host, "/v1/run", jsonCT + `; CHARSET="UTF-7"`, `{"action":"de+AGw-ete"}`, 403},
		{"charset* (Go reads none)", p1Host, "/v1/run", jsonCT + "; charset*=utf-7''", `{"action":"de+AGw-ete"}`, 403},
		{"latin1, non-ASCII body", p1Host, "/v1/run", jsonCT + "; charset=iso-8859-1", "{\"action\":\"list\xe9\"}", 403},
		{"charset given twice", p1Host, "/v1/run", jsonCT + "; charset=utf-8; charset=utf-7", `{"action":"de+AGw-ete"}`, 403},
		{"multipart part under latin1, non-ASCII", p1Host, "/v1/run", mp, part("Content-Type: text/plain; charset=latin1\r\n", "action", "list\xe9") + "--b--\r\n", 403},
		{"latin1, ASCII body (Apache HttpClient)", p1Host, "/v1/run", jsonCT + "; charset=iso-8859-1", `{"action":"list"}`, 200},
		{"GraphQL under utf-7", p1Host, "/graphql", jsonCT + "; charset=utf-7", `{"query":"+AG0-utation { a }"}`, 403},
		{"multipart part under utf-7", p1Host, "/v1/run", mp, part("Content-Type: text/plain; charset=utf-7\r\n", "action", "de+AGw-ete") + "--b--\r\n", 403},
		{"multipart _charset_", p1Host, "/v1/run", mp, part("", "_charset_", "utf-7") + part("", "action", "de+AGw-ete") + "--b--\r\n", 403},
		{"utf-8", p1Host, "/v1/run", jsonCT + "; charset=utf-8", `{"action":"list"}`, 200},
		{"no charset", p1Host, "/v1/run", jsonCT, `{"action":"list"}`, 200},
		{"multipart part under utf-8", p1Host, "/v1/run", mp, part("Content-Type: text/plain; charset=utf-8\r\n", "action", "list") + part("", "_charset_", "UTF-8") + "--b--\r\n", 200},
		{"no body guard on the host", "other.vendor.test", "/v1/run", jsonCT + "; charset=utf-7", `{"action":"de+AGw-ete"}`, 200},
	} {
		if resp, b := e.post("https://"+c.host+c.path, c.ct, []byte(c.body)); resp.StatusCode != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, resp.StatusCode, b, c.want)
		}
		if c.host != p1Host {
			continue
		}
		g := del
		if c.path == "/graphql" {
			g = gql
		}
		r, _ := http.NewRequest("POST", "https://"+c.host+c.path, strings.NewReader(c.body))
		r.Header.Set("Content-Type", c.ct)
		if got, err := Blocks(g, r); err != nil || got != (c.want == 403) {
			t.Errorf("%s offline: %v %v", c.name, got, err)
		}
	}
	// A method override or a pattern's query key in such a body, on a host whose guards read them, is
	// refused as ambiguous: "+AEU-" is "E" under utf-7.
	runProbes(t, p1Guarded(t, false), p1Host, []readProbe{
		{name: "override under utf-7", method: "POST", target: "/v1/projects/1", ct: jsonCT + "; charset=utf-7", body: `{"_method":"DEL+AEU-TE"}`, status: 403},
		{name: "override under utf-8", method: "POST", target: "/v1/projects/1", ct: jsonCT + "; charset=utf-8", body: `{"_method":"PATCH"}`},
	})
	// A guard that reads neither the body nor a method passes any charset as before.
	r, _ := http.NewRequest("POST", "https://"+p1Host+"/v1/run", strings.NewReader(`{}`))
	r.Header.Set("Content-Type", jsonCT+"; charset=utf-7")
	if got, err := Blocks(Guard{Name: "admin", Method: "*", To: []pattern.Spec{spec(p1Host, "/v1/admin/*")}}, r); got || err != nil {
		t.Errorf("a path guard blocks another path under utf-7: %v", err)
	}
}
