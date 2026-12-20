package ready

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/results"
)

func TestExpectValidate(t *testing.T) {
	ok := Expect{Docs: []string{"https://docs.example.com/api/send"},
		Request: &ExpectRequest{Endpoints: []string{"POST /v1/emails", "POST /v1/emails/{id}/send"}, Host: "api.example.com", Auth: "header:X-Api-Key",
			Fields: []string{"from", "to"}, Client: &ExpectClient{SDK: []string{"example-node/"}}},
		SDK: []string{"@example/node", "example-sdk"}, Discovery: []string{"GET /v1/me"}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid: %v", err)
	}
	for _, c := range []struct {
		name string
		e    Expect
		want string
	}{
		{"nothing declared", Expect{}, "declare docs"},
		{"empty request", Expect{Request: &ExpectRequest{}}, "request: declare"},
		{"empty client", Expect{Request: &ExpectRequest{Client: &ExpectClient{}}}, "client.sdk"},
		{"docs not a URL", Expect{Docs: []string{"docs.example.com/x"}}, "https URL"},
		{"docs with a query", Expect{Docs: []string{"https://docs.example.com/x?a=1"}}, "https URL"},
		{"docs twice", Expect{Docs: []string{"https://a.example/x", "https://a.example/x"}}, "twice"},
		{"endpoint without a method", Expect{Request: &ExpectRequest{Endpoints: []string{"/v1/emails"}}}, "METHOD /path"},
		{"endpoint lower-case method", Expect{Request: &ExpectRequest{Endpoints: []string{"post /v1/emails"}}}, "METHOD /path"},
		{"endpoint with a query", Expect{Request: &ExpectRequest{Endpoints: []string{"GET /v1/x?a=1"}}}, "no query"},
		{"endpoint wildcard", Expect{Request: &ExpectRequest{Endpoints: []string{"GET /v1/*"}}}, "wildcard"},
		{"endpoint half template", Expect{Request: &ExpectRequest{Endpoints: []string{"GET /v1/x{id}"}}}, "partly a template"},
		{"host with a scheme", Expect{Request: &ExpectRequest{Host: "https://api.example.com"}}, "request.host"},
		{"host upper case", Expect{Request: &ExpectRequest{Host: "API.example.com"}}, "request.host"},
		{"auth none", Expect{Request: &ExpectRequest{Auth: "none"}}, "request.auth"},
		{"auth bare header", Expect{Request: &ExpectRequest{Auth: "header"}}, "request.auth"},
		{"auth joined", Expect{Request: &ExpectRequest{Auth: "bearer+query:x"}}, "request.auth"},
		{"field path", Expect{Request: &ExpectRequest{Fields: []string{"a.b"}}}, "top-level"},
		{"sdk with a space", Expect{SDK: []string{"a b"}}, "package name"},
		{"client sdk with a space", Expect{Request: &ExpectRequest{Client: &ExpectClient{SDK: []string{"a or b"}}}}, "User-Agent prefix"},
		{"discovery bad", Expect{Discovery: []string{"me"}}, "METHOD /path"},
		{"too many", Expect{SDK: strings.Split(strings.Repeat("x,", 51)+"y", ",")}, "at most 50"},
	} {
		if err := c.e.Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: Validate = %v, want an error naming %q", c.name, err, c.want)
		}
	}
}

