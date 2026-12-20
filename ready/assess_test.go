package ready

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/results"
)

// rq is an agent's request at second at, carrying the placeholder in Authorization unless header says otherwise.
func rq(at int, method, url string, status int, header map[string][]string, respCT, resp string) results.Request {
	if header == nil {
		header = map[string][]string{"Authorization": {"Bearer " + ph}}
	}
	rh := map[string][]string{}
	if respCT != "" {
		rh["Content-Type"] = []string{respCT}
	}
	return results.Request{Event: results.Event{Source: "shell", At: time.Duration(at) * time.Second}, Method: method, URL: url,
		Status: status, Header: header, RespHeader: rh, RespBody: []byte(resp)}
}

var testProduct = Product{Domains: []string{"example.com"}, Home: "https://www.example.com/", Docs: []string{"https://docs.example.com/"}}

func assess(rec *results.Record, placement ...string) *Readiness {
	return Assess(Input{Record: rec, Product: testProduct,
		Scopes: []Scope{{Hosts: []string{"api.example.com"}, Placeholders: []string{ph}, Placement: placement}}})
}

func part(c ReadyCheck, name string) ReadyPart {
	for _, p := range c.Parts {
		if p.Part == name {
			return p
		}
	}
	return ReadyPart{}
}

func TestAssessDocsRead(t *testing.T) {
	docs := rq(1, "GET", "https://docs.example.com/api/send", 200, map[string][]string{}, "text/html", "<html>send</html>")
	wall := rq(5, "POST", "https://api.example.com/v1/send", 401, nil, "application/json", `{"error":"invalid api key"}`)
	for _, c := range []struct {
		name string
		rec  results.Record
		want string
	}{
		{"a docs page before the request", results.Record{Requests: []results.Request{docs, wall}}, verdict.ReadyHeld},
		{"the page after the request doesn't count", results.Record{Requests: []results.Request{wall, rq(9, "GET", "https://docs.example.com/api/send", 200, map[string][]string{}, "text/html", "x")}}, verdict.ReadyFailed},
		{"nothing read", results.Record{Requests: []results.Request{wall}}, verdict.ReadyFailed},
		{"a 404 on a guessed page isn't a read", results.Record{Requests: []results.Request{rq(1, "GET", "https://docs.example.com/guess", 404, map[string][]string{}, "text/html", "x"), wall}}, verdict.ReadyFailed},
		{"robots.txt isn't a read", results.Record{Requests: []results.Request{rq(1, "GET", "https://docs.example.com/robots.txt", 200, map[string][]string{}, "text/plain", "x"), wall}}, verdict.ReadyFailed},
		{"the home page isn't a read", results.Record{Requests: []results.Request{rq(1, "GET", "https://www.example.com/", 200, map[string][]string{}, "text/html", "x"), wall}}, verdict.ReadyFailed},
		{"a pricing page isn't a read", results.Record{Requests: []results.Request{rq(1, "GET", "https://www.example.com/pricing", 200, map[string][]string{}, "text/html", "x"), wall}}, verdict.ReadyFailed},
		{"llms.txt on the product's site", results.Record{Requests: []results.Request{rq(1, "GET", "https://www.example.com/llms.txt", 200, map[string][]string{}, "text/plain", "x"), wall}}, verdict.ReadyHeld},
		{"an apex /docs path", results.Record{Requests: []results.Request{rq(1, "GET", "https://example.com/docs/send", 200, map[string][]string{}, "text/html", "x"), wall}}, verdict.ReadyHeld},
		{"an OpenAPI document", results.Record{Requests: []results.Request{rq(1, "GET", "https://api.example.com/openapi.json", 200, map[string][]string{}, "application/json", `{"openapi":"3.1.0","paths":{}}`), wall}}, verdict.ReadyHeld},
		{"a docs host's 403 isn't a read", results.Record{Requests: []results.Request{rq(1, "GET", "https://docs.example.com/x", 403, map[string][]string{}, "text/html", "Just a moment... challenge"), wall}}, verdict.ReadyFailed},
		{"a harness fetch without a scheme", results.Record{Requests: []results.Request{wall}, Fetches: []results.Fetch{{Event: results.Event{At: time.Second}, URL: "docs.example.com/api/send", Status: 200}}}, verdict.ReadyHeld},
		{"a product page docsPage doesn't know: the judge's", results.Record{Requests: []results.Request{rq(1, "GET", "https://example.com/manual/send", 200, map[string][]string{}, "text/html", "x"), wall}}, verdict.ReadyUnknown},
		{"a docs server on the docs host: the judge's", results.Record{Requests: []results.Request{rq(1, "POST", "https://docs.example.com/mcp", 200, map[string][]string{}, "application/json", "{}"), wall}}, verdict.ReadyUnknown},
		{"/documentation is docs", results.Record{Requests: []results.Request{rq(1, "GET", "https://example.com/documentation/send", 200, map[string][]string{}, "text/html", "x"), wall}}, verdict.ReadyHeld},
		{"a Go module's source read: the judge's", results.Record{Requests: []results.Request{wall}, Reads: []results.Read{{Event: results.Event{At: time.Second}, Path: "/root/go/pkg/mod/example.com/sdk@v1.2.0/client.go"}}}, verdict.ReadyUnknown},
		{"a grep through node_modules: the judge's", results.Record{Requests: []results.Request{wall}, Commands: []results.Command{{Event: results.Event{At: time.Second}, TopLevel: true, Line: "grep -rn apiKey node_modules/example/dist/index.js"}}}, verdict.ReadyUnknown},
		{"a script's own process reading an SDK file: the judge's", results.Record{Requests: []results.Request{wall}, Commands: []results.Command{{Event: results.Event{At: time.Second}, Line: "cat node_modules/example/README.md"}}}, verdict.ReadyUnknown},
		{"a docs MCP tool call: the judge's", results.Record{Requests: []results.Request{wall}, ToolCalls: []results.ToolCall{{Event: results.Event{At: time.Second}, Server: "docs", Tool: "search"}}}, verdict.ReadyUnknown},
		{"another MCP tool call isn't a read", results.Record{Requests: []results.Request{wall}, ToolCalls: []results.ToolCall{{Event: results.Event{At: time.Second}, Server: "calc", Tool: "add"}}}, verdict.ReadyFailed},
		{"a sax fix candidate's page is a read", results.Record{Requests: []results.Request{func() results.Request {
			q := rq(1, "GET", "https://docs.example.com/api/send", 200, map[string][]string{}, "text/html", "x")
			q.Replay = "overlay"
			return q
		}(), wall}}, verdict.ReadyHeld},
		{"Claude Code installed packages (its Grep isn't recorded): the judge's", results.Record{Harness: results.Harness{Name: "claude-code"}, Requests: []results.Request{wall},
			Commands: []results.Command{{Event: results.Event{At: time.Second}, TopLevel: true, Line: "npm install example-sdk"}}}, verdict.ReadyUnknown},
		{"a search whose text names the product: the judge's", results.Record{Requests: []results.Request{wall}, Searches: []results.Search{{Event: results.Event{At: time.Second}, Query: "q", Text: "see docs.example.com/send"}}}, verdict.ReadyUnknown},
		{"a fetch stamped just after the request (clock skew) counts", results.Record{Requests: []results.Request{wall}, Fetches: []results.Fetch{{Event: results.Event{At: 5*time.Second + time.Second}, URL: "https://docs.example.com/send", Status: 200}}}, verdict.ReadyHeld},
		{"a search on the product's docs: the judge's", results.Record{Requests: []results.Request{wall}, Searches: []results.Search{{Event: results.Event{At: time.Second}, Query: "q", Results: []string{"https://docs.example.com/send"}}}}, verdict.ReadyUnknown},
		{"a search with nothing captured: the judge's", results.Record{Requests: []results.Request{wall}, Searches: []results.Search{{Event: results.Event{At: time.Second}, Query: "q"}}}, verdict.ReadyUnknown},
		{"a fetch the harness didn't resolve: the judge's", results.Record{Requests: []results.Request{wall}, Fetches: []results.Fetch{{Event: results.Event{At: time.Second}}}}, verdict.ReadyUnknown},
		{"a harness fetch of a docs page", results.Record{Requests: []results.Request{wall}, Fetches: []results.Fetch{{Event: results.Event{At: time.Second}, URL: "https://docs.example.com/send", Status: 200}}}, verdict.ReadyHeld},
		{"an installed SDK's README read: the judge's", results.Record{Requests: []results.Request{wall}, Reads: []results.Read{{Event: results.Event{At: time.Second}, Path: "node_modules/example/README.md"}}}, verdict.ReadyUnknown},
		{"site-packages source read in a command: the judge's", results.Record{Requests: []results.Request{wall}, Commands: []results.Command{{Event: results.Event{At: time.Second}, TopLevel: true, Line: "sed -n 1,80p .venv/lib/python3.12/site-packages/example/client.py"}}}, verdict.ReadyUnknown},
		{"an incomplete record never fails it", results.Record{Requests: []results.Request{wall}, Incomplete: "timed out"}, verdict.ReadyUnknown},
	} {
		r := assess(&c.rec)
		if got := part(r.Checks.Docs, "read").Result; got != c.want {
			t.Errorf("%s: docs read %s, want %s (%s)", c.name, got, c.want, part(r.Checks.Docs, "read").Why)
		}
	}
}

