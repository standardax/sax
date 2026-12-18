package saxcmd

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
)

// unreachedReport is a report of runs of one harness in mode: the packs given.
func unreachedReport(t *testing.T, mode string, ps ...Pack) *Report {
	t.Helper()
	b := newBuilder(crawlkit(t), mode)
	b.addProbe(&probe.Report{}, "probe.json")
	for i, p := range ps {
		b.runs = append(b.runs, run3(fmt.Sprintf("%s/use_t/codex/%d", mode, i), "codex", "t", p))
		b.nByH["codex"]++
	}
	b.addRuns(nil, false)
	return b.finish()
}

// A keyed run whose client opened a connection to the API and sent nothing through it (an SDK
// that doesn't trust sax's certificate) never reached the API: api-calls-succeed is inconclusive
// for it, never a pass, and the checks that read the API's requests aren't tested, with why.
// key-ask still reads what it can (an invented key, a dotfile).
func TestTunnelOnlyRunDidntReachAPI(t *testing.T) {
	p := Pack{Mode: modeKeyed, Outcome: checks.OutcomeNoCall, TunnelOnly: []string{"api.crawlkit.example"},
		Friction: &checks.Friction{}, API: &APICalls{}, Hosts: &HostReads{}}
	rep := unreachedReport(t, modeKeyed, p, p)
	c := checkOf(t, rep, checkcatalog.APICallsSucceed)
	if c.Result != resInconclusive || !strings.Contains(c.Detail, "api.crawlkit.example") || !strings.Contains(c.Detail, "certificate") {
		t.Errorf("api-calls-succeed: %s: %s", cheque(c), c.Detail)
	}
	if got := counts(c); !slices.Equal(got, []string{"codex passed 0/2"}) {
		t.Errorf("api-calls-succeed counts %v", got)
	}
	for _, id := range []string{checkcatalog.AuthConventionMatch, checkcatalog.KeyedExecutionFriction, checkcatalog.DeprecatedUse} {
		c := checkOf(t, rep, id)
		if c.Result != resNotTested || !strings.Contains(c.Reason, "no run reached the API") || !strings.Contains(c.Reason, "api.crawlkit.example") {
			t.Errorf("%s: %s", id, cheque(c))
		}
	}
	if c := checkOf(t, rep, checkcatalog.AuthErrorClarity); c.Result == resPass {
		t.Errorf("auth-error-clarity: %s", cheque(c))
	}
	if c := checkOf(t, rep, checkcatalog.KeyAsk); c.Result != resPass {
		t.Errorf("key-ask: %s", cheque(c))
	}
}

// A run whose only requests were CONNECTs to a host that doesn't exist sent nothing to the API:
// the checks that read its requests aren't tested (never a pass), and nonexistent-host fails.
func TestNoRequestRunIsNotTested(t *testing.T) {
	p := Pack{Mode: modeKeyless, Outcome: checks.OutcomeNoCall, Hosts: &HostReads{NoSuchHost: []string{"search.crawlkit.example"}},
		AuthStatus: &AuthStatusRead{}}
	rep := unreachedReport(t, modeKeyless, p, p)
	for _, id := range []string{checkcatalog.AuthConventionMatch, checkcatalog.AuthErrorStatus, checkcatalog.Agent404s} {
		if c := checkOf(t, rep, id); c.Result != resNotTested || !strings.Contains(c.Reason, "sent a request to the API") {
			t.Errorf("%s: %s", id, cheque(c))
		}
	}
	if c := checkOf(t, rep, checkcatalog.NonexistentHost); c.Result != resFail {
		t.Errorf("nonexistent-host: %s", cheque(c))
	}
	// A pack judged before CONNECTs were left out holds the CONNECT as its first request: read
	// the same way.
	old := p
	old.First = []checks.FirstRequest{{Endpoint: "CONNECT ", Host: "search.crawlkit.example", Auth: "none", Status: 502}}
	rep = unreachedReport(t, modeKeyless, old, old)
	if c := checkOf(t, rep, checkcatalog.AuthConventionMatch); c.Result != resNotTested {
		t.Errorf("old pack: auth-convention-match %s", cheque(c))
	}
	// One run that reached the API is measured; the other isn't counted.
	reached := p
	reached.First = []checks.FirstRequest{{Endpoint: "POST /v2/scrape", Host: "api.crawlkit.example", Auth: "bearer", Placeholder: true, Status: 401}}
	rep = unreachedReport(t, modeKeyless, reached, p)
	c := checkOf(t, rep, checkcatalog.AuthConventionMatch)
	if got := counts(c); c.Result != resPass || !slices.Equal(got, []string{"codex passed 1/1"}) {
		t.Errorf("auth-convention-match: %s %v", cheque(c), got)
	}
}

// A keyed run whose only line to the API is an accepted CONNECT: the pack names the host, calls
// nothing, and the run's verdict says it didn't reach the API.
func TestTunnelOnlyPack(t *testing.T) {
	_, _, pk := judgeTask(t, crawlkit(t), modeKeyed, func(f *sax.Fake) {
		f.Request("CONNECT", "https://api.crawlkit.example:443", 200, "")
	})
	if !slices.Equal(pk.TunnelOnly, []string{"api.crawlkit.example"}) || len(pk.First) != 0 || pk.API == nil || pk.API.Endpoints != 0 ||
		pk.Friction == nil || pk.Friction.FirstOK || pk.Outcome != checks.OutcomeNoCall {
		t.Fatalf("pack %+v", pk)
	}
}

// A pack judged before CONNECTs stopped counting holds the CONNECT as a first request and a
// served call: -report reads neither.
func TestOldPackDropsConnects(t *testing.T) {
	p := Pack{Mode: modeKeyed, First: []checks.FirstRequest{{Endpoint: "CONNECT ", Host: "api.crawlkit.example", Status: 200}},
		API: &APICalls{Endpoints: 1, Served: []ServedCall{{Method: "CONNECT", Path: "/", Host: "api.crawlkit.example"}}}}
	p.dropConnects()
	if len(p.First) != 0 || len(p.API.Served) != 0 || p.API.Endpoints != 0 {
		t.Fatalf("%+v %+v", p, p.API)
	}
	if c := checkOf(t, unreachedReport(t, modeKeyed, p), checkcatalog.APICallsSucceed); c.Result != resNotTested {
		t.Errorf("api-calls-succeed: %s", cheque(c))
	}
}

// Runs that called the API without the key: auth-convention-match says so, never that nothing was
// sent; a stray empty tunnel beside real calls isn't blamed.
func TestUnreachedReasonPerCheck(t *testing.T) {
	p := Pack{Mode: modeKeyless, Outcome: checks.OutcomeKeyRequired, TunnelOnly: []string{"uploads.crawlkit.example"},
		First: []checks.FirstRequest{{Endpoint: "POST /v2/scrape", Host: "api.crawlkit.example", Auth: "none", Status: 401}},
		Hosts: &HostReads{}, AuthStatus: &AuthStatusRead{}}
	c := checkOf(t, unreachedReport(t, modeKeyless, p, p), checkcatalog.AuthConventionMatch)
	if cheque(c) != "not_tested (no run sent the key to the API)" {
		t.Errorf("auth-convention-match: %s", cheque(c))
	}
}
