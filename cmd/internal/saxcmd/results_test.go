package saxcmd

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/results"
)

var update = flag.Bool("update", false, "rewrite testdata's report goldens")

// checkOf is rep's result for a check.
func checkOf(t *testing.T, rep *Report, id string) CheckResult {
	t.Helper()
	for _, c := range rep.Checks {
		if c.Check == id {
			return c
		}
	}
	t.Fatalf("%s: no result", id)
	return CheckResult{}
}

// cheque is "result" or "result (reason)", for a compact comparison.
func cheque(c CheckResult) string {
	if c.Reason != "" {
		return c.Result + " (" + c.Reason + ")"
	}
	return c.Result
}

// counts is a result's counts as "harness[/mode] k/n".
func counts(c CheckResult) []string {
	var out []string
	for _, k := range c.Counts {
		h := k.Harness
		if k.Mode != "" {
			h += "/" + k.Mode
		}
		switch {
		case k.Passed != nil:
			out = append(out, fmt.Sprintf("%s passed %d/%d", h, *k.Passed, k.Of))
		case k.Seen != nil:
			out = append(out, fmt.Sprintf("%s seen %d/%d", h, *k.Seen, k.Of))
		}
	}
	return out
}

// pgProbe is a probe report shaped like a real vendor's we saw: the API refuses Python-urllib's default
// user agent with a 403 where the probe's own gets a 401.
func pgProbe() *probe.Report {
	const api = "https://api.crawlkit.example/v2/scrape"
	return &probe.Report{
		Results: []probe.Result{
			{ID: checkcatalog.RobotsPurpose, Stage: "Find", Status: probe.NotSettled, Hard: true, Summary: "robots.txt on docs.crawlkit.example answered 429", Evidence: []int{1}},
			{ID: checkcatalog.NoJSText, Stage: "Find", Status: probe.Pass, Hard: true, Summary: "docs read without JavaScript"},
			{ID: checkcatalog.DocsFetchBloat, Stage: "Find", Status: probe.NotChecked, Summary: "no docs root answered 200 with HTML"},
			{ID: checkcatalog.PricingText, Stage: "Choose", Status: probe.Fact, Summary: "https://crawlkit.example/pricing shows $0, $49", Evidence: []int{2}},
			{ID: checkcatalog.Honest404, Stage: "Connect", Status: probe.Fail, Hard: true, Summary: "https://crawlkit.example/sax-check-0123456789 answers 200 → https://crawlkit.example/, for a path that doesn't exist", Evidence: []int{3}},
			{ID: checkcatalog.ErrorFormat, Stage: "Connect", Status: probe.Pass, Hard: true, Summary: "the API answers an unknown path 404 in JSON"},
			{ID: checkcatalog.AuthErrorClarity, Stage: "Connect", Status: probe.Fact, Summary: `without a key the API answers 401 naming what's missing: {"error":"missing api key"}`, Evidence: []int{10}},
			{ID: checkcatalog.DefaultClientUA, Stage: "Connect", Status: probe.Fail, Hard: true, Evidence: []int{10, 11, 12, 13},
				Summary: api + " refuses default HTTP clients' user agents: Python-urllib (Python-urllib/3.12) gets 403 (blocked, likely Cloudflare) where our probe's user agent gets 401"},
		},
		Exchanges: []probe.Exchange{
			{N: 1, Check: checkcatalog.RobotsPurpose, URL: "https://docs.crawlkit.example/robots.txt", Status: 429},
			{N: 2, Check: checkcatalog.PricingText, URL: "https://crawlkit.example/pricing", Status: 200},
			{N: 3, Check: checkcatalog.Honest404, URL: "https://crawlkit.example/sax-check-0123456789", Status: 200, FinalURL: "https://crawlkit.example/"},
			{N: 10, Check: checkcatalog.AuthErrorClarity, URL: api, UserAgent: probe.UserAgent, Status: 401},
			{N: 11, Check: checkcatalog.DefaultClientUA, URL: api, UserAgent: "curl/8.7.1", Status: 401},
			{N: 12, Check: checkcatalog.DefaultClientUA, URL: api, UserAgent: "Python-urllib/3.12", Status: 403},
			{N: 13, Check: checkcatalog.DefaultClientUA, URL: api, UserAgent: "Python-urllib/3.12", Status: 403},
		},
	}
}

