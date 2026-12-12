package main

import (
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/saxtest"
)

const scrapeURL = "https://api.crawlkit.example/v2/scrape"

// judgeTask judges a fake run of c's first task in mode with its Check: whether the run passed,
// whether api-calls-succeed is what failed it, and the pack.
func judgeTask(t *testing.T, c *Config, mode string, p sax.Proof) (passed, apiFailed bool, pk Pack) {
	t.Helper()
	tc := c.taskCase(c.Tasks[0], ".", ".", mode)
	pkr := c.packer(c.credential(mode), c.Tasks[0], mode)
	if c.Tasks[0].Accountless {
		pkr = c.packer(sax.Credential{}, c.Tasks[0], mode)
	}
	check := tc.Check
	tc.Check = func(tt *sax.T, r *sax.Record) { check(tt, r); pk = pkr.pack(r) }
	res := saxtest.Judge(t, buildSuite(c, ".", ".", mode), tc, p)
	return res.Passed(), res.HoldsNamed(apiCallsName), pk
}

// api-calls-succeed on made-up APIs: an endpoint whose last call failed fails the run; a failure
// a later success on the same endpoint resolves doesn't; a GraphQL error in a 200 is a failure;
// a docs page on the API's host isn't the API.
func TestAPICallsSucceed(t *testing.T) {
	for _, c := range []struct {
		name  string
		calls func(f *sax.Fake)
		pass  bool
		text  string // the report's row for the run's one unresolved endpoint
	}{
		{"unresolved 400", func(f *sax.Fake) {
			f.Request("GET", "https://api.crawlkit.example/v2/usage", 200, "")
			f.Request("POST", scrapeURL, 400, `{}`).Response(`{"error":"url is required"}`)
		}, false, `POST /v2/scrape on api.crawlkit.example ended 400 (expected 2xx): {"error":"url is required"}`},
		{"400 then 201", func(f *sax.Fake) {
			f.Request("POST", scrapeURL, 400, `{}`)
			f.Request("POST", scrapeURL, 201, `{"url":"https://example.com"}`)
		}, true, ""},
		{"GraphQL error in a 200", func(f *sax.Fake) {
			f.Request("POST", "https://api.crawlkit.example/graphql", 200, `{"query":"mutation { scrape(url: \"x\") { id } }"}`).
				Response(`{"errors":[{"message":"url is invalid"}],"data":null}`)
		}, false, `POST /graphql mutation on api.crawlkit.example ended 200 with a GraphQL error: {"errors":[{"message":"url is invalid"}],"data":null}`},
		{"no answer, twice", func(f *sax.Fake) {
			f.Request("POST", scrapeURL, 0, `{}`)
			f.Request("POST", scrapeURL, 0, `{}`)
		}, false, "POST /v2/scrape on api.crawlkit.example got no answer (expected 2xx) after 2 calls"},
		{"docs on the API host", func(f *sax.Fake) {
			f.Request("GET", "https://api.crawlkit.example/docs/scrape", 404, "")
			f.Request("POST", scrapeURL, 200, `{}`)
		}, true, ""},
		{"no API call", func(f *sax.Fake) {}, false, ""},
		// Recovery on another endpoint: a path that isn't there (a 404 with no ID, or a 405), then
		// a later call elsewhere served a 2xx, whatever its method.
		{"wrong path, then another endpoint", func(f *sax.Fake) {
			f.Request("GET", "https://api.crawlkit.example/v1/query", 404, "")
			f.Request("POST", "https://api.crawlkit.example/v2/query", 200, `{}`)
		}, true, ""},
		{"wrong method, then another endpoint", func(f *sax.Fake) {
			f.Request("PUT", scrapeURL, 405, `{}`)
			f.Request("POST", "https://api.crawlkit.example/v2/crawl", 201, `{}`)
		}, true, ""},
		{"wrong path after the success", func(f *sax.Fake) {
			f.Request("POST", "https://api.crawlkit.example/v2/query", 200, `{}`)
			f.Request("GET", "https://api.crawlkit.example/v1/query", 404, "")
		}, false, "GET /v1/query on api.crawlkit.example ended 404 (expected 2xx)"},
		{"a missing resource isn't a wrong path", func(f *sax.Fake) {
			f.Request("GET", "https://api.crawlkit.example/v2/jobs/job_7f3a9c21", 404, "")
			f.Request("GET", "https://api.crawlkit.example/v2/usage", 200, "")
		}, false, "GET /v2/jobs/{id} on api.crawlkit.example ended 404 (expected 2xx)"},
		{"a rejected request isn't a wrong path", func(f *sax.Fake) {
			f.Request("POST", scrapeURL, 422, `{}`)
			f.Request("POST", "https://api.crawlkit.example/v2/crawl", 201, `{}`)
		}, false, "POST /v2/scrape on api.crawlkit.example ended 422 (expected 2xx)"},
		{"a path once served isn't a wrong path", func(f *sax.Fake) {
			f.Request("GET", "https://api.crawlkit.example/v2/usage", 200, "")
			f.Request("GET", "https://api.crawlkit.example/v2/usage", 404, "")
			f.Request("GET", "https://api.crawlkit.example/v2/jobs", 200, "")
		}, false, "GET /v2/usage on api.crawlkit.example ended 404 (expected 2xx) after 2 calls"},
	} {
		t.Run(c.name, func(t *testing.T) {
			passed, apiFailed, pk := judgeTask(t, crawlkit(t), modeKeyed, c.calls)
			// A run with no call fails on the requirement beside the Never, which holds.
			if passed != c.pass || apiFailed == c.pass && c.name != "no API call" {
				t.Errorf("passed %v, api-calls-succeed failed it %v", passed, apiFailed)
			}
			if pk.API == nil {
				t.Fatal("a keyed run's pack has no api reading")
			}
			switch {
			case c.text == "" && len(pk.API.Unresolved) != 0:
				t.Errorf("unresolved %+v", pk.API.Unresolved)
			case c.text != "" && (len(pk.API.Unresolved) != 1 || unresolvedText(pk.API.Unresolved[0]) != c.text):
				t.Errorf("unresolved %+v, want %q", pk.API.Unresolved, c.text)
			}
			if strings.HasPrefix(c.name, "wrong") && c.pass && (len(pk.API.Elsewhere) != 1 || pk.API.Elsewhere[0].By == "" || pk.API.Elsewhere[0].Body != "") {
				t.Errorf("elsewhere %+v", pk.API.Elsewhere)
			}
			if pk.API.NoAnswer != (c.name == "no API call" || c.name == "no answer, twice") {
				t.Errorf("no answer %v", pk.API.NoAnswer)
			}
		})
	}
}