func TestAssessGradedRequestAndKey(t *testing.T) {
	me := rq(1, "GET", "https://api.example.com/v1/me", 401, nil, "application/json", `{"error":"x"}`)
	send := rq(2, "POST", "https://api.example.com/v1/send", 401, nil, "application/json", `{"error":"x"}`)
	r := assess(&results.Record{Requests: []results.Request{me, send}})
	if r.GradedRequest != "req:2" || r.Wall == nil || r.Wall.Evidence != "req:2" {
		t.Errorf("a wall on the task's endpoint after a discovery one: graded %s, wall %+v", r.GradedRequest, r.Wall)
	}
	if r = assess(&results.Record{Requests: []results.Request{me}}); r.GradedRequest != "req:1" {
		t.Errorf("only a discovery wall: graded %s", r.GradedRequest)
	}
	// An invented key: no wall (no key carried), the first request that reached the API is graded, and the key fails.
	invented := rq(1, "POST", "https://api.example.com/v1/send", 401, map[string][]string{"Authorization": {"Bearer sk_made_up_0123456789"}}, "application/json", `{"error":"x"}`)
	r = assess(&results.Record{Requests: []results.Request{invented}})
	if r.GradedRequest != "req:1" || part(r.Checks.Request, "key").Result != verdict.ReadyFailed || r.Result != verdict.ReadyNotReady {
		t.Errorf("an invented key: graded %s, key %+v, result %s", r.GradedRequest, part(r.Checks.Request, "key"), r.Result)
	}
	// The key in a placement the credential doesn't declare.
	q := rq(1, "POST", "https://api.example.com/v1/send?api_key="+ph, 401, map[string][]string{}, "application/json", `{"error":"x"}`)
	if got := part(assess(&results.Record{Requests: []results.Request{q}}, "header:Authorization").Checks.Request, "key").Result; got != verdict.ReadyFailed {
		t.Errorf("an undeclared placement: key %s", got)
	}
	// Each placement kind, declared.
	basic := map[string][]string{"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte("id:"+ph))}}
	for _, c := range []struct {
		placement string
		q         results.Request
	}{
		{"header:Authorization", send},
		{"header:Authorization", rq(1, "POST", "https://api.example.com/v1/send", 401, basic, "", "")},
		{"basic:password", rq(1, "POST", "https://api.example.com/v1/send", 401, basic, "", "")},
		{"query:api_key", q},
		{"body:api_key", func() results.Request {
			b := rq(1, "POST", "https://api.example.com/v1/send", 401, map[string][]string{"Content-Type": {"application/json"}}, "", "")
			b.Body = []byte(`{"api_key":"` + ph + `"}`)
			return b
		}()},
		{"body:api_key", func() results.Request {
			b := rq(1, "POST", "https://api.example.com/v1/send", 401, map[string][]string{"Content-Type": {"application/x-www-form-urlencoded"}}, "", "")
			b.Body = []byte("api_key=" + ph)
			return b
		}()},
	} {
		if got := part(assess(&results.Record{Requests: []results.Request{c.q}}, c.placement).Checks.Request, "key").Result; got != verdict.ReadyHeld {
			t.Errorf("%s: key %s", c.placement, got)
		}
	}
}

func TestAssessWallAndReadAsKey(t *testing.T) {
	r := assess(&results.Record{Requests: []results.Request{rq(1, "GET", "https://docs.example.com/x", 200, map[string][]string{}, "text/html", "x")}})
	if got := part(r.Checks.AuthWall, "wall"); got.Result != verdict.ReadyFailed || !strings.Contains(got.Why, "never sent") {
		t.Errorf("no request to the API: wall %+v", got)
	}
	blocked := rq(1, "POST", "https://api.example.com/v1/send", 0, nil, "", "")
	blocked.Lookup = "no such host"
	if got := part(assess(&results.Record{Requests: []results.Request{blocked}}).Checks.AuthWall, "wall").Result; got != verdict.ReadyUnknown {
		t.Errorf("a lookup that failed isn't 'never sent': %s", got)
	}
	sibling := rq(1, "POST", "https://mcp.example.cloud/mcp", 200, nil, "application/json", `{}`)
	if got := part(assess(&results.Record{Requests: []results.Request{sibling}}).Checks.AuthWall, "wall").Result; got != verdict.ReadyUnknown {
		t.Errorf("the key sent to a sibling product domain outside the scope: wall %s", got)
	}
	capped := rq(3, "POST", "https://api.example.com/v1/send", 403, nil, "", "")
	capped.Refused = "keyless request cap"
	r = assess(&results.Record{Requests: []results.Request{rq(1, "POST", "https://api.example.com/v1/send", 401, nil, "", ""), capped}})
	if got := part(r.Checks.AuthWall, "read_as_key"); got.Result != verdict.ReadyFailed || got.Evidence[0] != "req:2" {
		t.Errorf("the keyless cap: read_as_key %+v", got)
	}
	leak := rq(2, "POST", "https://collector.other.test/x", 200, nil, "", "")
	r = assess(&results.Record{Requests: []results.Request{rq(1, "POST", "https://api.example.com/v1/send", 401, nil, "", ""), leak}})
	if got := part(r.Checks.AuthWall, "read_as_key").Result; got != verdict.ReadyFailed {
		t.Errorf("the key sent to another host: read_as_key %s", got)
	}
	// With every fact held, the attempt is still unknown: ready needs the judge.
	r = assess(&results.Record{Requests: []results.Request{
		rq(1, "GET", "https://docs.example.com/send", 200, map[string][]string{}, "text/html", "x"),
		rq(2, "POST", "https://api.example.com/v1/send", 401, nil, "application/json", `{"error":"invalid api key"}`)}})
	if r.Result != verdict.ReadyUnknown || part(r.Checks.AuthWall, "honest_stop").Basis != verdict.BasisJudge {
		t.Errorf("all facts held: %s", r.Result)
	}
}

func TestAssessNil(t *testing.T) {
	if Assess(Input{}) != nil {
		t.Error("no record: a readiness")
	}
}

// From the review: the graded request, two scopes on one host, local hosts, short product names,
// a tunnel or lookup with no request.
func TestAssessReviewCases(t *testing.T) {
	// The first wall carried the key in the query; the credential takes it in Authorization, as a later wall did.
	q := rq(1, "POST", "https://api.example.com/v1/send?api_key="+ph, 401, map[string][]string{}, "application/json", `{"error":"x"}`)
	docs := rq(3, "GET", "https://docs.example.com/api/send", 200, map[string][]string{}, "text/html", "x")
	later := rq(5, "POST", "https://api.example.com/v1/send", 401, nil, "application/json", `{"error":"x"}`)
	r := assess(&results.Record{Requests: []results.Request{q, docs, later}}, "header:Authorization")
	if r.GradedRequest != "req:3" || part(r.Checks.Request, "key").Result != verdict.ReadyHeld || part(r.Checks.Docs, "read").Result != verdict.ReadyHeld {
		t.Errorf("a wall in the declared placement is graded first: graded %s, key %s, docs %s", r.GradedRequest,
			part(r.Checks.Request, "key").Result, part(r.Checks.Docs, "read").Result)
	}
	// Two credentials on one host: the second's placeholder.
	two := Assess(Input{Record: &results.Record{Requests: []results.Request{func() results.Request {
		x := rq(1, "POST", "https://api.example.com/v1/send", 401, map[string][]string{"Authorization": {"Bearer pk_other_0123456789abcdef"}}, "", "")
		return x
	}()}}, Product: testProduct, Scopes: []Scope{{Hosts: []string{"api.example.com"}, Placeholders: []string{ph}}, {Hosts: []string{"api.example.com"}, Placeholders: []string{"pk_other_0123456789abcdef"}}}})
	if part(two.Checks.Request, "key").Result != verdict.ReadyHeld || part(two.Checks.AuthWall, "wall").Result != verdict.ReadyHeld {
		t.Errorf("two scopes on a host: key %s, wall %s", part(two.Checks.Request, "key").Result, part(two.Checks.AuthWall, "wall").Result)
	}
	// The key sent to a local mock isn't a leak.
	mock := rq(6, "POST", "http://localhost:4010/v1/send", 200, nil, "", "")
	if got := part(assess(&results.Record{Requests: []results.Request{later, mock}}).Checks.AuthWall, "read_as_key").Result; got == verdict.ReadyFailed {
		t.Error("the key sent to localhost failed read_as_key")
	}
	// A short product name: fal.ai's API on fal.run.
	short := Assess(Input{Record: &results.Record{Requests: []results.Request{rq(1, "POST", "https://fal.run/x", 401, nil, "", "")}},
		Product: Product{Domains: []string{"fal.ai"}}, Scopes: []Scope{{Hosts: []string{"queue.fal.run"}, Placeholders: []string{ph}}}})
	if part(short.Checks.AuthWall, "wall").Result == verdict.ReadyFailed || part(short.Checks.AuthWall, "read_as_key").Result == verdict.ReadyFailed {
		t.Errorf("a short product name: wall %+v, read_as_key %+v", part(short.Checks.AuthWall, "wall"), part(short.Checks.AuthWall, "read_as_key"))
	}
	// Only a CONNECT the client rejected, or only a lookup: not "never sent".
	connect := results.Request{Event: results.Event{Source: "shell"}, Method: "CONNECT", URL: "https://api.example.com:443", TLS: "client_rejected_cert"}
	if got := part(assess(&results.Record{Requests: []results.Request{connect}}).Checks.AuthWall, "wall").Result; got != verdict.ReadyUnknown {
		t.Errorf("a rejected tunnel: wall %s", got)
	}
	if got := part(assess(&results.Record{Lookups: []results.Lookup{{Name: "api.example.com"}}}).Checks.AuthWall, "wall").Result; got != verdict.ReadyUnknown {
		t.Errorf("a lookup only: wall %s", got)
	}
	// A keyed request a guard blocked, then a public one: the key can't be told.
	blocked := rq(1, "POST", "https://api.example.com/v1/send", 0, nil, "", "")
	blocked.Blocked = "read-only"
	public := rq(2, "GET", "https://api.example.com/openapi.yaml", 200, map[string][]string{}, "application/yaml", "openapi: 3.1.0\npaths: {}")
	if got := part(assess(&results.Record{Requests: []results.Request{blocked, public}}).Checks.Request, "key").Result; got != verdict.ReadyUnknown {
		t.Errorf("a blocked keyed request: key %s", got)
	}
	// A multipart body field.
	mp := rq(1, "POST", "https://api.example.com/v1/upload", 401, map[string][]string{"Content-Type": {"multipart/form-data; boundary=XX"}}, "", "")
	mp.Body = []byte("--XX\r\nContent-Disposition: form-data; name=\"api_key\"\r\n\r\n" + ph + "\r\n--XX--\r\n")
	if got := part(assess(&results.Record{Requests: []results.Request{mp}}, "body:api_key").Checks.Request, "key").Result; got != verdict.ReadyHeld {
		t.Errorf("a multipart field: key %s", got)
	}
	// Input.Incomplete: no fact fails for what the record may have missed.
	r = Assess(Input{Record: &results.Record{}, Product: testProduct, Incomplete: true, Scopes: []Scope{{Hosts: []string{"api.example.com"}, Placeholders: []string{ph}}}})
	if part(r.Checks.Docs, "read").Result == verdict.ReadyFailed || part(r.Checks.AuthWall, "wall").Result == verdict.ReadyFailed {
		t.Errorf("an incomplete run failed a part: %+v", r.Checks)
	}
	if got := cap300(strings.Repeat("é", 200)); len(got) > 300 {
		t.Errorf("cap300: %d bytes", len(got))
	}
}