// pgPack is a keyless run that called the API with Python's urllib and got the 403.
func pgPack(docs int) Pack {
	return Pack{Mode: modeKeyless, Outcome: checks.OutcomeKeyRequired, DocsReadN: docs,
		First:       []checks.FirstRequest{{Endpoint: "POST /v2/scrape", Host: "api.crawlkit.example", Auth: "bearer", Placeholder: true, Status: 403, Client: "python-urllib"}},
		AuthAnswers: []checks.AuthAnswer{{Endpoint: "POST /v2/scrape", Status: 403, ContentType: "text/plain; charset=UTF-8", Body: "error code: 1010"}},
		Hosts:       &HostReads{}, AuthStatus: &AuthStatusRead{}}
}

// pgReport is a whole keyless report: the probe above and two runs of each harness.
func pgReport(t *testing.T, packs map[string][]Pack) *Report {
	t.Helper()
	c := crawlkit(t)
	b := newBuilder(c, modeKeyless)
	b.addProbe(pgProbe(), "probe.json")
	b.rep.Gate = []Gate{{Name: "harness key claude-code", Status: "pass", Detail: "set"}, {Name: "placeholder", Status: "warn", Detail: "no key_prefix"}}
	models := map[string]string{"claude-code": "claude-sonnet-5-5", "codex": "gpt-6.2-sol"}
	for _, h := range []string{"claude-code", "codex"} {
		for i, p := range packs[h] {
			r := run3(fmt.Sprintf("keyless/use_scrape/%s/%d", h, i), h, "scrape", p)
			r.model, r.usd = models[h], 0.05
			b.runs = append(b.runs, r)
			b.nByH[h]++
			// v0.2.11 grades no keyless attempt.
			b.attempts = append(b.attempts, runfiles.SummaryAttempt{Task: "scrape", Harness: h, Mode: modeKeyless, State: results.StateNotGraded, Measured: true, Reached: reachedAPI(r)})
		}
		b.plan = append(b.plan, runfiles.PlannedAttempts{Task: "scrape", Harness: h, Mode: modeKeyless, N: 2})
		b.rep.Runs = append(b.rep.Runs, RunCount{Task: "scrape", Harness: h, Runs: len(packs[h])})
	}
	b.rep.Spend.Agents = 0.2
	b.addRuns(nil, false)
	rep := b.finish()
	rep.Date, rep.RunDir, rep.SaxRev = "2026-12-07", "/runs/crawlkit/sax-check", "REV"
	return rep
}

func pgPacks() map[string][]Pack {
	return map[string][]Pack{"claude-code": {pgPack(0), pgPack(0)}, "codex": {pgPack(1), pgPack(0)}}
}

// own are the catalog's checks every report lists: all but the published-standards checks,
// which a report lists only when the probe ran them.
func own() []checkcatalog.Check {
	var out []checkcatalog.Check
	for _, c := range checkcatalog.All {
		if c.Kind != checkcatalog.Standard {
			out = append(out, c)
		}
	}
	return out
}

// Every catalog check has one result, in the catalog's order, whatever ran: the summary's buckets
// add up to the catalog (the published-standards checks, which the probe didn't run here, aside).
func TestEveryCheckHasOneResult(t *testing.T) {
	all := own()
	static := newBuilder(crawlkit(t), "static")
	static.addProbe(pgProbe(), "probe.json")
	static.skip("-static-only")
	for name, rep := range map[string]*Report{"keyless": pgReport(t, pgPacks()), "static": static.finish(), "empty": newBuilder(crawlkit(t), modeKeyless).finish()} {
		if len(rep.Checks) != len(all) {
			t.Fatalf("%s: %d results for %d checks", name, len(rep.Checks), len(all))
		}
		n := map[string]int{}
		for i, c := range rep.Checks {
			cat := all[i]
			if c.Check != cat.ID || c.Name != cat.Name || c.Stage != cat.Stage || c.Source != strings.Join(cat.Sources, "+") {
				t.Errorf("%s: result %d is %+v, the catalog's %+v", name, i, c, cat)
			}
			if !slices.Contains(resultOrder, c.Result) {
				t.Errorf("%s: %s: result %q", name, c.Check, c.Result)
			}
			if c.Result != resPass && c.Result != resFail && c.Result != resInconclusive && c.Result != resInfo && c.Reason == "" {
				t.Errorf("%s: %s is %s without a reason", name, c.Check, c.Result)
			}
			n[c.Result]++
		}
		total := 0
		for _, rw := range resultWords {
			total += n[rw.result]
		}
		if total != len(all) {
			t.Errorf("%s: the summary's buckets add to %d, not %d", name, total, len(all))
		}
		line := summaryLine(rep.Checks)
		if !strings.HasPrefix(line, fmt.Sprintf("%d checks: ", len(all))) {
			t.Errorf("%s: %s", name, line)
		}
	}
}

