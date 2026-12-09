package sax

import "testing"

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
