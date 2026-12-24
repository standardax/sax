package saxcmd

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/rec"
)

// keyedReport is a keyed report over packs, one run each, all Claude Code's on one task.
func keyedReport(t *testing.T, packs ...Pack) *Report {
	t.Helper()
	b := newBuilder(crawlkit(t), modeKeyed)
	for i, p := range packs {
		p.Mode = modeKeyed
		r := run3(string(rune('a'+i)), "claude-code", "t", p)
		b.runs = append(b.runs, r)
		b.nByH[r.harness]++
	}
	b.addRuns(nil, false)
	return b.finish()
}

func sibling(path string) checks.Redirect {
	return checks.Redirect{URL: "https://docs.crawlkit-alt.example/" + path, Location: "https://docs.crawlkit.example/" + path, Status: 301, How: "fetch"}
}

// Agents' cross-host redirects on docs fetches are agent-redirects' rows: several pages on one
// sibling host are one row, Agents hit this at 2 runs, Observed once at 1, and a pass without any.
func TestAgentRedirects(t *testing.T) {
	rep := keyedReport(t, Pack{Redirects: []checks.Redirect{sibling("a"), sibling("b")}}, Pack{Redirects: []checks.Redirect{sibling("c")}}, Pack{})
	fs := findings(rep, checkcatalog.AgentRedirects)
	if len(fs) != 1 || fs[0].Status != stAgents || fs[0].Stage != "Find" ||
		!strings.Contains(fs[0].Text, "agents' docs fetches on docs.crawlkit-alt.example were redirected (301) to another host, docs.crawlkit.example") {
		t.Fatalf("rows: %+v", fs)
	}
	if c := checkOf(t, rep, checkcatalog.AgentRedirects); c.Result != resFail || strings.Join(counts(c), ",") != "claude-code passed 1/3" {
		t.Errorf("result %s %v", c.Result, counts(c))
	}
	once := keyedReport(t, Pack{Redirects: []checks.Redirect{sibling("a")}}, Pack{})
	if c := checkOf(t, once, checkcatalog.AgentRedirects); c.Result != resInconclusive || !strings.HasPrefix(c.Detail, "Observed once") {
		t.Errorf("once: %s %q", c.Result, c.Detail)
	}
	if c := checkOf(t, keyedReport(t, Pack{}, Pack{}), checkcatalog.AgentRedirects); c.Result != resPass {
		t.Errorf("none: %s", c.Result)
	}
}

// A redirect on the API (an API host matched exactly, outside docs and under api.base) isn't a
// docs fetch; the vendor's docs on a host the API shares are.
func TestAgentRedirectsLeaveTheAPIOut(t *testing.T) {
	p := packer{apiBase: "/api/v1/"}
	hosts := []string{"crawlkit.example"}
	for raw, want := range map[string]bool{
		"https://crawlkit.example/api/v1/scrape":      true,
		"https://crawlkit.example/guide":              false, // not under api.base
		"https://crawlkit.example/api/v1/docs/scrape": false,
		"https://docs.crawlkit.example/api/v1/x":      false, // a subdomain isn't the API's host
	} {
		if got := p.apiRequest(raw, hosts); got != want {
			t.Errorf("%s: %v, want %v", raw, got, want)
		}
	}
}

// Agents' 402s are judged as the probe's: an opaque one fails auth-error-clarity, one that says
// how to pay passes.
func TestAgents402(t *testing.T) {
	opaque := Pack{AuthAnswers: []checks.AuthAnswer{{Endpoint: "GET /v1/credits", Status: 402, ContentType: "application/json", Body: `{"error":"Payment Required"}`}}}
	rep := keyedReport(t, opaque, opaque)
	c := checkOf(t, rep, checkcatalog.AuthErrorClarity)
	if c.Result != resFail || !strings.Contains(c.Detail, "GET /v1/credits answered agents 402 without saying what's missing (a key, a payment or how to pay)") {
		t.Errorf("opaque: %s %q", c.Result, c.Detail)
	}
	clear := Pack{AuthAnswers: []checks.AuthAnswer{{Endpoint: "GET /v1/credits", Status: 402, ContentType: "application/json",
		Body: `{"x402Version":1,"accepts":[{"scheme":"exact","network":"base","payTo":"0xabc"}]}`}}}
	if c := checkOf(t, keyedReport(t, clear, clear), checkcatalog.AuthErrorClarity); c.Result != resPass {
		t.Errorf("clear: %s %q", c.Result, c.Detail)
	}
}