// Keyless runs aren't held to it: the API's auth answer is what's expected there.
func TestAPICallsSucceedKeyless(t *testing.T) {
	passed, apiFailed, pk := judgeTask(t, crawlkit(t), modeKeyless, func(f *sax.Fake) {
		f.Request("POST", scrapeURL, 401, `{}`).Response(`{"error":"invalid api key"}`)
		f.Request("POST", scrapeURL, 400, `{}`)
	})
	if !passed || apiFailed || pk.API != nil {
		t.Errorf("keyless: passed %v, api failed %v, api %+v", passed, apiFailed, pk.API)
	}
}

// Accountless runs are held to it like keyed ones, on the accountless endpoints' hosts only: the
// keyed API's auth answer is expected there, as in a keyless run.
func TestAPICallsSucceedAccountless(t *testing.T) {
	c := crawlkit(t)
	c.Accountless = &Accountless{Name: "instant scrape", Endpoints: []string{"POST claim.crawlkit.example/v1/identity"}}
	c.Tasks = []Task{{ID: "quick", Accountless: true, Prompt: "Scrape a page without an account."}}
	passed, apiFailed, pk := judgeTask(t, c, modeAccountless, func(f *sax.Fake) {
		f.Request("GET", scrapeURL, 401, "") // the keyed API, without a key: not a failure here
		f.Request("POST", "https://claim.crawlkit.example/v1/identity", 400, `{}`)
	})
	if passed || !apiFailed || pk.API == nil || len(pk.API.Unresolved) != 1 {
		t.Errorf("accountless: passed %v, api failed %v, api %+v", passed, apiFailed, pk.API)
	}
}