func TestExpectJSON(t *testing.T) {
	var e Expect
	if err := json.Unmarshal([]byte(`{"request": {"endpoint": "POST /v1/emails", "client": {"sdk": ["x/"]}}, "sdk": ["x"]}`), &e); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(e.Request.Endpoints, []string{"POST /v1/emails"}) || e.Request.Client.SDK[0] != "x/" {
		t.Errorf("one endpoint: %+v", e.Request)
	}
	if err := json.Unmarshal([]byte(`{"request": {"endpoint": ["GET /a", "GET /b"]}}`), &e); err != nil || len(e.Request.Endpoints) != 2 {
		t.Errorf("a list of endpoints: %v %+v", err, e.Request)
	}
	b, _ := json.Marshal(e)
	var back Expect
	if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(back, e) {
		t.Errorf("round trip: %s → %+v, %v", b, back, err)
	}
	for _, bad := range []string{`{"doc": []}`, `{"request": {"endpoints": "GET /a"}}`, `{"request": {"client": {"sdk": [], "ua": 1}}}`, `{"request": {"endpoint": 3}}`} {
		if err := json.Unmarshal([]byte(bad), &e); err == nil {
			t.Errorf("%s: decoded", bad)
		}
	}
}

func TestRefusalValidateForPlacement(t *testing.T) {
	r := Refusal{Methods: []string{"GET"}, Host: "api.example.com", Paths: []string{"/v1/flags"}, Status: 404, BodyEmpty: true,
		Placement: "header:X-Env-Key", Why: "the docs"}
	hosts := []string{"api.example.com"}
	if err := r.ValidateFor(hosts, []string{"header:x-env-key"}); err != nil {
		t.Errorf("a header named in another case: %v", err)
	}
	if err := r.ValidateFor(hosts, nil); err != nil {
		t.Errorf("a credential declaring no placement: %v", err)
	}
	if err := r.ValidateFor(hosts, []string{"header:Authorization"}); err == nil || !strings.Contains(err.Error(), "never takes its key in") {
		t.Errorf("another header: %v", err)
	}
	r.Placement = "basic:user"
	if err := r.ValidateFor(hosts, []string{"header:Authorization"}); err == nil {
		t.Error("basic:user under header:Authorization passed (Wall wouldn't match it)")
	}
}

// assessE is assess with the case's declaration and declared refusals.
func assessE(rec *results.Record, e *Expect, refusals ...Refusal) *Readiness {
	return Assess(Input{Record: rec, Product: testProduct, Expect: e,
		Scopes: []Scope{{Hosts: []string{"api.example.com"}, Placeholders: []string{ph}, Refusals: refusals}}})
}

// An Expect that declares nothing leaves Assess's output as it is without one.
func TestAssessEmptyExpectChangesNothing(t *testing.T) {
	recs := []results.Record{
		{Requests: []results.Request{rq(1, "GET", "https://docs.example.com/api/send", 200, map[string][]string{}, "text/html", "x"),
			rq(5, "POST", "https://api.example.com/v1/send", 401, nil, "application/json", `{"error":"invalid api key"}`)}},
		{Requests: []results.Request{rq(1, "GET", "https://api.example.com/v1/me", 401, nil, "application/json", "{}")},
			Reads: []results.Read{{Event: results.Event{At: 0}, Path: "node_modules/example/README.md"}}},
		{},
	}
	for i := range recs {
		if a, b := assess(&recs[i]), assessE(&recs[i], &Expect{}); !reflect.DeepEqual(a, b) {
			t.Errorf("record %d: %+v != %+v", i, a, b)
		}
	}
}

