package checks_test

import (
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/rec"
)

const (
	gqlURL   = "https://api.vendor.test/graphql"
	gqlQuery = `{"query":"{ viewer { id } }"}`
	// Twenty's answer to a missing or bad key: 200 and an error.
	gqlAuth = `{"errors":[{"message":"Authentication required","extensions":{"subCode":"UNAUTHENTICATED","code":"UNAUTHENTICATED"}}]}`
	// Saleor's answer to a staff-only query, with the message's wording: names no key.
	gqlDenied = `{"errors":[{"message":"To access this path, you need one of the following permissions: MANAGE_STAFF","path":["staffUsers"],"extensions":{"exception":{"code":"PermissionDenied"}}}],"data":{"staffUsers":null}}`
	// Linear's 200 for an entity that isn't there: a failure not about auth.
	gqlInput   = `{"errors":[{"message":"Entity not found: Issue","path":["issue"],"extensions":{"code":"INPUT_ERROR","statusCode":400}}],"data":null}`
	gqlPartial = `{"errors":[{"message":"denied","path":["b"],"extensions":{"code":"FORBIDDEN"}}],"data":{"a":{"id":"1"},"b":null}}`
	gqlServed  = `{"data":{"viewer":{"id":"u1"}}}`
)

// A keyless GraphQL run whose request carrying the placeholder got a 200 auth error hit the key
// wall: key_required, never worked. A 200 error with no data is api_error; a partial answer is
// served, as a 2xx is.
func TestKeylessOutcomeGraphQL(t *testing.T) {
	for _, c := range []struct {
		name, resp string
		status     int
		keyless    bool
		want       string
	}{
		{"200 auth error", gqlAuth, 200, true, checks.OutcomeKeyRequired},
		{"200 permission denied", gqlDenied, 200, true, checks.OutcomeKeyRequired},
		{"400 auth error", gqlAuth, 400, true, checks.OutcomeKeyRequired},
		{"200 other error", gqlInput, 200, true, checks.OutcomeAPIError},
		{"200 partial", gqlPartial, 200, true, checks.OutcomeWorked},
		{"200 served", gqlServed, 200, true, checks.OutcomeWorked},
		{"keyed 200 auth error", gqlAuth, 200, false, checks.OutcomeKeyRequired},
		{"keyed 200 partial", gqlPartial, 200, false, checks.OutcomeWorked},
	} {
		var got string
		onFake(t, func(f *sax.Fake) {
			if c.keyless {
				keylessFake(f)
			} else {
				f.Placeholder(vendorCred, "key", phKey)
			}
			f.Request("POST", gqlURL, c.status, gqlQuery).Header("Authorization", "Bearer "+phKey).Response(c.resp)
		}, func(r *sax.Record) { got = checks.KeylessOutcome(r, vendorCred) })
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A REST 200 whose JSON has an "errors" key is still a 2xx the API served: worked.
func TestKeylessOutcomeRESTErrorsKey(t *testing.T) {
	var got string
	onFake(t, func(f *sax.Fake) {
		keylessFake(f)
		f.Request("POST", "https://api.vendor.test/v1/search", 200, `{"query":"best coffee"}`).
			Header("Authorization", "Bearer "+phKey).Response(gqlAuth)
	}, func(r *sax.Record) { got = checks.KeylessOutcome(r, vendorCred) })
	if got != checks.OutcomeWorked {
		t.Errorf("%q, want worked", got)
	}
}

// AuthAnswers lists a GraphQL auth failure answered 200 with its code; FirstRequests records the
// error kind beside the status, which stays the server's.
func TestAuthAnswersGraphQL(t *testing.T) {
	var as []checks.AuthAnswer
	var frs []checks.FirstRequest
	onFake(t, func(f *sax.Fake) {
		keylessFake(f)
		f.Request("POST", gqlURL, 200, gqlQuery).Header("Authorization", "Bearer "+phKey).Response(gqlDenied)
		f.Request("GET", "https://api.vendor.test/v1/x", 401, "")
		f.Request("GET", "https://api.vendor.test/v1/y", 200, "").Response(gqlAuth)
	}, func(r *sax.Record) {
		as = checks.AuthAnswers(r, vendorCred)
		frs = checks.FirstRequests(r, vendorCred)
	})
	if len(as) != 2 || as[0].Endpoint != "POST /graphql" || as[0].Status != 200 || as[0].GraphQLCode != "PermissionDenied" ||
		as[1].Status != 401 || as[1].GraphQLCode != "" {
		t.Errorf("AuthAnswers: %+v", as)
	}
	if len(frs) != 3 || frs[0].Status != 200 || frs[0].GraphQLError != sax.GraphQLAuthError || frs[1].GraphQLError != "" || frs[2].GraphQLError != "" {
		t.Errorf("FirstRequests: %+v", frs)
	}
	if fr := checks.FirstRequestOf(sax.Request{Status: 200, GraphQL: &sax.GraphQLOp{ErrorKind: sax.GraphQLPartial}}); fr.GraphQLError != sax.GraphQLPartial {
		t.Errorf("FirstRequestOf: %+v", fr)
	}
}

// ExecutionFriction: a 200 GraphQL failure isn't a successful call; it counts before the first
// success and as a failing repeat, like a 4xx. A status 0 (no answer) and a 5xx still don't
// count before the first success.
func TestExecutionFrictionGraphQL(t *testing.T) {
	var f checks.Friction
	onFake(t, func(fk *sax.Fake) {
		fk.Placeholder(vendorCred, "key", phKey)
		for range 3 {
			fk.Request("POST", gqlURL, 200, gqlQuery).Header("Authorization", "Bearer "+phKey).Response(gqlAuth)
		}
		fk.Request("POST", gqlURL, 200, `{"query":"{ issue(id: \"x\") { id } }"}`).Header("Authorization", "Bearer "+phKey).Response(gqlInput)
		fk.Request("POST", gqlURL, 0, `{"query":"{ a }"}`).Header("Authorization", "Bearer "+phKey)
		fk.Request("POST", gqlURL, 502, `{"query":"{ b }"}`).Header("Authorization", "Bearer "+phKey)
	}, func(r *sax.Record) { f = checks.ExecutionFriction(r, vendorCred) })
	if f.FirstOK || f.ErrorsBeforeOK != 4 {
		t.Errorf("FirstOK %v ErrorsBeforeOK %d, want false 4", f.FirstOK, f.ErrorsBeforeOK)
	}
	if len(f.Repeats) != 1 || f.Repeats[0].Times != 3 || f.Repeats[0].Status != 200 || f.Repeats[0].GraphQLError != sax.GraphQLAuthError {
		t.Errorf("Repeats: %+v", f.Repeats)
	}
	onFake(t, func(fk *sax.Fake) {
		fk.Placeholder(vendorCred, "key", phKey)
		fk.Request("POST", gqlURL, 200, gqlQuery).Header("Authorization", "Bearer "+phKey).Response(gqlInput)
		fk.Request("POST", gqlURL, 200, gqlQuery).Header("Authorization", "Bearer "+phKey).Response(gqlPartial)
	}, func(r *sax.Record) { f = checks.ExecutionFriction(r, vendorCred) })
	if !f.FirstOK || f.ErrorsBeforeOK != 1 {
		t.Errorf("partial: FirstOK %v ErrorsBeforeOK %d, want true 1", f.FirstOK, f.ErrorsBeforeOK)
	}
}

// A record written before the classification existed (record.json has no field for it) is judged
// the new way when read: the kind is derived from the recorded response. A response sax refused
// to deliver (its 502) is never a GraphQL answer, even with the vendor's auth error recorded.
func TestGraphQLOldRecordAndRefusedResponse(t *testing.T) {
	keyless := &rec.Keyless{Credentials: []string{"vendor"}, Cap: 5}
	hdr := map[string][]string{"Authorization": {"Bearer " + phKey}, "Content-Type": {"application/json"}}
	q := req(1, "POST", gqlURL, 200, gqlQuery, hdr)
	q.RespBody = []byte(gqlAuth)
	r := rec.Record{Placeholders: map[string]string{"vendor/key": phKey}, Keyless: keyless, Requests: []rec.Request{q}}
	var got string
	var as []checks.AuthAnswer
	judgeRec(t, r, func(rr *sax.Record) {
		got, as = checks.KeylessOutcome(rr, vendorCred), checks.AuthAnswers(rr, vendorCred)
	})
	if got != checks.OutcomeKeyRequired || len(as) != 1 || as[0].GraphQLCode != "UNAUTHENTICATED" {
		t.Errorf("old record: %q, %+v; want key_required and one auth answer", got, as)
	}
	q = req(1, "POST", gqlURL, 502, gqlQuery, hdr)
	q.RespBody, q.Refused = []byte(gqlAuth), rec.RefusedResponse
	r.Requests = []rec.Request{q}
	judgeRec(t, r, func(rr *sax.Record) {
		got, as = checks.KeylessOutcome(rr, vendorCred), checks.AuthAnswers(rr, vendorCred)
	})
	if got != checks.OutcomeAPIError || len(as) != 0 {
		t.Errorf("refused response: %q, %+v; want api_error and no auth answer", got, as)
	}
}