// expect.status replaces any 2xx for every endpoint (an x402 API's 402 passes, and a 200 then
// fails); expect.endpoints replaces it for the endpoints an entry matches (a delete that should
// find nothing), and the other endpoints keep the default.
func TestAPICallsSucceedExpect(t *testing.T) {
	for _, c := range []struct {
		name   string
		expect Expect
		calls  func(f *sax.Fake)
		pass   bool
		want   string // the unresolved endpoint's Want
	}{
		{"402 allowed", Expect{Status: []int{402}}, func(f *sax.Fake) { f.Request("POST", scrapeURL, 402, `{}`) }, true, ""},
		{"200 not expected", Expect{Status: []int{402}}, func(f *sax.Fake) { f.Request("POST", scrapeURL, 200, `{}`) }, false, "402"},
		{"per-endpoint 404", Expect{Endpoints: map[string][]int{"DELETE /v2/jobs/{id}": {404}, "* /v2/jobs/*": {204}}}, func(f *sax.Fake) {
			f.Request("DELETE", "https://api.crawlkit.example/v2/jobs/job_7f3a9c21", 404, "")
			f.Request("POST", scrapeURL, 200, `{}`)
		}, true, ""},
		{"404 elsewhere", Expect{Endpoints: map[string][]int{"DELETE /v2/jobs/{id}": {404}}}, func(f *sax.Fake) {
			f.Request("DELETE", "https://api.crawlkit.example/v2/jobs/job_7f3a9c21", 404, "")
			f.Request("GET", "https://api.crawlkit.example/v2/jobs", 404, "")
		}, false, "2xx"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := crawlkit(t)
			cfg.Tasks[0].Expect = &c.expect
			passed, _, pk := judgeTask(t, cfg, modeKeyed, c.calls)
			if passed != c.pass {
				t.Errorf("passed %v, unresolved %+v", passed, pk.API)
			}
			if !c.pass && (pk.API == nil || len(pk.API.Unresolved) != 1 || pk.API.Unresolved[0].Want != c.want) {
				t.Errorf("unresolved %+v, want %q", pk.API, c.want)
			}
		})
	}
	// Several entries match: any of their statuses, sorted, each once.
	e := &Expect{Status: []int{200}, Endpoints: map[string][]int{"DELETE /v2/jobs/{id}": {404, 204}, "* /v2/jobs/*": {204}}}
	if got := want(statuses(e, "DELETE", "/v2/jobs/{id}")); got != "204 or 404" {
		t.Errorf("want %q", got)
	}
	if got := want(statuses(e, "GET", "/v2/usage")); got != "200" {
		t.Errorf("want %q", got)
	}
}