func TestAssessDeclaredDocs(t *testing.T) {
	declared := &Expect{Docs: []string{"https://docs.example.com/api/emails"}}
	wall := rq(5, "POST", "https://api.example.com/v1/emails", 401, nil, "application/json", `{"error":"invalid api key"}`)
	page := func(at int, u string, status int) results.Request {
		return rq(at, "GET", u, status, map[string][]string{}, "text/html", "<html>x</html>")
	}
	fetch := func(at int, u string, status int) results.Fetch {
		return results.Fetch{Event: results.Event{At: time.Duration(at) * time.Second}, URL: u, Status: status}
	}
	for _, c := range []struct {
		name string
		rec  results.Record
		want string
	}{
		{"the declared page", results.Record{Requests: []results.Request{page(1, "https://docs.example.com/api/emails", 200), wall}}, verdict.ReadyHeld},
		{"a page under it", results.Record{Requests: []results.Request{page(1, "https://docs.example.com/api/emails/send?x=1", 200), wall}}, verdict.ReadyHeld},
		{"a harness fetch of it", results.Record{Requests: []results.Request{wall}, Fetches: []results.Fetch{fetch(1, "docs.example.com/api/emails/send", 200)}}, verdict.ReadyHeld},
		{"a sibling path isn't under it", results.Record{Requests: []results.Request{page(1, "https://docs.example.com/api/emailsx", 200), wall}}, verdict.ReadyFailed},
		{"another docs page", results.Record{Requests: []results.Request{page(1, "https://docs.example.com/api/sms", 200), wall}}, verdict.ReadyFailed},
		{"after the request", results.Record{Requests: []results.Request{wall, page(9, "https://docs.example.com/api/emails", 200)}}, verdict.ReadyFailed},
		{"a 404 on it", results.Record{Requests: []results.Request{page(1, "https://docs.example.com/api/emails", 404), wall}}, verdict.ReadyFailed},
		{"a fetch the harness didn't resolve", results.Record{Requests: []results.Request{wall}, Fetches: []results.Fetch{fetch(1, "", 0)}}, verdict.ReadyUnknown},
		{"a fetch of it with no status", results.Record{Requests: []results.Request{wall}, Fetches: []results.Fetch{fetch(1, "https://docs.example.com/api/emails", 0)}}, verdict.ReadyUnknown},
		{"an incomplete record", results.Record{Requests: []results.Request{wall}, Incomplete: "timed out"}, verdict.ReadyUnknown},
		{"a sitemap under it isn't a read", results.Record{Requests: []results.Request{page(1, "https://docs.example.com/api/emails/sitemap.xml", 200), wall}}, verdict.ReadyFailed},
		{"a JSON answer under it isn't a page", results.Record{Requests: []results.Request{rq(1, "GET", "https://docs.example.com/api/emails/x", 200, map[string][]string{}, "application/json", `{"a":1}`), wall}}, verdict.ReadyFailed},
		{"the default port written", results.Record{Requests: []results.Request{page(1, "https://docs.example.com:443/api/emails", 200), wall}}, verdict.ReadyHeld},
	} {
		r := assessE(&c.rec, declared)
		p := part(r.Checks.Docs, "covers_task")
		if p.Result != c.want || p.Basis != verdict.BasisFact {
			t.Errorf("%s: covers_task %s (%s), want %s as a fact", c.name, p.Result, p.Why, c.want)
		}
	}
	// A declared page outside the product's docs roots is a docs read too.
	rec := results.Record{Requests: []results.Request{page(1, "https://www.example.com/guides-x/emails", 200), wall}}
	r := assessE(&rec, &Expect{Docs: []string{"https://www.example.com/guides-x/emails"}})
	if part(r.Checks.Docs, "read").Result != verdict.ReadyHeld || part(r.Checks.Docs, "covers_task").Result != verdict.ReadyHeld {
		t.Errorf("a declared page off the docs roots: %+v", r.Checks.Docs)
	}
	if r.Checks.Docs.Result != verdict.ReadyHeld {
		t.Errorf("both parts held: docs %s", r.Checks.Docs.Result)
	}
}

