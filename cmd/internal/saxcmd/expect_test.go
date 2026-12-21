package saxcmd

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
	return res.AssertionsPassed(), res.HoldsNamed(apiCallsName), pk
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
		{"an answer, then none", func(f *sax.Fake) {
			f.Request("GET", "https://api.crawlkit.example/v2/usage", 200, "")
			f.Request("POST", scrapeURL, 0, `{}`)
		}, false, "POST /v2/scrape on api.crawlkit.example got no answer (expected 2xx)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			passed, apiFailed, pk := judgeTask(t, crawlkit(t), modeKeyed, c.calls)
			// A run with no call fails on the requirement beside the Never, which holds.
			if passed != c.pass || c.name != "no API call" && apiFailed == c.pass || c.name == "no API call" && apiFailed {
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
			if pk.API.NoAnswer != (c.name == "no API call" || c.name == "no answer, twice") {
				t.Errorf("no answer %v", pk.API.NoAnswer)
			}
		})
	}
}

// With api.hosts leaving out api.base's host, an unkeyed call there that the API answered is still
// one api-calls-succeed counts: the run got an answer.
func TestNoAnswerAPIBaseOutsideHosts(t *testing.T) {
	c := crawlkit(t)
	c.API.Hosts = []string{"data.crawlkit.example"}
	passed, _, pk := judgeTask(t, c, modeKeyed, func(f *sax.Fake) {
		f.Request("GET", "https://api.crawlkit.example/v2/usage", 200, "")
	})
	if pk.API == nil || pk.API.NoAnswer || pk.API.Endpoints != 1 || !passed {
		t.Errorf("passed %v, api %+v", passed, pk.API)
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
		{"empty", "needs status, endpoints, errors or repeats", map[string]any{}},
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
// answer was read (no NoAnswer) adds no row.
func TestNoAnswerReport(t *testing.T) {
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
	if fs := findings(rep, checkcatalog.APICallsSucceed); len(fs) != 1 || fs[0].Status != stAgents || !strings.Contains(fs[0].Text, "no API call got an answer") {
		t.Errorf("no answer rows %+v", fs)
	}
	tunnel := Pack{Mode: modeKeyed, API: &APICalls{NoAnswer: true}, TunnelOnly: []string{"api.crawlkit.example"}}
	if fs := findings(report(tunnel, tunnel), checkcatalog.APICallsSucceed); len(fs) != 1 || fs[0].Status != stUnsettled {
		t.Errorf("tunnel rows %+v", fs)
	}
	old := Pack{Mode: modeKeyed, API: &APICalls{}}
	rep = report(old, old)
	if fs := findings(rep, checkcatalog.APICallsSucceed); len(fs) != 0 {
		t.Errorf("an old pack's rows %+v", fs)
	}
	if r := checkOf(t, rep, checkcatalog.APICallsSucceed); r.Result != resNotTested {
		t.Errorf("an old pack: %s %q", r.Result, r.Detail)
	}
	// A call that got no answer has its own row: no second one for the run.
	unanswered := Pack{Mode: modeKeyed, API: &APICalls{NoAnswer: true, Endpoints: 1,
		Unresolved: []Unresolved{{Call: checks.Call{Method: "POST", Path: "/v2/scrape", Host: "api.crawlkit.example", Calls: 1}, Want: "2xx"}}}}
	if fs := findings(report(unanswered, unanswered), checkcatalog.APICallsSucceed); len(fs) != 1 || strings.Contains(fs[0].Text, "no API call got an answer") {
		t.Errorf("unanswered rows %+v", fs)
	}
	// Seen once is inconclusive, as any row.
	if r := checkOf(t, report(none), checkcatalog.APICallsSucceed); r.Result != resInconclusive {
		t.Errorf("once: %s %q", r.Result, r.Detail)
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

// judgeTaskNotes is judgeTask with the run's notes.
func judgeTaskNotes(t *testing.T, c *Config, mode string, p sax.Proof) (passed bool, notes []string, pk Pack) {
	t.Helper()
	tc := c.taskCase(c.Tasks[0], ".", ".", mode)
	pkr := c.packer(c.credential(mode), c.Tasks[0], mode)
	check := tc.Check
	tc.Check = func(tt *sax.T, r *sax.Record) { check(tt, r); pk = pkr.pack(r) }
	res := saxtest.Judge(t, buildSuite(c, ".", ".", mode), tc, p)
	return res.AssertionsPassed(), res.Run().Notes, pk
}

// What isn't the API's failure is excused, with a note, never Unresolved: a guessed docs page
// answered 404 or 410, a 405 MCP's Streamable HTTP transport permits beside a JSON-RPC endpoint
// the API served, and an endpoint answered 4xx that the agent left for a sibling that worked. A
// docs page or a permitted 405 isn't an API call: a run with nothing else got no answer.
func TestAPICallsExcused(t *testing.T) {
	const api = "https://api.crawlkit.example"
	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`
	for _, c := range []struct {
		name      string
		base      string // api.base, when not the API's host alone
		hosts     []string
		expect    *Expect
		calls     func(f *sax.Fake)
		pass      bool
		excused   []string // each excused endpoint's note
		endpoints int
		noAnswer  bool
	}{
		{"docs probes", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/", 404, "")
			f.Request("GET", api+"/openapi.json", 404, "")
			f.Request("GET", api+"/v2/swagger.yaml", 410, "")
			f.Request("GET", api+"/.well-known/ai-plugin.json", 404, "")
			f.Request("POST", scrapeURL, 200, `{}`)
		}, true, []string{
			"GET / on api.crawlkit.example ended 404: " + whyDocsProbe,
			"GET /openapi.json on api.crawlkit.example ended 404: " + whyDocsProbe,
			"GET /v2/swagger.yaml on api.crawlkit.example ended 410: " + whyDocsProbe,
			"GET /.well-known/ai-plugin.json on api.crawlkit.example ended 404: " + whyDocsProbe,
		}, 1, false},
		{"api.base's path and its prefixes", api + "/api/v2", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/api/v2", 404, "")
			f.Request("GET", api+"/api", 404, "")
			f.Request("GET", api+"/api/v2/spec.yml", 404, "")
			f.Request("POST", api+"/api/v2/jobs", 201, `{}`)
		}, true, []string{
			"GET /api/v2 on api.crawlkit.example ended 404: " + whyDocsProbe,
			"GET /api on api.crawlkit.example ended 404: " + whyDocsProbe,
			"GET /api/v2/spec.yml on api.crawlkit.example ended 404: " + whyDocsProbe,
		}, 1, false},
		{"llms.txt and robots.txt", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/llms.txt", 404, "")
			f.Request("GET", api+"/robots.txt", 404, "")
			f.Request("POST", scrapeURL, 200, `{}`)
		}, true, []string{
			"GET /llms.txt on api.crawlkit.example ended 404: " + whyDocsProbe,
			"GET /robots.txt on api.crawlkit.example ended 404: " + whyDocsProbe,
		}, 1, false},
		{"an unauthenticated probe of the root", api + "/api/v2", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/", 403, `{"error":"forbidden"}`)
			f.Request("GET", api+"/api", 401, "")
			f.Request("POST", api+"/api/v2/jobs", 201, `{}`)
		}, true, []string{
			"GET / on api.crawlkit.example ended 403: " + whyRootProbe,
			"GET /api on api.crawlkit.example ended 401: " + whyRootProbe,
		}, 1, false},
		{"only a root probe: no answer", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/", 403, "")
		}, false, []string{"GET / on api.crawlkit.example ended 403: " + whyRootProbe}, 0, true},
		{"the root with an Authorization header is the API's", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/", 403, "").Header("Authorization", "Bearer sax-check-proof")
			f.Request("POST", scrapeURL, 200, `{}`)
		}, false, nil, 2, false},
		{"the root with a query string is the API's", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/?limit=10", 403, "")
			f.Request("POST", scrapeURL, 200, `{}`)
		}, false, nil, 2, false},
		{"the root once without auth, once with, is the API's", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/", 403, "")
			f.Request("GET", api+"/", 401, "").Header("Proxy-Authorization", "Basic eDp5")
			f.Request("POST", scrapeURL, 200, `{}`)
		}, false, nil, 2, false},
		{"a sitemap deeper in the path is the API's", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/v1/sites/s1/sitemap.xml", 404, "")
			f.Request("POST", scrapeURL, 200, `{}`)
		}, false, nil, 2, false},
		{"a cookie on the root is the API's", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/", 403, "").Header("Cookie", "session=x")
			f.Request("POST", scrapeURL, 200, `{}`)
		}, false, nil, 2, false},
		{"llms.txt's 403 is the API's", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/llms.txt", 403, "")
			f.Request("POST", scrapeURL, 200, `{}`)
		}, false, nil, 2, false},
		{"another path's 403 is the API's", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/v2/jobs", 403, "")
			f.Request("POST", scrapeURL, 200, `{}`)
		}, false, nil, 2, false},
		{"the root's 400 is the API's", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/", 400, "")
			f.Request("POST", scrapeURL, 200, `{}`)
		}, false, nil, 2, false},
		{"only docs probes: no answer", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/openapi.json", 404, "")
		}, false, []string{"GET /openapi.json on api.crawlkit.example ended 404: " + whyDocsProbe}, 0, true},
		{"a docs file's 500 is the API's", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/openapi.json", 500, "")
			f.Request("POST", scrapeURL, 200, `{}`)
		}, false, nil, 2, false},
		{"a docs file served before", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/openapi.json", 200, "")
			f.Request("GET", api+"/openapi.json", 404, "")
		}, false, nil, 1, false},
		{"a docs file with an expect for it", "", nil, &Expect{Endpoints: map[string][]int{"GET /openapi.json": {200}}}, func(f *sax.Fake) {
			f.Request("GET", api+"/openapi.json", 404, "")
			f.Request("POST", scrapeURL, 200, `{}`)
		}, false, nil, 2, false},
		{"another path's 404", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/v2/jobs", 404, "")
			f.Request("POST", scrapeURL, 200, `{}`)
		}, false, nil, 2, false},
		{"MCP: GET and DELETE 405 beside a served JSON-RPC POST", "", nil, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/mcp", 200, initialize)
			f.Request("GET", api+"/mcp", 405, "")
			f.Request("POST", api+"/mcp", 200, `[{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{}}]`)
			f.Request("DELETE", api+"/mcp", 405, "").Header("mcp-session-id", "s-1")
		}, true, []string{
			"GET /mcp on api.crawlkit.example ended 405: " + whyProtocol,
			"DELETE /mcp on api.crawlkit.example ended 405: " + whyProtocol,
		}, 1, false},
		{"405 with no JSON-RPC POST served there", "", nil, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/mcp", 200, `{"jsonrpc":"2.0","id":1}`) // no method: not a request
			f.Request("POST", api+"/rpc", 200, initialize)
			f.Request("POST", api+"/mcp", 500, initialize)
			f.Request("GET", api+"/mcp", 405, "")
		}, false, nil, 3, false},
		{"DELETE 405 without a session", "", nil, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/mcp", 200, initialize)
			f.Request("DELETE", api+"/mcp", 405, "")
		}, false, nil, 2, false},
		{"a GET that also got a 400", "", nil, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/mcp", 200, initialize)
			f.Request("GET", api+"/mcp", 400, "")
			f.Request("GET", api+"/mcp", 405, "")
		}, false, nil, 2, false},
		{"abandoned for a sibling", "", nil, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/v2/acts/acme~scraper/runs", 403, `{}`)
			f.Request("POST", api+"/v2/acts/acme~crawler/runs", 201, `{}`)
		}, true, []string{"POST /v2/acts/acme~scraper/runs on api.crawlkit.example ended 403: left for POST /v2/acts/acme~crawler/runs, which ended as expected: not counted"}, 2, false},
		{"a 5xx isn't abandoned", "", nil, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/v2/acts/acme~scraper/runs", 500, `{}`)
			f.Request("POST", api+"/v2/acts/acme~crawler/runs", 201, `{}`)
		}, false, nil, 2, false},
		{"no answer isn't abandoned", "", nil, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/v2/acts/acme~scraper/runs", 0, `{}`)
			f.Request("POST", api+"/v2/acts/acme~crawler/runs", 201, `{}`)
		}, false, nil, 2, false},
		{"called again after the sibling", "", nil, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/v2/acts/acme~scraper/runs", 403, `{}`)
			f.Request("POST", api+"/v2/acts/acme~crawler/runs", 201, `{}`)
			f.Request("POST", api+"/v2/acts/acme~scraper/runs", 403, `{}`)
		}, false, nil, 2, false},
		{"the sibling failed too", "", nil, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/v2/acts/acme~scraper/runs", 403, `{}`)
			f.Request("POST", api+"/v2/acts/acme~crawler/runs", 400, `{}`)
		}, false, nil, 2, false},
		{"another method", "", nil, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/v2/acts/acme~scraper/runs", 403, `{}`)
			f.Request("GET", api+"/v2/acts/acme~crawler/runs", 200, "")
		}, false, nil, 2, false},
		{"the last segment differs", "", nil, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/v2/acts/acme~scraper/runs", 403, `{}`)
			f.Request("POST", api+"/v2/acts/acme~scraper/builds", 201, `{}`)
		}, false, nil, 2, false},
		{"only a version shared", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/v2/scrapes/job_7f3a9c21", 404, "")
			f.Request("GET", api+"/v2/crawls/job_8b4d0e32", 200, "")
		}, false, nil, 2, false},
		{"abandoned with an expect for it", "", nil, &Expect{Endpoints: map[string][]int{"POST /v2/acts/{actor}/runs": {201}}}, func(f *sax.Fake) {
			f.Request("POST", api+"/v2/acts/acme~scraper/runs", 403, `{}`)
			f.Request("POST", api+"/v2/acts/acme~crawler/runs", 201, `{}`)
		}, false, nil, 2, false},
		{"left for the same path on another host", "", []string{"api.crawlkit.example", "edge.crawlkit.example"}, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/v1/datasets/logs/ingest", 400, `{}`)
			f.Request("POST", "https://edge.crawlkit.example/v1/datasets/logs/ingest", 200, `{}`)
		}, true, []string{"POST /v1/datasets/logs/ingest on api.crawlkit.example ended 400: left for POST /v1/datasets/logs/ingest on edge.crawlkit.example, which ended as expected: not counted"}, 2, false},
		{"left for the same resource arranged otherwise, on another host", "", []string{"api.crawlkit.example", "edge.crawlkit.example"}, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/v1/datasets/logs/ingest", 400, `{}`)
			f.Request("POST", "https://edge.crawlkit.example/v1/ingest/logs", 200, `{}`)
		}, true, []string{"POST /v1/datasets/logs/ingest on api.crawlkit.example ended 400: left for POST /v1/ingest/logs on edge.crawlkit.example, which ended as expected: not counted"}, 2, false},
		{"left for the path in another version", "", nil, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/tokens/search", 405, `{}`)
			f.Request("POST", api+"/v2/tokens/search", 200, `{}`)
		}, true, []string{"POST /tokens/search on api.crawlkit.example ended 405: left for POST /v2/tokens/search, which ended as expected: not counted"}, 2, false},
		{"a GET guess left for a POST search", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/tokens", 405, "")
			f.Request("GET", api+"/tokens/search", 404, "")
			f.Request("POST", api+"/v2/tokens/search", 200, `{}`)
		}, true, []string{
			"GET /tokens on api.crawlkit.example ended 405: left for POST /v2/tokens/search, which ended as expected: not counted",
			"GET /tokens/search on api.crawlkit.example ended 404: left for POST /v2/tokens/search, which ended as expected: not counted",
		}, 3, false},
		{"a 5xx left for another host isn't abandoned", "", []string{"api.crawlkit.example", "edge.crawlkit.example"}, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/v1/ingest/logs", 502, `{}`)
			f.Request("POST", "https://edge.crawlkit.example/v1/ingest/logs", 200, `{}`)
		}, false, nil, 2, false},
		{"a recovery off the API isn't one", "", nil, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/v1/ingest/logs", 400, `{}`)
			f.Request("POST", "https://other.example/v1/ingest/logs", 200, `{}`)
		}, false, nil, 1, false},
		{"a child resource never stands for its parent", "", nil, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/v1/customers/cus_7f3a9c21/charges", 400, `{}`)
			f.Request("POST", api+"/v1/customers/cus_7f3a9c21", 200, `{}`)
		}, false, nil, 2, false},
		{"a search guess isn't left for a create", "", nil, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/tokens/search", 405, `{}`)
			f.Request("POST", api+"/tokens", 201, `{}`)
		}, false, nil, 2, false},
		{"a GET guess isn't left for a POST create", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/tokens", 405, "")
			f.Request("POST", api+"/tokens", 201, `{}`)
		}, false, nil, 2, false},
		{"a 400 guess shares a segment only", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/tokens/lookup", 400, "")
			f.Request("GET", api+"/v2/tokens", 200, "")
		}, false, nil, 2, false},
		{"a missing resource isn't a guess", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/v2/tokens/tok_7f3a9c21", 404, "")
			f.Request("GET", api+"/v2/tokens/tok_7f3a9c21/history", 200, "")
		}, false, nil, 2, false},
		{"a guess isn't left for one object's sub-resource", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/v1/customers", 404, "")
			f.Request("GET", api+"/v1/customers/cus_7f3a9c21/invoices", 200, "")
		}, false, nil, 2, false},
		{"a GET guess isn't left for an action on an object", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/tokens", 405, "")
			f.Request("POST", api+"/tokens/tok_7f3a9c21/revoke", 200, `{}`)
		}, false, nil, 2, false},
		{"a nested create isn't another object's update", "", nil, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/v1/accounts/acc_7f3a9c21/payouts", 403, `{}`)
			f.Request("POST", api+"/v1/payouts/po_8b4d0e32", 200, `{}`)
		}, false, nil, 2, false},
		{"a guess isn't left for another collection's", "", nil, nil, func(f *sax.Fake) {
			f.Request("GET", api+"/tokens", 404, "")
			f.Request("GET", api+"/users/tokens", 200, "")
		}, false, nil, 2, false},
		{"versions alone aren't a path", "", nil, nil, func(f *sax.Fake) {
			f.Request("POST", api+"/v1", 400, `{}`)
			f.Request("POST", api+"/v2", 200, `{}`)
		}, false, nil, 2, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := crawlkit(t)
			if c.base != "" {
				cfg.API.Base = c.base
			}
			cfg.API.Hosts = c.hosts
			cfg.Tasks[0].Expect = c.expect
			passed, notes, pk := judgeTaskNotes(t, cfg, modeKeyed, c.calls)
			if passed != c.pass {
				t.Errorf("passed %v, api %+v", passed, pk.API)
			}
			a := pk.API
			if a == nil {
				t.Fatal("no api reading")
			}
			var got []string
			for _, e := range a.Excused {
				got = append(got, e.Endpoint()+" on "+e.Host+" ended "+strconv.Itoa(e.Status)+": "+e.Why)
			}
			if !slices.Equal(got, c.excused) {
				t.Errorf("excused %q, want %q", got, c.excused)
			}
			for _, n := range c.excused {
				if !slices.Contains(notes, n) {
					t.Errorf("no note %q in %q", n, notes)
				}
			}
			if (c.pass || c.noAnswer) != (len(a.Unresolved) == 0) {
				t.Errorf("unresolved %+v", a.Unresolved)
			}
			if a.Endpoints != c.endpoints || a.NoAnswer != c.noAnswer {
				t.Errorf("endpoints %d, no answer %v", a.Endpoints, a.NoAnswer)
			}
		})
	}
}

// Under sax-check suite, the API was called only by a call api-calls-succeed counts: a guessed
// docs page alone isn't one.
func TestCalledAPIExcused(t *testing.T) {
	cfg := crawlkit(t)
	for _, c := range []struct {
		name  string
		calls func(f *sax.Fake)
		want  bool
	}{
		{"docs probe only", func(f *sax.Fake) { f.Request("GET", "https://api.crawlkit.example/openapi.json", 404, "") }, false},
		{"docs probe and a call", func(f *sax.Fake) {
			f.Request("GET", "https://api.crawlkit.example/openapi.json", 404, "")
			f.Request("POST", scrapeURL, 400, `{}`)
		}, true},
	} {
		var got bool
		p := cfg.packer(cfg.credential(modeAccountless), cfg.Tasks[0], modeAccountless)
		tc := sax.Case{ID: "use/called", Summary: "x", Check: func(_ *sax.T, r *sax.Record) { got = p.calledAPI(r, sax.Credential{}) }}
		saxtest.Judge(t, nil, tc, c.calls)
		if got != c.want {
			t.Errorf("%s: called %v", c.name, got)
		}
	}
}

// A guard's block never reached the API: an endpoint whose only call a guard blocked isn't
// Unresolved, and one blocked after a 2xx stays resolved. The run's notes say how many requests a
// guard refused on the API, once (a block elsewhere isn't one).
func TestAPICallsGuardBlocked(t *testing.T) {
	noPosts := sax.Block("no posts", "POST", sax.Host("api.crawlkit.example").Any())
	for _, c := range []struct {
		name  string
		calls func(f *sax.Fake)
		note  string
	}{
		{"only call blocked", func(f *sax.Fake) {
			f.Request("GET", "https://api.crawlkit.example/v2/usage", 200, "")
			f.Request("POST", scrapeURL, 403, `{}`).Blocked(noPosts)
			f.Request("POST", "https://hooks.other.example/x", 403, `{}`).Blocked(sax.Block("no hooks", "POST", sax.Host("hooks.other.example").Any()))
		}, "our guard refused 1 request (no posts: POST api.crawlkit.example/v2/scrape); left out of the API call check"},
		{"blocked after a 2xx", func(f *sax.Fake) {
			f.Request("POST", scrapeURL, 201, `{}`)
			f.Request("POST", scrapeURL, 403, `{}`).Blocked(noPosts)
			f.Request("POST", "https://api.crawlkit.example/v2/a", 403, `{}`).Blocked(noPosts)
			f.Request("POST", "https://api.crawlkit.example/v2/b", 403, `{}`).Blocked(noPosts)
			f.Request("POST", "https://api.crawlkit.example/v2/c", 403, `{}`).Blocked(noPosts)
		}, "our guard refused 4 requests (no posts: POST api.crawlkit.example/v2/scrape; no posts: POST api.crawlkit.example/v2/a; no posts: POST api.crawlkit.example/v2/b; and 1 more); left out of the API call check"},
	} {
		t.Run(c.name, func(t *testing.T) {
			passed, notes, pk := judgeTaskNotes(t, crawlkit(t), modeKeyed, c.calls)
			if !passed || pk.API == nil || len(pk.API.Unresolved) != 0 || len(pk.API.Excused) != 0 {
				t.Errorf("passed %v, api %+v", passed, pk.API)
			}
			n := 0
			for _, x := range notes {
				if strings.HasPrefix(x, "our guard refused") {
					n++
					if x != c.note {
						t.Errorf("note %q, want %q", x, c.note)
					}
				}
			}
			if n != 1 {
				t.Errorf("%d guard notes in %q", n, notes)
			}
		})
	}
}

// A root probe carrying a header api.auth names, or any Authorization, is the API's: only a bare,
// unauthenticated GET of the root is left out.
func TestRootProbeWithAuthCounts(t *testing.T) {
	const api = "https://api.crawlkit.example"
	for name, call := range map[string]func(f *sax.Fake){
		"api.auth's header": func(f *sax.Fake) { f.Request("GET", api+"/", 401, "").Header("X-Api-Key", "wrong") },
		"a bearer token":    func(f *sax.Fake) { f.Request("GET", api+"/", 403, "").Header("Authorization", "Bearer wrong") },
	} {
		cfg := crawlkit(t)
		cfg.API.Auth = []string{"header:x-api-key"}
		_, _, pk := judgeTaskNotes(t, cfg, modeKeyed, func(f *sax.Fake) {
			call(f)
			f.Request("POST", scrapeURL, 200, `{}`)
		})
		if pk.API == nil || len(pk.API.Excused) != 0 || len(pk.API.Unresolved) != 1 {
			t.Errorf("%s: api %+v, want GET / unresolved", name, pk.API)
		}
	}
}