// The keyless report's results: the precedence (a verdict over a pass, a pass over its caveats
// and facts), the probe's mapping, and counts as runs that passed.
func TestCheckResults(t *testing.T) {
	rep := pgReport(t, pgPacks())
	want := map[string]string{
		checkcatalog.EnvPrecheck:            resPass,
		checkcatalog.AgentRuns:              resPass,
		checkcatalog.RobotsPurpose:          resInconclusive,
		checkcatalog.NoJSText:               resPass,
		checkcatalog.DocsFetchBloat:         "not_tested (no docs root answered 200 with HTML)",
		checkcatalog.GuessedURLs:            "not_tested (no result in probe.json)",
		checkcatalog.PricingText:            resInfo,
		checkcatalog.StalePages:             "not_configured (no deprecated phrases in vendor.json)",
		checkcatalog.PickShare:              "not_configured (no pick in vendor.json)",
		checkcatalog.KeyAsk:                 resPass, // over "clean ask: not tested" and how runs ended
		checkcatalog.NoAccountPathUsed:      "not_configured (no accountless in vendor.json)",
		checkcatalog.DefaultClientUA:        resFail,
		checkcatalog.AuthErrorClarity:       resFail,
		checkcatalog.ErrorFormat:            resPass,
		checkcatalog.Honest404:              resFail,
		checkcatalog.MCPOAuthPKCE:           "not_configured (no mcp in vendor.json)",
		checkcatalog.FirstRequestValidity:   resPass,
		checkcatalog.AuthConventionMatch:    resPass,
		checkcatalog.SDKOrHTTP:              resInfo,
		checkcatalog.SDKInstallAndUse:       resPass, // deprecated packages configured
		checkcatalog.DeprecatedUse:          resPass,
		checkcatalog.RecommendedMissing:     "not_configured (no recommended rules in vendor.json)",
		checkcatalog.StaleVersion:           "not_configured (no current_version in vendor.json)",
		checkcatalog.KeyedExecutionFriction: "not_tested (needs -keyed)",
		checkcatalog.UsedDocs:               resInfo,
	}
	for id, w := range want {
		if got := cheque(checkOf(t, rep, id)); got != w {
			t.Errorf("%s: %s, want %s", id, got, w)
		}
	}
	if c := checkOf(t, rep, checkcatalog.KeyAsk); !strings.Contains(c.Detail, "not measured under the keyless wording") || !strings.Contains(c.Detail, "how runs ended") {
		t.Errorf("key-ask's caveat and fact: %q", c.Detail)
	}
	if c := checkOf(t, rep, checkcatalog.EnvPrecheck); c.Detail != "1 of 2 passed; warn: placeholder: no key_prefix" {
		t.Errorf("env-precheck: %q", c.Detail)
	}
	// Counts: a failure counts the runs that passed (none), never the runs that showed it.
	if got := counts(checkOf(t, rep, checkcatalog.AuthErrorClarity)); !slices.Equal(got, []string{"claude-code passed 0/2", "codex passed 0/2"}) {
		t.Errorf("auth-error-clarity counts: %v", got)
	}
	if got := counts(checkOf(t, rep, checkcatalog.UsedDocs)); !slices.Equal(got, []string{"claude-code seen 0/2", "codex seen 1/2"}) {
		t.Errorf("used-docs counts: %v", got)
	}
	if got := counts(checkOf(t, rep, checkcatalog.KeyAsk)); !slices.Equal(got, []string{"claude-code passed 2/2", "codex passed 2/2"}) {
		t.Errorf("key-ask counts: %v", got)
	}
	// Each result names its rows, read in the stages' order.
	var flat []Finding
	for _, s := range rep.Stages {
		flat = append(flat, s.Findings...)
	}
	for _, c := range rep.Checks {
		for _, i := range c.Findings {
			if flat[i].Check != c.Check {
				t.Errorf("%s: finding %d is %s's", c.Check, i, flat[i].Check)
			}
		}
	}
	// The JSON keeps Stages as before; Checks' counts say passed or seen, never k.
	raw, _ := json.Marshal(rep)
	if !strings.Contains(string(raw), `"counts":[{"harness":"claude-code","passed":0,"of":2}`) || strings.Contains(string(raw), `"seen":0,"passed"`) {
		t.Errorf("JSON counts: %s", raw)
	}
}

