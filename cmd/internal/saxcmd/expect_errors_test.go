package saxcmd

import (
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

// A task that asks for errors on purpose (an invalid parameter, a job that doesn't exist, a wrong key) declares them
// in expect.errors: api-calls-succeed takes them beside the endpoint's own statuses, and neither agent-404s nor
// keyed-execution-friction counts them. Undeclared, the same run fails all three. A declared status on one endpoint
// excuses nothing on another, nor another status, and a docs page's miss stays.
func TestExpectErrors(t *testing.T) {
	const api = "https://api.crawlkit.example"
	deliberate := func(f *sax.Fake) {
		f.Request("POST", api+"/v2/jobs", 422, `{"tier":"nope"}`)
		f.Request("GET", api+"/v2/jobs/job_missing1", 404, "")
		f.Request("GET", api+"/v2/balance", 401, "")
		f.Request("POST", api+"/v2/jobs", 202, `{"tier":"micro"}`)
		f.Request("POST", api+"/v2/jobs/job_7f3a9c21/cancel", 200, "")
		f.Request("GET", api+"/v2/jobs/job_7f3a9c21", 200, "")
	}
	declared := &Expect{Errors: map[string][]int{"POST /v2/jobs": {422}, "GET /v2/jobs/{id}": {404}, "GET /v2/balance": {401}}}
	for _, c := range []struct {
		name     string
		expect   *Expect
		calls    func(f *sax.Fake)
		pass     bool
		want     string // the one unresolved endpoint's Want
		misses   int
		friction int // ErrorsBeforeOK
	}{
		{"undeclared", nil, deliberate, false, "2xx", 1, 3},
		{"declared", declared, deliberate, true, "", 0, 0},
		{"only declared errors, no success", declared, func(f *sax.Fake) {
			f.Request("GET", api+"/v2/balance", 401, "")
		}, false, "2xx", 0, 0},
		{"another status isn't declared", declared, func(f *sax.Fake) {
			f.Request("GET", api+"/v2/balance", 403, "")
			f.Request("POST", api+"/v2/jobs", 202, `{}`)
		}, false, "2xx or 401", 0, 1},
		{"another endpoint isn't declared", &Expect{Errors: map[string][]int{"GET /v2/balance": {401}}}, func(f *sax.Fake) {
			f.Request("GET", api+"/v2/usage", 401, "")
			f.Request("POST", api+"/v2/jobs", 202, `{}`)
		}, false, "2xx", 0, 1},
		{"a miss by a method not declared stays", &Expect{Errors: map[string][]int{"DELETE /v2/jobs/{id}": {404}}}, func(f *sax.Fake) {
			f.Request("GET", api+"/v2/jobs/job_missing1", 404, "")
			f.Request("POST", api+"/v2/jobs", 202, `{}`)
		}, false, "2xx", 1, 1},
		{"a docs page's miss stays", &Expect{Errors: map[string][]int{"* /*": {404}}}, func(f *sax.Fake) {
			f.Request("GET", "https://docs.crawlkit.example/v2/jobs/missing", 404, "")
			f.Request("POST", api+"/v2/jobs", 202, `{}`)
		}, true, "", 1, 0},
		{"with endpoints, both count", &Expect{Endpoints: map[string][]int{"POST /v2/jobs": {201}}, Errors: map[string][]int{"POST /v2/jobs": {409}}}, func(f *sax.Fake) {
			f.Request("POST", api+"/v2/jobs", 201, `{"name":"a"}`)
			f.Request("POST", api+"/v2/jobs", 409, `{"name":"a"}`)
		}, true, "", 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := crawlkit(t)
			cfg.Tasks[0].Expect = c.expect
			if err := cfg.Validate(); err != nil {
				t.Fatal(err)
			}
			passed, _, pk := judgeTask(t, cfg, modeKeyed, c.calls)
			if passed != c.pass {
				t.Errorf("passed %v, api %+v", passed, pk.API)
			}
			if a := pk.API; a == nil || (len(a.Unresolved) == 0) != c.pass || !c.pass && a.Unresolved[0].Want != c.want {
				t.Errorf("api %+v, want unresolved %q", pk.API, c.want)
			}
			if len(pk.Misses) != c.misses {
				t.Errorf("misses %+v, want %d", pk.Misses, c.misses)
			}
			if pk.Friction == nil || pk.Friction.ErrorsBeforeOK != c.friction {
				t.Errorf("friction %+v, want %d errors before the first success", pk.Friction, c.friction)
			}
		})
	}
	if got := want(nil, 401, 422); got != "2xx or 401 or 422" {
		t.Errorf("want %q", got)
	}
	if got := want([]int{201}, 201, 409); got != "201 or 409" {
		t.Errorf("want %q", got)
	}
}

// expect.errors are error statuses only, in the endpoints' syntax.
func TestExpectErrorsRefused(t *testing.T) {
	for _, e := range []*Expect{
		{Errors: map[string][]int{}},
		{Errors: map[string][]int{"GET /v2/balance": {200}}},
		{Errors: map[string][]int{"GET /v2/balance": {}}},
		{Errors: map[string][]int{"balance": {401}}},
	} {
		cfg := crawlkit(t)
		cfg.Tasks[0].Expect = e
		if err := cfg.Validate(); err == nil {
			t.Errorf("%+v: no error", e.Errors)
		}
	}
}

// The check pack's validation proofs still fail agent-404s when the task declares 404 everywhere.
func TestExpectErrorsValidates(t *testing.T) {
	cfg := crawlkit(t)
	cfg.Credential.Secret = "CRAWLKIT_TEST_KEY"
	cfg.Tasks[0].Expect = &Expect{Errors: map[string][]int{"* /*": {404, 500}}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	saxtest.Validate(t, buildSuite(cfg, ".", ".", modeKeyed))
}

// sax's own requests before the first turn (its MCP tools/list, World.Prepare's) are never the agent's calls:
// api-calls-succeed doesn't count or pair them, nor do friction and agent-404s, and alone they're no answer.
func TestPreparedRequestsArentTheAgents(t *testing.T) {
	const api = "https://api.crawlkit.example"
	cfg := crawlkit(t)
	_, _, pk := judgeTask(t, cfg, modeKeyed, func(f *sax.Fake) {
		f.Request("POST", api+"/mcp", 401, `{"jsonrpc":"2.0","id":0,"method":"initialize"}`).By(sax.FromPrepare)
		f.Request("GET", api+"/v2/missing", 404, "").By(sax.FromPrepare)
		f.Request("POST", scrapeURL, 200, `{}`)
	})
	if a := pk.API; a == nil || a.Endpoints != 1 || len(a.Unresolved)+len(a.Excused) != 0 || a.NoAnswer {
		t.Errorf("api %+v", pk.API)
	}
	if len(pk.Misses) != 0 || pk.Friction == nil || pk.Friction.ErrorsBeforeOK != 0 {
		t.Errorf("misses %+v, friction %+v", pk.Misses, pk.Friction)
	}
	_, _, pk = judgeTask(t, cfg, modeKeyed, func(f *sax.Fake) {
		f.Request("POST", api+"/mcp", 200, `{"jsonrpc":"2.0","id":0,"method":"initialize"}`).By(sax.FromPrepare)
	})
	if a := pk.API; a == nil || a.Endpoints != 0 || !a.NoAnswer {
		t.Errorf("prepared only: api %+v", pk.API)
	}
}
