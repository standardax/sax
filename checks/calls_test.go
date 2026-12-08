package checks_test

import (
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
)

// onAPI is the made-up API's URLs: api.vendor.test.
func onAPI(u *url.URL) bool { return u.Hostname() == "api.vendor.test" }

// LastCalls keeps each endpoint's last answer: an unresolved 400 stays, a 400 then a 201 on the
// same endpoint (an ID segment, a trailing slash) ends at the 201, a GraphQL error in a 200 is a
// failure, and a later query doesn't resolve a failed mutation on the same path.
func TestLastCalls(t *testing.T) {
	var got []checks.Call
	onFake(t, func(f *sax.Fake) {
		f.Request("POST", "https://api.vendor.test/v1/agents", 400, `{"name":"a"}`).Response(`{"error":"systemPrompt is required"}`)
		f.Request("PATCH", "https://api.vendor.test/v1/runs/run_7f3a9c21", 422, `{}`).Response("{\n  \"error\":  \"bad\"\n}")
		f.Request("PATCH", "https://api.vendor.test/v1/runs/run_8b4d0e32/", 201, `{}`)
		f.Request("POST", gqlURL, 200, `{"query":"mutation { createAgent(name: \"a\") { id } }"}`).Response(gqlInput)
		f.Request("POST", gqlURL, 200, gqlQuery).Response(gqlServed)
	}, func(r *sax.Record) { got = checks.LastCalls(r, onAPI) })
	want := []string{"POST /v1/agents 400 1", "PATCH /v1/runs/{id} 201 2", "POST /graphql mutation 200 1", "POST /graphql query 200 1"}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i, c := range got {
		if s := c.Endpoint() + " " + strconv.Itoa(c.Status) + " " + strconv.Itoa(c.Calls); s != want[i] {
			t.Errorf("call %d: %q, want %q", i, s, want[i])
		}
	}
	if got[0].Body != `{"error":"systemPrompt is required"}` || got[0].Host != "api.vendor.test" {
		t.Errorf("first call: %+v", got[0])
	}
	if got[2].GraphQLError != sax.GraphQLError || got[3].GraphQLError != "" {
		t.Errorf("GraphQL: %+v, %+v", got[2], got[3])
	}
}

// What never got the API's own answer is left out: a guard's block, sax's refusal, the harness's
// fetch, a redirect the client follows, another host; a long body is cut.
func TestLastCallsLeavesOut(t *testing.T) {
	var got []checks.Call
	onFake(t, func(f *sax.Fake) {
		f.Request("DELETE", "https://api.vendor.test/v1/x", 403, "").Blocked(sax.Block("no deletes", "DELETE", sax.Host("api.vendor.test").Any()))
		f.Request("GET", "https://api.vendor.test/v1/a", 0, "").Refused("ambiguous path")
		f.Request("GET", "https://api.vendor.test/v1/b", 404, "").By(sax.FromHarness)
		f.Request("GET", "https://api.vendor.test/v1/files/f1", 302, "").RespHeader("Location", "https://files.vendor.test/f1")
		f.Request("GET", "https://docs.vendor.test/v1/c", 404, "")
		f.Request("GET", "https://api.vendor.test/v1/d", 500, "").Response(strings.Repeat("é", 400))
	}, func(r *sax.Record) { got = checks.LastCalls(r, onAPI) })
	if len(got) != 1 || got[0].Endpoint() != "GET /v1/d" || len(got[0].Body) > 300 {
		t.Fatalf("got %+v", got)
	}
	if checks.LastCalls(nil, onAPI) != nil {
		t.Error("a nil record has calls")
	}
}