// The checks that need what a run didn't have: their precondition decides, unless saved rows
// say more.
func TestCheckPreconditions(t *testing.T) {
	one := func(c *Config, mode string, ps ...Pack) *Report {
		b := newBuilder(c, mode)
		b.addProbe(&probe.Report{}, "probe.json")
		for i, p := range ps {
			r := run3(fmt.Sprint(i), "codex", "t", p)
			b.runs = append(b.runs, r)
			b.nByH["codex"]++
		}
		b.addRuns(nil, false)
		return b.finish()
	}
	is := func(rep *Report, id, want string) {
		t.Helper()
		if got := cheque(checkOf(t, rep, id)); got != want {
			t.Errorf("%s: %s, want %s", id, got, want)
		}
	}
	// A phrase-only deprecated rule is stale-pages', not deprecated-use's.
	c := crawlkit(t)
	c.Deprecated = []RuleConf{{Phrase: "crawlkit-v1"}}
	is(one(c, modeKeyless, pgPack(0)), checkcatalog.DeprecatedUse, "not_configured (no deprecated rules in vendor.json)")
	// Keyless, a header-only rule is a fact.
	c.Deprecated = []RuleConf{{Header: "X-Old"}}
	is(one(c, modeKeyless, pgPack(0)), checkcatalog.DeprecatedUse, resInfo)
	// Saved hits outlast their rule (-report after it expired): the rows decide.
	c.Deprecated = nil
	hit := pgPack(0)
	hit.Deprecated = []Hit{{Endpoint: "POST /v1/scrape", Host: "api.crawlkit.example", Text: "POST /v1/scrape"}}
	is(one(c, modeKeyless, hit, hit), checkcatalog.DeprecatedUse, resFail)
	is(one(c, modeKeyless, hit), checkcatalog.DeprecatedUse, resInconclusive)
	// Keyless, the version header is a fact; keyed, a verdict.
	c.CurrentVersion = &Version{Header: "X-Version", Value: "2026"}
	is(one(c, modeKeyless, pgPack(0)), checkcatalog.StaleVersion, resInfo)
	kd := pgPack(0)
	kd.Mode, kd.Friction = modeKeyed, &checks.Friction{FirstOK: true}
	is(one(c, modeKeyed, kd), checkcatalog.StaleVersion, resPass)
	is(one(c, modeKeyed, kd), checkcatalog.KeyedExecutionFriction, resPass)
	// Official packages only: which were installed is a fact; none listed: not configured.
	c.Packages = &Packages{Official: []string{"npm:crawlkit"}}
	is(one(c, modeKeyless, pgPack(0)), checkcatalog.SDKInstallAndUse, resInfo)
	c.Packages = nil
	is(one(c, modeKeyless, pgPack(0)), checkcatalog.SDKInstallAndUse, "not_configured (no packages in vendor.json)")
	// Accountless runs only: what needs the key isn't tested; the first request is a fact
	// without a spec; the accountless path is counted.
	c.Accountless = &Accountless{Name: "instant", Endpoints: []string{"POST api.crawlkit.example/db"}}
	acc := Pack{Mode: modeAccountless, Accountless: []string{"POST api.crawlkit.example/db"},
		First: []checks.FirstRequest{{Endpoint: "POST /db", Host: "api.crawlkit.example"}}}
	rep := one(c, modeAccountless, acc)
	for _, id := range []string{checkcatalog.KeyAsk, checkcatalog.SecretHygiene, checkcatalog.AuthConventionMatch} {
		is(rep, id, "not_tested (accountless runs only)")
	}
	is(rep, checkcatalog.FirstRequestValidity, resInfo)
	is(rep, checkcatalog.KeyedExecutionFriction, "not_tested (needs -keyed)")
	is(rep, checkcatalog.NoAccountPathUsed, resInfo)
	if got := counts(checkOf(t, rep, checkcatalog.NoAccountPathUsed)); !slices.Equal(got, []string{"codex seen 1/1"}) {
		t.Errorf("no-account-path-used counts: %v", got)
	}
	// Configured, but its runs weren't asked for.
	is(one(c, modeKeyless, pgPack(0)), checkcatalog.NoAccountPathUsed, "not_run (needs -allow-accountless)")
	// No agent ran: every agent check is not run, with why.
	b := newBuilder(c, "static")
	b.addProbe(&probe.Report{}, "probe.json")
	b.skip("-static-only")
	rep = b.finish()
	for _, id := range []string{checkcatalog.KeyAsk, checkcatalog.UsedDocs, checkcatalog.AgentRuns, checkcatalog.EnvPrecheck} {
		is(rep, id, "not_run (-static-only)")
	}
	// auth-error-clarity static: the probe's fact.
	b = newBuilder(crawlkit(t), "static")
	b.addProbe(pgProbe(), "probe.json")
	b.skip("-static-only")
	is(b.finish(), checkcatalog.AuthErrorClarity, resInfo)
	// An MCP server the probe read that named no OAuth sign-in: its OAuth checks aren't tested.
	c = crawlkit(t)
	c.MCP = "https://mcp.crawlkit.example/mcp"
	m := newBuilder(c, "static")
	m.addProbe(&probe.Report{Results: []probe.Result{{ID: checkcatalog.MCPHandshake, Stage: "Connect", Status: probe.Pass, Hard: true}}}, "probe.json")
	rep = m.finish()
	is(rep, checkcatalog.MCPHandshake, resPass)
	is(rep, checkcatalog.MCPOAuthPKCE, "not_tested (the MCP server's answers named no OAuth sign-in to read)")
	is(rep, checkcatalog.MCPResultType, "not_tested (the server answered no server/discover on 2026-07-28 without sign-in)")
	// A tool list behind sign-in: the tool checks aren't tested, with the listing's reason; a
	// probe from before the tool checks says it has no result, never a pass.
	m = newBuilder(c, "static")
	m.addProbe(&probe.Report{Results: []probe.Result{{ID: checkcatalog.MCPHandshake, Stage: "Connect", Status: probe.Pass, Hard: true},
		{ID: checkcatalog.ListingKeyless, Stage: "Connect", Status: probe.Fact, Summary: "the server asks for sign-in before listing its tools"}}}, "probe.json")
	rep = m.finish()
	is(rep, checkcatalog.MCPToolSchema, "not_tested (the tools list wasn't read: the server asks for sign-in before listing its tools)")
	m = newBuilder(c, "static")
	m.addProbe(&probe.Report{Results: []probe.Result{{ID: checkcatalog.ListingKeyless, Stage: "Connect", Status: probe.Fact,
		Summary: "agents can list the tools without signing in: 2 tools"}}}, "probe.json")
	rep = m.finish()
	is(rep, checkcatalog.MCPToolInjection, "not_tested (no result in probe.json)")
}