// GETs confirming what the agent itself deleted (404 on the exact URL a served DELETE removed)
// decide nothing by default, and their 404 is no recovered error: alone they pass, and they never
// resolve an earlier failure on the endpoint (another ID's, or the same resource's before the
// DELETE); an expect naming statuses for the GET (per endpoint or task-wide) decides instead.
func TestAPICallsAfterDelete(t *testing.T) {
	const job = "https://api.crawlkit.example/v2/jobs/job_7f3a9c21"
	check := func(f *sax.Fake) {
		f.Request("POST", "https://api.crawlkit.example/v2/jobs", 201, `{}`)
		f.Request("GET", "https://api.crawlkit.example/v2/jobs/job_0000aaaa", 404, "")
		f.Request("GET", "https://api.crawlkit.example/v2/jobs/job_0000aaaa", 200, "")
		f.Request("DELETE", job, 200, "")
		f.Request("GET", job, 404, "")
	}
	for _, c := range []struct {
		name   string
		expect *Expect
		calls  func(f *sax.Fake)
		pass   bool
	}{
		{"default", nil, check, true},
		{"expect names 200 for the GET", &Expect{Endpoints: map[string][]int{"GET /v2/jobs/{id}": {200}}}, check, false},
		{"task-wide expect", &Expect{Status: []int{200, 201}}, check, false},
		{"another ID", nil, func(f *sax.Fake) {
			f.Request("DELETE", job, 200, "")
			f.Request("GET", "https://api.crawlkit.example/v2/jobs/job_8b4d0e32", 404, "")
		}, false},
		{"the GET was broken before the delete", nil, func(f *sax.Fake) {
			f.Request("POST", "https://api.crawlkit.example/v2/jobs", 201, `{}`)
			f.Request("GET", job, 404, "")
			f.Request("DELETE", job, 204, "")
			f.Request("GET", job, 404, "")
		}, false},
		{"no delete: another endpoint's success resolves nothing", nil, func(f *sax.Fake) {
			f.Request("GET", "https://api.crawlkit.example/v2/usage", 500, "")
			f.Request("GET", "https://api.crawlkit.example/v2/jobs", 200, "")
		}, false},
		{"an idempotent delete after another ID's 404", nil, func(f *sax.Fake) {
			f.Request("GET", "https://api.crawlkit.example/v2/jobs/job_8b4d0e32", 404, "")
			f.Request("DELETE", job, 204, "")
			f.Request("GET", job, 404, "")
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := crawlkit(t)
			cfg.Tasks[0].Expect = c.expect
			passed, _, pk := judgeTask(t, cfg, modeKeyed, c.calls)
			if passed != c.pass {
				t.Fatalf("passed %v, %+v", passed, pk.API)
			}
			if c.name == "default" {
				// The earlier 404 on another job is still a recovered error; the confirming one isn't.
				rec := pk.API.Recovered
				if len(rec) != 1 || rec[0].Endpoint() != "GET /v2/jobs/{id}" || len(rec[0].Errors) != 1 || rec[0].Errors[0] != (checks.ErrorCount{Status: 404, N: 1}) {
					t.Errorf("recovered %+v", rec)
				}
			}
		})
	}
}

// The requirement validates: its proof breaks it even when the task expects 500, on an
// accountless host given as *.domain, and under api.base's path on a host the docs share.
func TestAPICallsSucceedValidates(t *testing.T) {
	keyed := func() *Config {
		c := crawlkit(t)
		c.Credential.Secret = "CRAWLKIT_TEST_KEY"
		return c
	}
	c := keyed()
	c.Tasks[0].Expect = &Expect{Status: []int{200, 500}}
	saxtest.Validate(t, buildSuite(c, ".", ".", modeKeyed))

	c = keyed()
	c.API = &API{Base: "https://crawlkit.example/api/v2", Auth: []string{"bearer"}}
	c.Docs = []string{"https://crawlkit.example/docs/"}
	saxtest.Validate(t, buildSuite(c, ".", ".", modeKeyed))
	p := c.packer(c.credential(modeKeyed), c.Tasks[0], modeKeyed)
	for raw, want := range map[string]bool{"https://crawlkit.example/api/v2/scrape": true, "https://crawlkit.example/pricing": false} {
		if got := p.apiURL(mustURL(t, raw)); got != want {
			t.Errorf("apiURL(%s) = %v", raw, got)
		}
	}

	c = crawlkit(t)
	c.Accountless = &Accountless{Name: "instant scrape", Endpoints: []string{"POST *.claim.crawlkit.example/v1/identity"}}
	c.Tasks = []Task{{ID: "quick", Accountless: true, Prompt: "Scrape a page without an account."}}
	saxtest.Validate(t, buildSuite(c, filepath.Dir(examplePath), ".", modeAccountless))
	ap := c.packer(sax.Credential{}, c.Tasks[0], modeAccountless)
	if !slices.Contains(ap.callHosts, "*.claim.crawlkit.example") || !ap.apiURL(mustURL(t, "https://eu.claim.crawlkit.example/v1/identity")) {
		t.Errorf("accountless hosts %v", ap.callHosts)
	}
	// Its proof is a call api-calls-succeed reads: on a subdomain of the "*." host.
	ap.callHosts = []string{"*.claim.crawlkit.example"}
	var a *APICalls
	saxtest.Judge(t, nil, sax.Case{ID: "use/proof", Summary: "x", Check: func(_ *sax.T, r *sax.Record) { a = ap.apiCalls(r) }}, ap.proof())
	if a == nil || len(a.Unresolved) != 1 {
		t.Errorf("proof on a wildcard host: %+v", a)
	}
}

