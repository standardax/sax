package sax

import (
	"testing"

	"github.com/standardax/sax/internal/verdict"
)

// A deliberate 4xx rejection the case declares proves the task as a 2xx answer does, read for
// content: never an undeclared one, a 5xx, the proxy's own 502, a blocked request or one off the
// credentials' scope.
func TestExpectedErrorProves(t *testing.T) {
	api := Host("api.acme.example").Any()
	c := answerCase(func(t *T, r *Record) {
		t.Require(r.Requests().Method("GET").To(api).ExpectedError().WithResp("error.code", Eq("not_found")).Exists())
	})
	c.ExpectErrors = []ExpectedError{{Endpoint: "GET /v1/jobs/{id}", Statuses: []int{404, 503}}}
	for _, tc := range []struct {
		name   string
		url    string
		status int
		want   bool
	}{
		{"a declared 404", "https://api.acme.example/v1/jobs/j_1", 404, true},
		{"an undeclared endpoint", "https://api.acme.example/v1/teams/t_1", 404, false},
		{"a declared 5xx", "https://api.acme.example/v1/jobs/j_1", 503, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake("")
			f.Reply("start", "There's no such job.")
			f.Request("GET", tc.url, tc.status, "").Response(`{"error": {"code": "not_found"}}`).using("acme")
			if v, _ := stateOf(t, f, c); (v.State == verdict.StatePass) != tc.want {
				t.Errorf("state %s (%s), want a pass: %v", v.State, v.StateWhy, tc.want)
			}
		})
	}
	// Either side of an Or: a 2xx or the declared rejection.
	or := answerCase(func(t *T, r *Record) {
		x := r.Requests().Method("GET").To(api)
		t.Require(x.OK().Or(x.ExpectedError()).WithResp("error.code", Eq("not_found")).Exists())
	})
	or.ExpectErrors = c.ExpectErrors
	f := newFake("")
	f.Reply("start", "There's no such job.")
	f.Request("GET", "https://api.acme.example/v1/jobs/j_1", 404, "").Response(`{"error": {"code": "not_found"}}`).using("acme")
	if v, proves := stateOf(t, f, or); v.State != verdict.StatePass || !proves {
		t.Errorf("an Or of OK and the expected error: %s (%s)", v.State, v.StateWhy)
	}
}