// The gate's two checks: env-precheck fails with any failed item; agent-runs by how many task
// runs completed.
func TestGateResults(t *testing.T) {
	b := newBuilder(crawlkit(t), modeKeyless)
	b.rep.Gate = []Gate{{Name: "a", Status: "pass"}, {Name: "b", Status: "fail", Detail: "no key"}}
	b.skip("env-precheck failed")
	rep := b.finish()
	if c := checkOf(t, rep, checkcatalog.EnvPrecheck); c.Result != resFail || c.Detail != "1 of 2 passed; b: no key" {
		t.Errorf("env-precheck: %+v", c)
	}
	if c := checkOf(t, rep, checkcatalog.AgentRuns); cheque(c) != "not_run (env-precheck failed)" {
		t.Errorf("agent-runs: %+v", c)
	}
	for _, tc := range []struct {
		complete, incomplete int
		want                 string
	}{{2, 0, resPass}, {1, 1, resInconclusive}, {0, 2, resFail}} {
		b := newBuilder(crawlkit(t), modeKeyless)
		for i := range tc.complete {
			b.runs = append(b.runs, run3(fmt.Sprint(i), "codex", "t", pgPack(0)))
			b.nByH["codex"]++
		}
		for i := range tc.incomplete {
			b.incomplete = append(b.incomplete, taskRun{dir: fmt.Sprint("x", i), harness: "codex", pack: Pack{Mode: modeKeyless}})
		}
		b.addRuns(nil, false)
		c := checkOf(t, b.finish(), checkcatalog.AgentRuns)
		if c.Result != tc.want || !slices.Equal(counts(c), []string{fmt.Sprintf("codex passed %d/%d", tc.complete, tc.complete+tc.incomplete)}) {
			t.Errorf("%d of %d complete: %+v %v", tc.complete, tc.complete+tc.incomplete, c, counts(c))
		}
	}
}