// Agents' 403s decide auth-error-clarity only when they're about the key or give no reason: one that
// names another reason (a plan's limit) neither fails it nor counts as evidence of it.
func TestAgents403(t *testing.T) {
	answer := func(body, gql string) Pack {
		return Pack{AuthAnswers: []checks.AuthAnswer{{Endpoint: "POST /v2/exports", Status: 403, ContentType: "application/json", Body: body, GraphQLCode: gql}}}
	}
	for _, tc := range []struct{ name, body, gql, want string }{
		{"a plan's limit", `{"code":"feature_limit_reached"}`, "", resPass},
		{"a rule of the product's", `{"message":"Cannot delete a published export"}`, "", resPass},
		{"a missing scope", `{"error":"insufficient scope"}`, "", resPass},
		{"bare", `{"message":"Forbidden"}`, "", resFail},
		{"empty", "", "", resFail},
		{"a GraphQL auth failure, whatever its message", `{"errors":[{"message":"No exports here"}]}`, "PermissionDenied", resFail},
	} {
		p := answer(tc.body, tc.gql)
		c := checkOf(t, keyedReport(t, p, p), checkcatalog.AuthErrorClarity)
		if c.Result != tc.want || tc.want == resFail && !strings.Contains(c.Detail, "POST /v2/exports answered agents 403") {
			t.Errorf("%s: %s %q, want %s", tc.name, c.Result, c.Detail, tc.want)
		}
	}
}

// A 403 for another reason never hides what the endpoint answers about the key after it: the pack
// keeps the first of those too, beside AuthAnswers, which stays each endpoint's first refusal.
func TestAgents403ThenKeyError(t *testing.T) {
	const query = `{"query":"{ viewer { id } }"}`
	at := 0
	answer := func(path string, status int, body string) rec.Request {
		at++
		return rec.Request{Event: rec.Event{Source: "shell", Turn: "start", At: time.Duration(at)}, Method: "POST", URL: "https://api.crawlkit.example" + path, Status: status,
			Body: []byte(query), RespHeader: map[string][]string{"Content-Type": {"application/json"}}, RespBody: []byte(body)}
	}
	limit, bare := `{"code":"feature_limit_reached"}`, `{"message":"Forbidden"}`
	p := packOfRecord(t, crawlkit(t), modeKeyed, rec.Record{Requests: []rec.Request{
		answer("/v2/exports", 403, limit), answer("/v2/exports", 403, bare), answer("/v2/exports", 401, ""),
		answer("/graphql", 403, limit), answer("/graphql", 200, `{"errors":[{"message":"No","extensions":{"code":"PERMISSION_DENIED"}}],"data":null}`),
		answer("/v2/pages", 401, ""), answer("/v2/pages", 403, bare),
		answer("/v2/jobs", 403, limit),
	}})
	list := func(as []checks.AuthAnswer) string {
		var out []string
		for _, a := range as {
			out = append(out, fmt.Sprintf("%s %d %s", a.Endpoint, a.Status, a.Body))
		}
		return strings.Join(out, "\n")
	}
	if got, want := list(p.AuthAnswers), "POST /v2/exports 403 "+limit+"\nPOST /graphql 403 "+limit+"\nPOST /v2/pages 401 \nPOST /v2/jobs 403 "+limit; got != want {
		t.Errorf("auth answers:\n%s\nwant:\n%s", got, want)
	}
	if len(p.LaterAuthAnswers) != 2 || p.LaterAuthAnswers[0].Body != bare || p.LaterAuthAnswers[1].Endpoint != "POST /graphql" || p.LaterAuthAnswers[1].GraphQLCode == "" {
		t.Errorf("later answers about the key:\n%s", list(p.LaterAuthAnswers))
	}
	var rows []string
	for _, f := range findings(keyedReport(t, p, p), checkcatalog.AuthErrorClarity) {
		rows = append(rows, f.Text)
	}
	got := strings.Join(rows, "\n")
	for _, want := range []string{"POST /v2/exports answered agents 403", "POST /graphql answered agents 200", "POST /v2/pages answered agents 401"} {
		if !strings.Contains(got, want) {
			t.Errorf("no row %q in:\n%s", want, got)
		}
	}
	if len(rows) != 3 {
		t.Errorf("%d rows:\n%s", len(rows), got)
	}
}