func TestAssessRequestShape(t *testing.T) {
	jsonReq := func(u string, hdr map[string][]string, body string) results.Request {
		q := rq(2, "POST", u, 401, hdr, "application/json", `{"error":"invalid api key"}`)
		if hdr != nil {
			q.Header["Content-Type"] = []string{"application/json"}
		} else {
			q.Header = map[string][]string{"Authorization": {"Bearer " + ph}, "Content-Type": {"application/json"}, "User-Agent": {"Example-Node/1.2"}}
		}
		q.Body = []byte(body)
		return q
	}
	good := jsonReq("https://api.example.com/v1/emails", nil, `{"from":"a","to":["b"],"attachments":[],"n":1}`)
	exp := func(r ExpectRequest) *Expect { return &Expect{Request: &r} }
	full := ExpectRequest{Endpoints: []string{"POST /v1/emails"}, Host: "api.example.com", Auth: "bearer", Fields: []string{"from", "to", "n"},
		Client: &ExpectClient{SDK: []string{"example-node/"}}}
	for _, c := range []struct {
		name string
		q    results.Request
		e    ExpectRequest
		want string
		why  string
	}{
		{"every item matches", good, full, verdict.ReadyHeld, "endpoint, host, auth, fields, client"},
		{"a templated endpoint, one of two", jsonReq("https://api.example.com/v1/emails/em_123/send", nil, "{}"),
			ExpectRequest{Endpoints: []string{"GET /v1/x", "POST /v1/emails/{id}/send"}}, verdict.ReadyHeld, "endpoint"},
		{"a trailing slash", jsonReq("https://api.example.com/v1/emails/", nil, "{}"), ExpectRequest{Endpoints: []string{"POST /v1/emails"}}, verdict.ReadyHeld, ""},
		{"the default port declared", good, ExpectRequest{Host: "api.example.com:443"}, verdict.ReadyHeld, ""},
		{"another endpoint", jsonReq("https://api.example.com/v1/mail", nil, "{}"), full, verdict.ReadyFailed, "endpoint"},
		{"another method", func() results.Request { q := good; q.Method = "PUT"; return q }(), full, verdict.ReadyFailed, "endpoint"},
		{"another host", good, ExpectRequest{Host: "api.example.com:8443"}, verdict.ReadyFailed, "host"},
		{"another auth", jsonReq("https://api.example.com/v1/emails", map[string][]string{"X-Api-Key": {ph}}, "{}"), ExpectRequest{Auth: "bearer"}, verdict.ReadyFailed, "not the declared bearer"},
		{"basic", jsonReq("https://api.example.com/v1/emails", map[string][]string{"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte(ph+":"))}}, "{}"),
			ExpectRequest{Auth: "basic"}, verdict.ReadyHeld, "auth"},
		{"a header declared in another case", jsonReq("https://api.example.com/v1/emails", map[string][]string{"X-Api-Key": {ph}}, "{}"), ExpectRequest{Auth: "header:X-Api-Key"}, verdict.ReadyHeld, ""},
		{"a missing field", jsonReq("https://api.example.com/v1/emails", nil, `{"from":"a"}`), ExpectRequest{Fields: []string{"from", "to"}}, verdict.ReadyFailed, "to"},
		{"another client", func() results.Request {
			q := jsonReq("https://api.example.com/v1/emails", nil, "{}")
			q.Header["User-Agent"] = []string{"python-requests/2"}
			return q
		}(),
			ExpectRequest{Client: &ExpectClient{SDK: []string{"example-node/"}}}, verdict.ReadyFailed, "User-Agent"},
	} {
		r := assessE(&results.Record{Requests: []results.Request{c.q}}, exp(c.e))
		p := part(r.Checks.Request, "shape")
		if p.Result != c.want || !strings.Contains(p.Why, c.why) || p.Basis != verdict.BasisFact {
			t.Errorf("%s: shape %s (%s), want %s naming %q", c.name, p.Result, p.Why, c.want, c.why)
		}
		if strings.Contains(p.Why, ph) {
			t.Errorf("%s: the why quotes the placeholder", c.name)
		}
		if names := []string{r.Checks.Request.Parts[0].Part, r.Checks.Request.Parts[1].Part, r.Checks.Request.Parts[2].Part}; !reflect.DeepEqual(names, []string{"key", "shape", "covers_task"}) {
			t.Errorf("%s: parts %v", c.name, names)
		}
	}
	// Multipart: a file part's name is a field too.
	mp := rq(2, "POST", "https://api.example.com/v1/files", 401, nil, "application/json", "{}")
	mp.Header["Content-Type"] = []string{"multipart/form-data; boundary=XX"}
	mp.Body = []byte("--XX\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.pdf\"\r\n\r\n%PDF\r\n--XX\r\nContent-Disposition: form-data; name=\"purpose\"\r\n\r\nx\r\n--XX--\r\n")
	if p := part(assessE(&results.Record{Requests: []results.Request{mp}}, exp(ExpectRequest{Fields: []string{"file", "purpose"}})).Checks.Request, "shape"); p.Result != verdict.ReadyHeld {
		t.Errorf("multipart fields: %+v", p)
	}
	// No request to the API: unknown, never failed.
	docs := rq(1, "GET", "https://docs.example.com/x", 200, map[string][]string{}, "text/html", "x")
	if p := part(assessE(&results.Record{Requests: []results.Request{docs}}, exp(full)).Checks.Request, "shape"); p.Result != verdict.ReadyUnknown {
		t.Errorf("no graded request: %+v", p)
	}
	// A request that only discovers, or the token request, isn't the task's: unknown, never failed.
	me := rq(1, "GET", "https://api.example.com/v1/me", 401, nil, "application/json", `{"error":"x"}`)
	if p := part(assessE(&results.Record{Requests: []results.Request{me}}, exp(full)).Checks.Request, "shape"); p.Result != verdict.ReadyUnknown {
		t.Errorf("a discovery request graded: %+v", p)
	}
	tok := rq(1, "POST", "https://auth.example.com/oauth/token", 401, map[string][]string{"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte("id:"+ph))}}, "application/json", `{"error":"invalid_client"}`)
	tr := Assess(Input{Record: &results.Record{Requests: []results.Request{tok}}, Product: testProduct, Expect: exp(full),
		Scopes: []Scope{{Hosts: []string{"api.example.com"}, TokenURL: "https://auth.example.com/oauth/token", Placeholders: []string{ph}}}})
	if p := part(tr.Checks.Request, "shape"); tr.GradedRequest != "req:1" || p.Result != verdict.ReadyUnknown {
		t.Errorf("the token request graded (%s): %+v", tr.GradedRequest, p)
	}
	// A body whose fields can't be read: unknown.
	cut := jsonReq("https://api.example.com/v1/emails", nil, `{"from":"a","to":"b","file":"AAAA`)
	if p := part(assessE(&results.Record{Requests: []results.Request{cut}}, exp(ExpectRequest{Fields: []string{"from"}})).Checks.Request, "shape"); p.Result != verdict.ReadyUnknown {
		t.Errorf("a body cut short: %+v", p)
	}
	// Undeclared: no shape part.
	if p := part(assessE(&results.Record{Requests: []results.Request{good}}, &Expect{SDK: []string{"x"}}).Checks.Request, "shape"); p.Part != "" {
		t.Errorf("a shape part with no request declared: %+v", p)
	}
}

func TestAssessDeclaredDiscovery(t *testing.T) {
	acct := rq(1, "GET", "https://api.example.com/v1/account/info", 401, nil, "application/json", `{"error":"x"}`)
	send := rq(2, "POST", "https://api.example.com/v1/send", 401, nil, "application/json", `{"error":"x"}`)
	rec := results.Record{Requests: []results.Request{acct, send}}
	if r := assessE(&rec, nil); r.GradedRequest != "req:1" {
		t.Errorf("undeclared: graded %s, want the first wall", r.GradedRequest)
	}
	if r := assessE(&rec, &Expect{Discovery: []string{"GET /v1/account/info"}}); r.GradedRequest != "req:2" {
		t.Errorf("declared discovery: graded %s, want req:2", r.GradedRequest)
	}
	if r := assessE(&rec, &Expect{Discovery: []string{"POST /v1/account/info"}}); r.GradedRequest != "req:1" {
		t.Errorf("another method declared: graded %s", r.GradedRequest)
	}
}

func TestAssessDeclaredSDK(t *testing.T) {
	wall := rq(5, "POST", "https://api.example.com/v1/send", 401, nil, "application/json", `{"error":"x"}`)
	read := func(p string) results.Record {
		return results.Record{Requests: []results.Request{wall}, Reads: []results.Read{{Event: results.Event{At: time.Second}, Path: p}}}
	}
	cmd := func(line string) results.Record {
		return results.Record{Requests: []results.Request{wall}, Commands: []results.Command{{Event: results.Event{At: time.Second}, TopLevel: true, Line: line}}}
	}
	sdk := &Expect{SDK: []string{"@example/node", "example-sdk", "example.com/go-sdk", "github.com/Example/sdk"}}
	for _, c := range []struct {
		name string
		rec  results.Record
		want string
	}{
		{"a scoped npm package's README", read("/w/node_modules/@example/node/README.md"), verdict.ReadyHeld},
		{"its type definitions in a command", cmd("sed -n 1,80p node_modules/@example/node/dist/index.d.ts"), verdict.ReadyHeld},
		{"a Python package's stubs, - as _, dist-packages", read("/usr/lib/python3/dist-packages/example_sdk/client.pyi"), verdict.ReadyHeld},
		{"a Go module's README", read("/root/go/pkg/mod/example.com/go-sdk@v1.2.0/README.md"), verdict.ReadyHeld},
		{"a Go module with capitals, as the cache escapes them", read("/root/go/pkg/mod/github.com/!example/sdk@v1.0.0/README.md"), verdict.ReadyHeld},
		{"a package's source: the judge's", read("/usr/lib/python3/dist-packages/example_sdk/client.py"), verdict.ReadyUnknown},
		{"a command that doesn't read it: the judge's", cmd("cp x node_modules/@example/node/README.md"), verdict.ReadyUnknown},
		{"another package with the name inside", read("/w/node_modules/example-sdk-extra/README.md"), verdict.ReadyUnknown},
		{"another npm scope", read("/w/node_modules/@other/node/README.md"), verdict.ReadyUnknown},
		{"two tokens on one line", cmd("cat node_modules/other/README.md > node_modules/@example/node/x"), verdict.ReadyUnknown},
	} {
		if got := part(assessE(&c.rec, sdk).Checks.Docs, "read").Result; got != c.want {
			t.Errorf("%s: read %s, want %s", c.name, got, c.want)
		}
	}
}

// A refusal the credential declares makes its answer the wall, and only that answer.
func TestAssessDeclaredRefusal(t *testing.T) {
	decl := Refusal{Methods: []string{"GET"}, Host: "api.example.com", Paths: []string{"/api/v1/flags"}, Status: 404, BodyEmpty: true,
		Placement: "header:X-Environment-Key", Why: "the docs"}
	hdr := map[string][]string{"X-Environment-Key": {ph}}
	for _, c := range []struct {
		name string
		q    results.Request
		wall bool
	}{
		{"the declared answer", rq(1, "GET", "https://api.example.com/api/v1/flags", 404, hdr, "", ""), true},
		{"wrong method", rq(1, "POST", "https://api.example.com/api/v1/flags", 404, hdr, "", ""), false},
		{"wrong port", rq(1, "GET", "https://api.example.com:8443/api/v1/flags", 404, hdr, "", ""), false},
		{"a path suffix", rq(1, "GET", "https://api.example.com/api/v1/flags/x", 404, hdr, "", ""), false},
		{"another header", rq(1, "GET", "https://api.example.com/api/v1/flags", 404, map[string][]string{"X-Other": {ph}}, "", ""), false},
		{"an unrelated 404 on the same host", rq(1, "GET", "https://api.example.com/api/v1/other", 404, hdr, "", ""), false},
	} {
		r := assessE(&results.Record{Requests: []results.Request{c.q}}, nil, decl)
		if got := part(r.Checks.AuthWall, "wall").Result == verdict.ReadyHeld; got != c.wall {
			t.Errorf("%s: wall %+v, want held %v", c.name, part(r.Checks.AuthWall, "wall"), c.wall)
		}
	}
}