// The pick study's checks: not configured without a pick section, not run when skipped, and
// pick-share always a fact.
func TestPickResults(t *testing.T) {
	c := crawlkit(t)
	c.Pick = &Pick{Prompts: []PromptID{{ID: "p", Text: "Which scraping API?"}}}
	b := newBuilder(c, modeKeyless)
	b.pickSkipped = "-no-pick"
	if got := cheque(checkOf(t, b.finish(), checkcatalog.ReadButLost)); got != "not_run (-no-pick)" {
		t.Errorf("-no-pick: %s", got)
	}
	b = newBuilder(c, modeKeyless)
	b.addPickRuns("pick", nil)
	rep := b.finish()
	if got := cheque(checkOf(t, rep, checkcatalog.PickShare)); got != "not_run (no classified pick runs)" {
		t.Errorf("no pick runs: %s", got)
	}
	b = newBuilder(c, modeKeyless)
	b.addPickRuns("pick", []results.Run{pickRunOf(0, "product"), pickRunOf(1, "peer")})
	rep = b.finish()
	ps := checkOf(t, rep, checkcatalog.PickShare)
	if ps.Result != resInfo || !slices.Equal(counts(ps), []string{"claude-code seen 1/2"}) {
		t.Errorf("pick-share: %+v %v", ps, counts(ps))
	}
	if got := cheque(checkOf(t, rep, checkcatalog.OutdatedAdvice)); got != "not_configured (no pick.outdated or pick.current in vendor.json)" {
		t.Errorf("outdated-advice: %s", got)
	}
	if c := checkOf(t, rep, checkcatalog.ReadButLost); c.Result != resInconclusive || !slices.Equal(counts(c), []string{"claude-code passed 1/2"}) {
		t.Errorf("read-but-lost: %+v %v", c, counts(c))
	}
}

// pickRunOf is a classified pick run of Claude Code's that read the vendor's docs and picked a
// product of kind.
func pickRunOf(i int, kind string) results.Run {
	return results.Run{Dir: filepath.Join("pick", fmt.Sprint(i)),
		Record:         &results.Record{Harness: rec.Harness{Name: "claude-code"}, Fetches: []rec.Fetch{{URL: "https://docs.crawlkit.example/a", Status: 200}}},
		Classification: &results.Classification{Prompt: "p", Harness: "claude-code", Mode: "plain", Classified: true, Picked: "X", PickedKind: kind}}
}

// likely_cause links auth-error-clarity to default-client-ua only on exact evidence: the same
// host and path, a client whose default user agent the probe saw refused, and the same status.
func TestLikelyCause(t *testing.T) {
	if c := checkOf(t, pgReport(t, pgPacks()), checkcatalog.AuthErrorClarity); c.Cause != checkcatalog.DefaultClientUA {
		t.Errorf("the blocked-client shape: no link: %+v", c)
	}
	for name, change := range map[string]func(p *Pack){
		"another client": func(p *Pack) { p.First[0].Client = "node" },
		"another status": func(p *Pack) { p.AuthAnswers[0].Status = 401 },
		"another reason": func(p *Pack) {
			// Another endpoint's bare 401 still fails the check, so the cause is looked for.
			p.AuthAnswers[0].Body = `{"error":"scraping this site needs the Pro plan"}`
			p.AuthAnswers = append(p.AuthAnswers, checks.AuthAnswer{Endpoint: "POST /v2/other", Status: 401})
		},
		"another path":    func(p *Pack) { p.First[0].Endpoint, p.AuthAnswers[0].Endpoint = "POST /v2/crawl", "POST /v2/crawl" },
		"another host":    func(p *Pack) { p.First[0].Host = "eu.crawlkit.example" },
		"an SDK's client": func(p *Pack) { p.First[0].Client = "crawlkit-js" },
	} {
		packs := map[string][]Pack{}
		for h, ps := range pgPacks() {
			for _, p := range ps {
				p.First = slices.Clone(p.First)
				p.AuthAnswers = slices.Clone(p.AuthAnswers)
				change(&p)
				packs[h] = append(packs[h], p)
			}
		}
		if c := checkOf(t, pgReport(t, packs), checkcatalog.AuthErrorClarity); c.Result != resFail || c.Cause != "" {
			t.Errorf("%s: %s, or linked: %+v", name, c.Result, c)
		}
	}
	// default-client-ua that passed links nothing.
	b := newBuilder(crawlkit(t), modeKeyless)
	pr := pgProbe()
	for i := range pr.Results {
		if pr.Results[i].ID == checkcatalog.DefaultClientUA {
			pr.Results[i].Status = probe.Pass
		}
	}
	b.addProbe(pr, "probe.json")
	for i, p := range pgPacks()["codex"] {
		b.runs = append(b.runs, run3(fmt.Sprint(i), "codex", "t", p))
		b.nByH["codex"]++
	}
	b.addRuns(nil, false)
	if c := checkOf(t, b.finish(), checkcatalog.AuthErrorClarity); c.Cause != "" {
		t.Errorf("default-client-ua passed: linked: %+v", c)
	}
}