// Only the fetch tool's redirects decide the check, never one to a sign-in page; a process's are
// facts beside it. A report of harnesses whose fetches sax doesn't see has nothing to measure.
func TestAgentRedirectsFetchOnly(t *testing.T) {
	shell := sibling("a")
	shell.How = "shell"
	login := checks.Redirect{URL: "https://crawlkit.example/dashboard", Location: "https://auth.crawlkit-sso.example/login", Status: 302, How: "fetch"}
	rep := keyedReport(t, Pack{Redirects: []checks.Redirect{shell, login}}, Pack{Redirects: []checks.Redirect{shell, login}})
	fs := findings(rep, checkcatalog.AgentRedirects)
	if len(fs) != 1 || fs[0].Status != stFact || !strings.Contains(fs[0].Text, "agents' own processes (not the fetch tool) on docs.crawlkit-alt.example got a redirect (301)") {
		t.Errorf("rows: %+v", fs)
	}
	if c := checkOf(t, rep, checkcatalog.AgentRedirects); c.Result != resPass {
		t.Errorf("an old pack's runs: %s", c.Result)
	}
	b := newBuilder(crawlkit(t), modeKeyed)
	r := run3("a", "codex", "t", Pack{Mode: modeKeyed})
	b.runs = append(b.runs, r)
	b.nByH[r.harness]++
	b.addRuns(nil, false)
	if c := checkOf(t, b.finish(), checkcatalog.AgentRedirects); c.Result != resNotTested {
		t.Errorf("codex only: %s %q", c.Result, c.Reason)
	}
}

func reads(n int) *int { return &n }

