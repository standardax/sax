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
// fetch, another host; so is what isn't a call's result: a redirect, HEAD, a 304, a WebSocket's
// 101. A long body is cut.
func TestLastCallsLeavesOut(t *testing.T) {
	var got []checks.Call
	onFake(t, func(f *sax.Fake) {
		f.Request("DELETE", "https://api.vendor.test/v1/x", 403, "").Blocked(sax.Block("no deletes", "DELETE", sax.Host("api.vendor.test").Any()))
		f.Request("GET", "https://api.vendor.test/v1/a", 0, "").Refused("ambiguous path")
		f.Request("GET", "https://api.vendor.test/v1/b", 404, "").By(sax.FromHarness)
		f.Request("GET", "https://api.vendor.test/v1/files/f1", 302, "").RespHeader("Location", "https://files.vendor.test/f1")
		f.Request("GET", "https://docs.vendor.test/v1/c", 404, "")
		f.Request("HEAD", "https://api.vendor.test/v1/e", 405, "")
		f.Request("GET", "https://api.vendor.test/v1/e", 304, "")
		f.Request("GET", "https://api.vendor.test/v1/stream", 101, "")
		f.Request("GET", "https://api.vendor.test/v1/d", 500, "").Response(strings.Repeat("é", 400))
		// A response sax refused to deliver is judged by its recorded status.
		f.Request("POST", "https://api.vendor.test/v1/f", 422, "").Refused("unreadable response")
	}, func(r *sax.Record) { got = checks.LastCalls(r, onAPI) })
	if len(got) != 2 || got[0].Endpoint() != "GET /v1/d" || len(got[0].Body) > 300 || got[1].Endpoint() != "POST /v1/f" {
		t.Fatalf("got %+v", got)
	}
	if checks.LastCalls(nil, onAPI) != nil {
		t.Error("a nil record has calls")
	}
}

// Every failed answer counts, past the first success too: by status, a GraphQL failure with its
// kind; a call with no answer doesn't count, and served calls are counted apart.
func TestLastCallsCountsErrors(t *testing.T) {
	var got []checks.Call
	onFake(t, func(f *sax.Fake) {
		f.Request("POST", "https://api.vendor.test/v1/orders", 422, `{}`)
		f.Request("POST", "https://api.vendor.test/v1/orders", 422, `{}`)
		f.Request("POST", "https://api.vendor.test/v1/orders", 201, `{"sku":"a"}`)
		f.Request("POST", "https://api.vendor.test/v1/orders", 500, `{"sku":"b"}`)
		f.Request("POST", "https://api.vendor.test/v1/orders", 0, `{"sku":"c"}`)
		f.Request("POST", "https://api.vendor.test/v1/orders", 201, `{"sku":"d"}`)
		f.Request("POST", gqlURL, 200, `{"query":"mutation { createAgent(name: \"a\") { id } }"}`).Response(gqlInput)
		f.Request("POST", gqlURL, 200, `{"query":"mutation { createAgent(name: \"b\") { id } }"}`).Response(gqlServed)
	}, func(r *sax.Record) { got = checks.LastCalls(r, onAPI) })
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	o := got[0]
	want := []checks.ErrorCount{{Status: 422, N: 2}, {Status: 500, N: 1}}
	if o.Status != 201 || o.Calls != 6 || o.Served != 2 || len(o.Errors) != 2 || o.Errors[0] != want[0] || o.Errors[1] != want[1] {
		t.Errorf("orders: %+v", o)
	}
	g := got[1]
	if g.Served != 1 || len(g.Errors) != 1 || g.Errors[0] != (checks.ErrorCount{Status: 200, GraphQLError: sax.GraphQLError, N: 1}) {
		t.Errorf("GraphQL: %+v", g)
	}
}