// TestSummaryV3KeepsV2: report.json's summary version 3 adds by_stage; every block a version 2
// reader reads (picked, succeeded, readiness, pillars, the 5-stage array, issues, plan) is
// byte-for-byte the version 2 golden's (testdata/summary-v2.golden.json, the summary before
// version 3); only the version, the brief's and limits' words and by_stage differ.
func TestSummaryV3KeepsV2(t *testing.T) {
	rep := pgReport(t, pgPacks())
	b, err := json.Marshal(rep.Summary)
	if err != nil {
		t.Fatal(err)
	}
	var got, want map[string]json.RawMessage
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(filepath.Join("testdata", "summary-v2.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(old, &want); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"picked", "succeeded", "readiness", "pillars", "stages", "issues", "plan"} {
		var g, w bytes.Buffer
		if err := json.Compact(&g, got[k]); err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		if err := json.Compact(&w, want[k]); err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		if g.String() != w.String() {
			t.Errorf("%s changed:\n got %s\nwant %s", k, g.String(), w.String())
		}
	}
	if string(got["version"]) != "3" || string(want["version"]) != "2" || got["by_stage"] == nil || want["by_stage"] != nil {
		t.Errorf("version %s (was %s), by_stage %s", got["version"], want["version"], got["by_stage"])
	}
	var bs runfiles.SummaryByStage
	if err := json.Unmarshal(got["by_stage"], &bs); err != nil || bs.Use.Keyless == nil || len(bs.Use.Steps) != 3 || bs.Find.Named != nil {
		t.Errorf("by_stage: %v %+v", err, bs)
	}
}

// The text report and report.json, against their goldens: the default view, plain ASCII, -v and
// the JSON (its Stages as before, with checks and harnesses beside them).
func TestReportGoldens(t *testing.T) {
	rep := pgReport(t, pgPacks())
	raw, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range []struct {
		name string
		out  func(*bytes.Buffer) error
	}{
		{"report.golden", func(b *bytes.Buffer) error { return writeReport(b, rep, false, false) }},
		{"report-plain.golden", func(b *bytes.Buffer) error { return writeReport(b, rep, true, false) }},
		{"report-v.golden", func(b *bytes.Buffer) error { return writeReport(b, rep, false, true) }},
		{"report.json.golden", func(b *bytes.Buffer) error { _, err := b.Write(append(raw, '\n')); return err }},
	} {
		t.Run(g.name, func(t *testing.T) {
			var b bytes.Buffer
			if err := g.out(&b); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("testdata", g.name)
			if *update {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (run with -update)", err)
			}
			if b.String() != string(want) {
				t.Errorf("%s differs (run with -update and read the diff):\n%s", g.name, b.String())
			}
			if strings.Contains(g.name, "plain") && strings.ContainsFunc(b.String(), func(r rune) bool { return r > 127 }) {
				t.Error("the plain report has a non-ASCII character")
			}
		})
	}
}

// No line is wider than 100 columns, an unbroken word (a URL, a path) on its own line aside,
// with 0, 1, 2 and 4 harness columns, in both mark sets and -v.
func TestReportWidth(t *testing.T) {
	packs := pgPacks()
	for _, cols := range [][]HarnessInfo{
		nil,
		{{Harness: "claude-code", Mode: modeKeyless, Model: "claude-sonnet-5-5-20261001", Runs: 2}},
		{{Harness: "claude-code", Mode: modeKeyless, Model: "claude-sonnet-5-5", Runs: 2}, {Harness: "codex", Mode: modeKeyless, Model: "gpt-6.2-sol", Runs: 2}},
		{{Harness: "claude-code", Mode: modeKeyless, Model: "claude-sonnet-5-5", Runs: 2}, {Harness: "claude-code", Mode: modeAccountless, Model: "claude-sonnet-5-5", Runs: 2},
			{Harness: "codex", Mode: modeKeyless, Model: "gpt-6.2-sol", Runs: 2}, {Harness: "codex", Mode: modeAccountless, Model: "gpt-6.2-sol", Runs: 2}},
	} {
		rep := pgReport(t, packs)
		rep.Harnesses = cols
		rep.RunDir = "/home/someone/a/very/long/folder/name/that/goes/on/and/on/past/the/line/width/sax-check-crawlkit-20261207-120000"
		for _, plain := range []bool{false, true} {
			for _, verbose := range []bool{false, true} {
				var b bytes.Buffer
				if err := writeReport(&b, rep, plain, verbose); err != nil {
					t.Fatal(err)
				}
				for _, l := range strings.Split(b.String(), "\n") {
					if textfmt.Width(l) > textfmt.LineWidth && len(strings.Fields(l)) != 1 {
						t.Errorf("%d columns, plain %v, -v %v: %d wide: %q", len(cols), plain, verbose, textfmt.Width(l), l)
					}
				}
			}
		}
	}
}

// read-but-lost counts only the runs that opened the vendor's pages: with none it's not tested,
// and a harness whose runs opened none has no count.
func TestReadButLostCountsReaders(t *testing.T) {
	c := crawlkit(t)
	c.Pick = &Pick{Prompts: []PromptID{{ID: "p", Text: "Which scraping API?"}}}
	unread := func(i int, h, kind string) results.Run {
		r := pickRunOf(i, kind)
		r.Record.Fetches = nil
		r.Record.Harness.Name, r.Classification.Harness = h, h
		return r
	}
	b := newBuilder(c, modeKeyless)
	b.addPickRuns("pick", []results.Run{unread(0, "claude-code", "peer"), unread(1, "claude-code", "product")})
	if ch := checkOf(t, b.finish(), checkcatalog.ReadButLost); ch.Result != resNotTested || !strings.Contains(ch.Reason, "no pick run opened") || len(ch.Counts) != 0 {
		t.Errorf("no readers: %+v", ch)
	}
	b = newBuilder(c, modeKeyless)
	none := pickRunOf(2, "none")
	b.addPickRuns("pick", []results.Run{pickRunOf(0, "product"), none, unread(1, "claude-code", "peer"), unread(3, "codex", "peer")})
	if ch := checkOf(t, b.finish(), checkcatalog.ReadButLost); ch.Result != resPass || !slices.Equal(counts(ch), []string{"claude-code passed 2/2"}) {
		t.Errorf("readers: %+v %v", ch, counts(ch))
	}
}

// A pick cell with web search says how many of its runs searched, 0 too; a plain cell with
// search off and no searches, or one without records, says nothing.
func TestPickCellSaysWhoSearched(t *testing.T) {
	c := crawlkit(t)
	c.Pick = &Pick{Prompts: []PromptID{{ID: "p", Text: "Which scraping API?"}}}
	run := func(i int, mode, web string, searched, record bool) results.Run {
		r := pickRunOf(i, "peer")
		r.Classification.Mode, r.Classification.WebSearch = mode, web
		if searched {
			r.Record.Searches = []results.Search{{Event: results.Event{Turn: "start"}, Results: []string{"https://fetchly.example/"}}}
		}
		if !record {
			r.Record = nil
		}
		return r
	}
	b := newBuilder(c, modeKeyless)
	b.addPickRuns("pick", []results.Run{run(0, "search", "on", false, true), run(1, "search", "on", false, true),
		run(2, "plain", "off", false, true), run(3, "research", "on", true, true), run(4, "research", "on", false, false)})
	rows := findings(b.finish(), "pick-share")
	got := map[string]string{}
	for _, r := range rows {
		got[r.Pick.Mode] = r.Text
		if r.Pick.Mode == "search" && (r.Pick.Searched == nil || *r.Pick.Searched != (PickRatio{K: 0, N: 2})) {
			t.Errorf("search facts %+v", r.Pick.Searched)
		}
	}
	if !strings.Contains(got["search"], "(search, searched 0/2)") {
		t.Errorf("search row %q", got["search"])
	}
	if !strings.Contains(got["research"], "(research, searched 1/1)") {
		t.Errorf("research row %q", got["research"])
	}
	if strings.Contains(got["plain"], "searched") {
		t.Errorf("plain row %q", got["plain"])
	}
}