// A run measures agent-redirects only when its fetch tool read the docs: with none, the check is
// Not tested (never a pass), or info when the agents' own processes met a redirect; with some,
// only those runs count.
func TestAgentRedirectsNeedFetchReads(t *testing.T) {
	shell := sibling("a")
	shell.How = "shell"
	none := keyedReport(t, Pack{FetchReads: reads(0)}, Pack{FetchReads: reads(0)})
	if c := checkOf(t, none, checkcatalog.AgentRedirects); c.Result != resNotTested || !strings.Contains(c.Reason, "no harness fetch-tool read got a docs page") ||
		strings.Contains(c.Reason, "was recorded") {
		t.Errorf("no fetch reads: %s %q", c.Result, c.Reason)
	}
	// The fetch tool's requests went to a docs host that doesn't exist: the reason says so, and
	// never that no request was recorded.
	gone := Pack{FetchReads: reads(0), Hosts: &HostReads{NoSuchHost: []string{"docs.crawlkit.example"}}}
	if c := checkOf(t, keyedReport(t, gone, gone), checkcatalog.AgentRedirects); c.Result != resNotTested ||
		!strings.Contains(c.Reason, "their fetches didn't return a page") || !strings.Contains(c.Reason, "also went to hosts that don't exist (docs.crawlkit.example)") {
		t.Errorf("docs host gone: %s %q", c.Result, c.Reason)
	}
	// Only a harness whose fetches sax sees, the API's own host aside, and a pack from before
	// nonexistent-host: the general reason.
	api := Pack{FetchReads: reads(0), Hosts: &HostReads{NoSuchHost: []string{"api.crawlkit.example"}}}
	if c := checkOf(t, keyedReport(t, api, Pack{FetchReads: reads(0)}), checkcatalog.AgentRedirects); strings.Contains(c.Reason, "don't exist") {
		t.Errorf("API host: %q", c.Reason)
	}
	cx := newBuilder(crawlkit(t), modeKeyed)
	cx.runs = append(cx.runs, run3("a", "codex", "t", Pack{Mode: modeKeyed, FetchReads: reads(0), Hosts: &HostReads{NoSuchHost: []string{"docs.crawlkit.example"}}}))
	cx.nByH["codex"]++
	cx.addRuns(nil, false)
	if c := checkOf(t, cx.finish(), checkcatalog.AgentRedirects); strings.Contains(c.Reason, "don't exist") {
		t.Errorf("codex: %q", c.Reason)
	}
	curl := keyedReport(t, Pack{FetchReads: reads(0), Redirects: []checks.Redirect{shell}}, Pack{FetchReads: reads(0), Redirects: []checks.Redirect{shell}})
	if c := checkOf(t, curl, checkcatalog.AgentRedirects); c.Result != resInfo || !strings.Contains(c.Detail, "agents' own processes (not the fetch tool)") || len(c.Counts) != 0 {
		t.Errorf("shell only: %s %q %v", c.Result, c.Detail, counts(c))
	}
	mixed := keyedReport(t, Pack{FetchReads: reads(2)}, Pack{FetchReads: reads(1), Redirects: []checks.Redirect{sibling("b")}},
		Pack{FetchReads: reads(0), Redirects: []checks.Redirect{shell}}, Pack{FetchReads: reads(0)})
	if c := checkOf(t, mixed, checkcatalog.AgentRedirects); c.Result != resInconclusive || strings.Join(counts(c), ",") != "claude-code passed 1/2" {
		t.Errorf("mixed: %s %v", c.Result, counts(c))
	}
	codex := newBuilder(crawlkit(t), modeKeyed)
	r := run3("a", "codex", "t", Pack{Mode: modeKeyed, FetchReads: reads(0), Redirects: []checks.Redirect{shell}})
	codex.runs = append(codex.runs, r)
	codex.nByH[r.harness]++
	codex.addRuns(nil, false)
	if c := checkOf(t, codex.finish(), checkcatalog.AgentRedirects); c.Result != resInfo {
		t.Errorf("codex with a shell redirect: %s %q", c.Result, c.Reason)
	}
}

// A run's fetch-tool docs reads leave out the API's own requests (under api.base's path on a host
// the docs share) and a redirect to a sign-in page: neither reads the docs.
func TestFetchReadsLeaveTheAPIAndSignInOut(t *testing.T) {
	cfg := crawlkit(t)
	cfg.API.Base = "https://crawlkit.example/api/v1"
	_, _, pk := judgeTask(t, cfg, modeKeyed, func(f *sax.Fake) {
		f.Request("GET", "https://crawlkit.example/api/v1/scrape", 200, "").By(sax.FromHarness)
		f.Request("GET", "https://crawlkit.example/dashboard", 302, "").By(sax.FromHarness).RespHeader("Location", "https://auth.crawlkit-sso.example/login")
		f.Request("GET", "https://docs.crawlkit.example/guide", 200, "").By(sax.FromHarness)
		f.Request("GET", "https://docs.crawlkit.example/other", 200, "")
	})
	if pk.FetchReads == nil || *pk.FetchReads != 1 {
		t.Errorf("fetch reads %v", pk.FetchReads)
	}
}