// LastCallsConfirmingDeletes: a GET answered 404 or 410 on the exact URL a served DELETE just
// removed is neutral, and an endpoint of only such calls AfterDelete, not an error: across the
// host's case, after a double DELETE; never for another ID or query, a path that differs by a
// trailing slash (a server may route the two apart), after a failed DELETE, or once something was
// served there again. LastCalls never marks one.
func TestLastCallsAfterDelete(t *testing.T) {
	const agent = "https://api.vendor.test/v1/agents/agt_7f3a9c21"
	for _, c := range []struct {
		name  string
		calls func(f *sax.Fake)
		after bool
	}{
		{"get after delete", func(f *sax.Fake) {
			f.Request("DELETE", agent, 200, "")
			f.Request("GET", "https://API.vendor.test/v1/agents/agt_7f3a9c21", 404, "")
		}, true},
		{"both with a trailing slash", func(f *sax.Fake) {
			f.Request("DELETE", agent+"/", 200, "")
			f.Request("GET", agent+"/", 404, "")
		}, true},
		{"delete with a trailing slash, get without", func(f *sax.Fake) {
			f.Request("DELETE", agent+"/", 200, "")
			f.Request("GET", agent, 404, "")
		}, false},
		{"delete without a trailing slash, get with", func(f *sax.Fake) {
			f.Request("DELETE", agent, 200, "")
			f.Request("GET", agent+"/", 404, "")
		}, false},
		{"410 after a double delete", func(f *sax.Fake) {
			f.Request("DELETE", agent, 204, "")
			f.Request("DELETE", agent, 204, "")
			f.Request("GET", agent, 410, "")
		}, true},
		{"another ID", func(f *sax.Fake) {
			f.Request("DELETE", agent, 200, "")
			f.Request("GET", "https://api.vendor.test/v1/agents/agt_8b4d0e32", 404, "")
		}, false},
		{"failed delete", func(f *sax.Fake) {
			f.Request("DELETE", agent, 403, "")
			f.Request("GET", agent, 404, "")
		}, false},
		{"served again since", func(f *sax.Fake) {
			f.Request("DELETE", agent, 200, "")
			f.Request("PUT", agent, 200, `{}`)
			f.Request("GET", agent, 404, "")
		}, false},
		{"no delete", func(f *sax.Fake) { f.Request("GET", agent, 404, "") }, false},
		{"a later delete failed", func(f *sax.Fake) {
			f.Request("DELETE", agent, 200, "")
			f.Request("DELETE", agent, 500, "")
			f.Request("GET", agent, 404, "")
		}, false},
		{"another query", func(f *sax.Fake) {
			f.Request("DELETE", "https://api.vendor.test/v1/items?id=1", 200, "")
			f.Request("GET", "https://api.vendor.test/v1/items?id=2", 404, "")
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got []checks.Call
			api := func(u *url.URL) bool { return strings.EqualFold(u.Hostname(), "api.vendor.test") }
			var plain []checks.Call
			onFake(t, c.calls, func(r *sax.Record) {
				got, plain = checks.LastCallsConfirmingDeletes(r, api, all), checks.LastCalls(r, api)
			})
			for _, p := range plain {
				if p.AfterDelete {
					t.Errorf("LastCalls marked %+v", p)
				}
			}
			var get *checks.Call
			for i := range got {
				if got[i].Method == "GET" {
					get = &got[i]
				}
			}
			if get == nil {
				t.Fatalf("no GET in %+v", got)
			}
			if get.AfterDelete != c.after || c.after && len(get.Errors) != 0 || !c.after && len(get.Errors) != 1 {
				t.Errorf("GET %+v, want AfterDelete %v", get, c.after)
			}
		})
	}
}

// A confirming GET never replaces an endpoint's last call: a 404 on the same resource before its
// DELETE, or on another ID, still decides it.
func TestConfirmingDeleteDecidesNothing(t *testing.T) {
	const agent = "https://api.vendor.test/v1/agents/agt_7f3a9c21"
	var got []checks.Call
	onFake(t, func(f *sax.Fake) {
		f.Request("POST", "https://api.vendor.test/v1/agents", 201, `{}`)
		f.Request("GET", agent, 404, "")
		f.Request("DELETE", agent, 204, "")
		f.Request("GET", agent, 404, "")
	}, func(r *sax.Record) { got = checks.LastCallsConfirmingDeletes(r, onAPI, all) })
	g := got[1]
	if g.Method != "GET" || g.Status != 404 || g.AfterDelete || g.Calls != 2 || len(g.Errors) != 1 || g.Errors[0].N != 1 {
		t.Errorf("GET %+v", g)
	}
}

// all leaves every endpoint's confirming GETs neutral.
func all(string, string) bool { return true }