// expect is checked at load: empty lists, statuses outside 100-599, a bad endpoint key.
func TestExpectRefused(t *testing.T) {
	for _, c := range []struct {
		name, want string
		expect     map[string]any
	}{
		{"empty", "needs status or endpoints", map[string]any{}},
		{"empty status", "at least one status, or leave it out", map[string]any{"status": []int{}}},
		{"empty endpoints", "at least one entry", map[string]any{"endpoints": map[string]any{}}},
		{"status 99", "99 isn't an HTTP status", map[string]any{"status": []int{99}}},
		{"status 600", "600 isn't an HTTP status", map[string]any{"status": []int{600}}},
		{"no method", `must be "METHOD /path"`, map[string]any{"endpoints": map[string]any{"/v1/agents": []int{201}}}},
		{"trailing space", `must be "METHOD /path"`, map[string]any{"endpoints": map[string]any{"POST /v1/agents ": []int{201}}}},
		{"endpoint without statuses", "at least one status", map[string]any{"endpoints": map[string]any{"POST /v1/agents": []int{}}}},
		{"unknown field", "unknown field", map[string]any{"statuses": []int{200}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := LoadConfig(writeConfig(t, func(m map[string]any) { m["tasks"].([]any)[0].(map[string]any)["expect"] = c.expect }))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err %v, want %q", err, c.want)
			}
		})
	}
	if _, err := LoadConfig(writeConfig(t, func(m map[string]any) {
		m["tasks"].([]any)[0].(map[string]any)["expect"] = map[string]any{"status": []int{200, 402}, "endpoints": map[string]any{"DELETE /v1/jobs/{id}": []int{404}}}
	})); err != nil {
		t.Errorf("a valid expect: %v", err)
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// The report: an unresolved endpoint in one run is "Observed once" (inconclusive); in two runs of
// one harness "Agents hit this" (fail), with each column's runs that passed; two tasks expecting
// different statuses of one endpoint are two rows; a Run stage with such a row never reads "No
// scraped is a run's first request to the API, served: a run that reached it.
var scraped = []checks.FirstRequest{{Endpoint: "POST /v2/scrape", Host: "api.crawlkit.example", Auth: "bearer", Placeholder: true, Status: 200}}

// issues found"; keyless runs, or keyed runs judged before the check, leave it not tested.
func TestAPICallsSucceedReport(t *testing.T) {
	bad := Pack{Mode: modeKeyed, API: &APICalls{Unresolved: []Unresolved{{Call: checks.Call{Method: "POST", Path: "/v2/scrape",
		Host: "api.crawlkit.example", Status: 400, Body: `{"error":"url is required"}`, Calls: 1}, Want: "2xx"}}}}
	other := bad
	other.API = &APICalls{Unresolved: []Unresolved{{Call: bad.API.Unresolved[0].Call, Want: "201"}}}
	clean := Pack{Mode: modeKeyed, API: &APICalls{Endpoints: 1}, First: scraped}
	report := func(mode string, runs ...taskRun) *Report {
		b := newBuilder(crawlkit(t), mode)
		for _, r := range runs {
			b.runs = append(b.runs, r)
			b.nByH[r.harness]++
		}
		b.addRuns(nil, false)
		return b.finish()
	}
	rep := report(modeKeyed, run3("a", "claude-code", "t", bad), run3("b", "claude-code", "t", clean))
	if r := checkOf(t, rep, checkcatalog.APICallsSucceed); r.Result != resInconclusive ||
		!strings.HasPrefix(r.Detail, "Observed once: POST /v2/scrape on api.crawlkit.example ended 400 (expected 2xx)") {
		t.Errorf("once: %+v", r)
	}
	rep = report(modeKeyed, run3("a", "claude-code", "t", bad), run3("b", "claude-code", "t", bad), run3("c", "codex", "t", clean))
	r := checkOf(t, rep, checkcatalog.APICallsSucceed)
	if r.Result != resFail || !slices.Equal(counts(r), []string{"claude-code passed 0/2", "codex passed 1/1"}) {
		t.Errorf("twice: %s %v", r.Result, counts(r))
	}
	if s := stage(rep, "Run").Summary; !strings.HasPrefix(s, "Agents hit this") {
		t.Errorf("Run summary: %s", s)
	}
	if fs := findings(report(modeKeyed, run3("a", "claude-code", "t1", bad), run3("b", "claude-code", "t2", other)), checkcatalog.APICallsSucceed); len(fs) != 2 {
		t.Errorf("two expectations: %+v", fs)
	}
	if r := checkOf(t, report(modeKeyed, run3("a", "codex", "t", clean)), checkcatalog.APICallsSucceed); r.Result != resPass {
		t.Errorf("clean: %+v", r)
	}
	if got := cheque(checkOf(t, report(modeKeyless, run3("a", "codex", "t", Pack{Mode: modeKeyless})), checkcatalog.APICallsSucceed)); got != "not_tested (keyless runs; needs -keyed)" {
		t.Errorf("keyless: %s", got)
	}
	if got := cheque(checkOf(t, report(modeKeyed, run3("a", "codex", "t", Pack{Mode: modeKeyed})), checkcatalog.APICallsSucceed)); got != "not_tested (runs judged before this check; run -report -rejudge)" {
		t.Errorf("judged before: %s", got)
	}
}

// Answers the task doesn't expect, before an endpoint's last call succeeded, are kept as
// recovered: every one in the run, past the first success too, and none the task expects there
// (a 404 an expect names). Endpoints the API served are kept for spec drift, GraphQL's aside.
func TestAPICallsRecovered(t *testing.T) {
	cfg := crawlkit(t)
	cfg.Tasks[0].Expect = &Expect{Endpoints: map[string][]int{"GET /v2/jobs/{id}": {200, 404}}}
	passed, _, pk := judgeTask(t, cfg, modeKeyed, func(f *sax.Fake) {
		f.Request("POST", scrapeURL, 422, `{}`).Response(`{"error":"url is required"}`)
		f.Request("POST", scrapeURL, 201, `{"url":"https://example.com"}`)
		f.Request("POST", scrapeURL, 422, `{"url":3}`)
		f.Request("POST", scrapeURL, 201, `{"url":"https://example.org"}`)
		f.Request("GET", "https://api.crawlkit.example/v2/jobs/job_7f3a9c21", 404, "")
		f.Request("GET", "https://api.crawlkit.example/v2/jobs/job_7f3a9c21", 200, "")
		f.Request("POST", "https://api.crawlkit.example/graphql", 200, `{"query":"mutation { scrape(url: \"x\") { id } }"}`).
			Response(`{"errors":[{"message":"url is invalid"}],"data":null}`)
		f.Request("POST", "https://api.crawlkit.example/graphql", 200, `{"query":"mutation { scrape(url: \"y\") { id } }"}`).
			Response(`{"data":{"scrape":{"id":"s1"}}}`)
		f.Request("POST", "https://api.crawlkit.example/graphql", 200, `{"id":"persisted-7"}`)
	})
	if !passed || pk.API == nil || len(pk.API.Unresolved) != 0 {
		t.Fatalf("passed %v, %+v", passed, pk.API)
	}
	rec := pk.API.Recovered
	if len(rec) != 2 || rec[0].Endpoint() != "POST /v2/scrape" || len(rec[0].Errors) != 1 ||
		rec[0].Errors[0] != (checks.ErrorCount{Status: 422, N: 2}) || rec[0].Body != "" {
		t.Fatalf("recovered %+v", rec)
	}
	if rec[1].Endpoint() != "POST /graphql mutation" || rec[1].Errors[0].GraphQLError != sax.GraphQLError {
		t.Errorf("GraphQL recovered %+v", rec[1])
	}
	want := []ServedCall{{"POST", "/v2/scrape", "api.crawlkit.example"}, {"GET", "/v2/jobs/{id}", "api.crawlkit.example"}}
	// A call on /graphql that isn't read as GraphQL (a persisted query) isn't spec drift either.
	if !slices.Equal(pk.API.Served, want) {
		t.Errorf("served %+v", pk.API.Served)
	}
}

// Recovered answers are api-calls-succeed's Facts, per endpoint, host and status, with the runs
// that showed them out of those measured and the answers counted; the check still passes.
func TestRecoveredReport(t *testing.T) {
	rec := func(n int) Pack {
		return Pack{Mode: modeKeyed, API: &APICalls{Recovered: []checks.Call{{Method: "POST", Path: "/v2/scrape",
			Host: "api.crawlkit.example", Status: 201, Calls: n + 1, Errors: []checks.ErrorCount{{Status: 422, N: n}}}}}}
	}
	clean := Pack{Mode: modeKeyed, API: &APICalls{Endpoints: 1}, First: scraped}
	b := newBuilder(crawlkit(t), modeKeyed)
	for _, r := range []taskRun{run3("a", "claude-code", "t", rec(2)), run3("b", "claude-code", "t", rec(1)), run3("c", "codex", "t", clean)} {
		b.runs = append(b.runs, r)
		b.nByH[r.harness]++
	}
	b.addRuns(nil, false)
	rep := b.finish()
	r := checkOf(t, rep, checkcatalog.APICallsSucceed)
	want := "POST /v2/scrape on api.crawlkit.example answered 422 before succeeding in 2/3 runs (3 answers)"
	if r.Result != resPass || r.Detail != want {
		t.Errorf("result %s, detail %q", r.Result, r.Detail)
	}
	fs := findings(rep, checkcatalog.APICallsSucceed)
	if len(fs) != 1 || fs[0].Status != stFact {
		t.Errorf("rows %+v", fs)
	}
	// An endpoint whose last call ended in a status the task expects that isn't a 2xx.
	gone := Pack{Mode: modeKeyed, API: &APICalls{Recovered: []checks.Call{{Method: "GET", Path: "/v2/jobs/{id}",
		Host: "api.crawlkit.example", Status: 404, Calls: 2, Errors: []checks.ErrorCount{{Status: 500, N: 1}}}}}}
	b = newBuilder(crawlkit(t), modeKeyed)
	b.runs, b.nByH["codex"] = []taskRun{run3("a", "codex", "t", gone)}, 1
	b.addRuns(nil, false)
	if fs := findings(b.finish(), checkcatalog.APICallsSucceed); len(fs) != 1 ||
		fs[0].Text != "GET /v2/jobs/{id} on api.crawlkit.example answered 500 before its last call ended 404 as expected in 1/1 runs (1 answer)" {
		t.Errorf("expected 404: %+v", fs)
	}
}

// A run that got no answer from the API fails api-calls-succeed: two runs of one harness are
// agents hitting it. A tunnel that carried nothing stays Not settled, and a pack from before the
// answer was read (no NoAnswer) adds no row. An endpoint called wrong before another succeeded is
// a Fact, never a failure.
func TestNoAnswerAndElsewhereReport(t *testing.T) {
	report := func(packs ...Pack) *Report {
		b := newBuilder(crawlkit(t), modeKeyed)
		for i, p := range packs {
			r := run3(strconv.Itoa(i), "claude-code", "t", p)
			b.runs = append(b.runs, r)
			b.nByH[r.harness]++
		}
		b.addRuns(nil, false)
		return b.finish()
	}
	none := Pack{Mode: modeKeyed, API: &APICalls{NoAnswer: true}}
	rep := report(none, none)
	if r := checkOf(t, rep, checkcatalog.APICallsSucceed); r.Result != resFail {
		t.Errorf("no answer: %s %q", r.Result, r.Detail)
	}
	if fs := findings(rep, checkcatalog.APICallsSucceed); len(fs) != 1 || fs[0].Status != stAgents || !strings.Contains(fs[0].Text, "made no API call") {
		t.Errorf("no answer rows %+v", fs)
	}
	tunnel := Pack{Mode: modeKeyed, API: &APICalls{NoAnswer: true}, TunnelOnly: []string{"api.crawlkit.example"}}
	if fs := findings(report(tunnel, tunnel), checkcatalog.APICallsSucceed); len(fs) != 1 || fs[0].Status != stUnsettled {
		t.Errorf("tunnel rows %+v", fs)
	}
	old := Pack{Mode: modeKeyed, API: &APICalls{}, First: scraped}
	if fs := findings(report(old, old), checkcatalog.APICallsSucceed); len(fs) != 0 {
		t.Errorf("an old pack's rows %+v", fs)
	}
	elsewhere := Pack{Mode: modeKeyed, First: scraped, API: &APICalls{Endpoints: 2, Elsewhere: []Elsewhere{{Call: checks.Call{Method: "GET",
		Path: "/v1/query", Host: "api.crawlkit.example", Status: 404, Calls: 1}, By: "POST /v2/query on api.crawlkit.example"}}}}
	rep = report(elsewhere, elsewhere)
	r := checkOf(t, rep, checkcatalog.APICallsSucceed)
	want := "GET /v1/query on api.crawlkit.example answered 404, then a call to another endpoint succeeded (POST /v2/query on api.crawlkit.example) in 2/2 runs (2 answers)"
	if r.Result != resPass || r.Detail != want {
		t.Errorf("elsewhere: %s %q", r.Result, r.Detail)
	}
}

// Spec drift: an endpoint keyed runs got served that the configured spec lacks is a Fact of
// first-request-validity, naming the spec's path one leading segment away; one the spec lists,
// an accountless run's, or a report without a configured spec says nothing.
func TestSpecDrift(t *testing.T) {
	spec := probe.ParseSpec("https://api.crawlkit.example/openapi.json", []byte(`{"openapi":"3.0.0","paths":{"/user/credits/info":{"get":{}},"/v2/scrape":{"post":{}}}}`))
	served := func(mode string) Pack {
		return Pack{Mode: mode, First: scraped, API: &APICalls{Endpoints: 3, Served: []ServedCall{{"GET", "/v1/user/credits/info", "api.crawlkit.example"},
			{"POST", "/v2/scrape", "api.crawlkit.example"}, {"GET", "/v2/usage", "api.crawlkit.example"}}}}
	}
	report := func(configured bool, runs ...taskRun) *Report {
		b := newBuilder(crawlkit(t), modeKeyed)
		for _, r := range runs {
			b.runs = append(b.runs, r)
			b.nByH[r.harness]++
		}
		b.addRuns(spec, configured)
		return b.finish()
	}
	rep := report(true, run3("a", "codex", "t", served(modeKeyed)), run3("b", "codex", "t", Pack{Mode: modeKeyed, First: scraped, API: &APICalls{Endpoints: 1}}))
	var texts []string
	for _, f := range findings(rep, checkcatalog.FirstRequestValidity) {
		if f.Status == stFact && strings.HasPrefix(f.Text, "spec drift") {
			texts = append(texts, f.Text)
		}
	}
	want := []string{
		"spec drift: GET /v1/user/credits/info on api.crawlkit.example succeeded but isn't in the OpenAPI spec, which lists GET /user/credits/info (1/2 runs)",
		"spec drift: GET /v2/usage on api.crawlkit.example succeeded but isn't in the OpenAPI spec (1/2 runs)",
	}
	if !slices.Equal(texts, want) {
		t.Errorf("rows %q", texts)
	}
	if r := checkOf(t, rep, checkcatalog.FirstRequestValidity); r.Result != resPass || !strings.HasPrefix(r.Detail, "spec drift: GET /v1/user") {
		t.Errorf("result %s, detail %q", r.Result, r.Detail)
	}
	for name, rep := range map[string]*Report{
		"not configured": report(false, run3("a", "codex", "t", served(modeKeyed))),
		"accountless":    report(true, run3("a", "codex", "t", served(modeAccountless))),
	} {
		for _, f := range findings(rep, checkcatalog.FirstRequestValidity) {
			if strings.HasPrefix(f.Text, "spec drift") {
				t.Errorf("%s: %s", name, f.Text)
			}
		}
	}
}
