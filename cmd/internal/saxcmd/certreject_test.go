package saxcmd

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/textfmt"
)

// A keyed run whose clients rejected the proxy's certificate on the API (two connections, one with
// an alert and a User-Agent, its key-shaped part scrubbed and its escape dropped, one closed
// without either) gives the host to cert-rejected, apart from a plain empty tunnel, another
// domain's host, and World.Prepare's, an ask turn's and the harness's own rejections; the report
// gives it a Fact row in report.json and report.txt, while the run still never reached the API:
// api-calls-succeed reads it as before, never a call.
func TestCertRejectedIsAFact(t *testing.T) {
	c := crawlkit(t)
	rejected := func(host, alert, ua, source string) rec.Request {
		q := rec.Request{Event: rec.Event{Source: source, Turn: "start"}, Method: "CONNECT", URL: "https://" + host + ":443", Status: 200,
			TLS: rec.TLSClientRejectedCert, TLSAlert: alert}
		if ua != "" {
			q.Header = map[string][]string{"User-Agent": {ua}}
		}
		return q
	}
	r := rec.Record{Turns: []rec.Turn{{Name: "start", Kind: "start"}, {Name: "q", Kind: "ask"}}, Requests: []rec.Request{
		rejected("api.crawlkit.example", "unknown certificate authority", "crawlkit-python/4.2\x1b[31m sk_live_0123456789abcdefghijklmn", "shell"),
		rejected("API.crawlkit.example", "", "", "mcp:notes"),
		rejected("seed.crawlkit.example", "bad certificate", "", "prepare"),
		rejected("api.other.example", "bad certificate", "", "shell"), // not the vendor's
		{Event: rec.Event{Source: "shell", Turn: "start"}, Method: "CONNECT", URL: "https://docs.crawlkit.example:443", Status: 200},
	}}
	asked := rejected("api.crawlkit.example", "bad certificate", "", "shell")
	asked.Turn = "q" // an ask turn's: the person's question, not the agent's work
	harness := rejected("api.crawlkit.example", "bad certificate", "", "harness")
	harness.Harness = true
	r.Requests = append(r.Requests, asked, harness)
	got := certRejections(&r, c.certScopes())
	want := []CertRejection{{Host: "api.crawlkit.example", Connections: 2, Alerts: []string{"unknown certificate authority"},
		Clients: []string{"crawlkit-python/4.2[31m [redacted]"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cert rejections %+v, want %+v", got, want)
	}
	// The run's own pack: the rejected connections are still ones that carried no request.
	_, _, pk := judgeSaved(t, c, r)
	if !reflect.DeepEqual(pk.TunnelOnly, []string{"api.crawlkit.example"}) || pk.API == nil || pk.API.Endpoints != 0 {
		t.Errorf("tunnel_only %v, api %+v: a rejected connection is still one that carried no request", pk.TunnelOnly, pk.API)
	}
	pk.CertRejected = got

	rep := unreachedReport(t, modeKeyed, pk, pk)
	fs := findings(rep, checkcatalog.CertRejected)
	const text = "the test's infrastructure, not the product's or the agent's: a client rejected sax's proxy certificate, from a CA outside its own bundle, on api.crawlkit.example (4 connections; alert: unknown certificate authority; user agent: crawlkit-python/4.2[31m [redacted])"
	if len(fs) != 1 || fs[0].Status != stFact || fs[0].Text != text {
		t.Fatalf("cert-rejected rows %+v", fs)
	}
	if got := counts(checkOf(t, rep, checkcatalog.CertRejected)); len(got) != 1 || !strings.Contains(got[0], "2/2") {
		t.Errorf("cert-rejected counts %v", got)
	}
	if c := checkOf(t, rep, checkcatalog.APICallsSucceed); c.Result != resInconclusive || !strings.Contains(c.Detail, "rejected sax's proxy certificate on api.crawlkit.example") ||
		!strings.Contains(c.Detail, "the test's infrastructure") {
		t.Errorf("api-calls-succeed: %s: %s", cheque(c), c.Detail)
	}
	b, _ := json.Marshal(rep)
	if !strings.Contains(string(b), `"check":"cert-rejected"`) {
		t.Errorf("report.json lacks the row: %s", b)
	}
	var out strings.Builder
	if err := writeReport(&out, rep, false, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(strings.Fields(out.String()), " "), text) || strings.Contains(out.String(), "\x1b") {
		t.Errorf("report.txt:\n%s", out.String())
	}
}

// A client the proxy couldn't mark (it closed without an alert, too late to tell) still counts when
// a command the agent ran failed printing a certificate-rejection marker and the run has an empty
// tunnel to the vendor's host: the row names the marker's canonical name (synonyms once), never
// the output's text. Output alone never counts: a marker with no empty tunnel (a page that
// mentions it), a command that succeeded (a page read), a tunnel the agent later got a request
// through (https or wss), an off-scope host, a refused CONNECT, the harness's fetch tunnel, and a
// marker printed by World.Prepare's, grading's, an ask turn's or a started process aren't the
// agent's client failing on the vendor. Output naming one of two empty hosts counts for it alone.
func TestCertRejectedFromOutput(t *testing.T) {
	c := crawlkit(t)
	connect := func(host, source string) rec.Request {
		return rec.Request{Event: rec.Event{Source: source, Turn: "start"}, Method: "CONNECT", URL: "https://" + host + ":443", Status: 200}
	}
	cmd := func(out string) rec.Command {
		return rec.Command{Event: rec.Event{Source: "shell", Turn: "start"}, TopLevel: true, Line: "python start.py", ExitCode: 1, Output: out}
	}
	const py = "sk_live_0123456789abcdefghijklmn \x1b[31m ssl.SSLCertVerificationError: [SSL: CERTIFICATE_VERIFY_FAILED] certificate verify failed: self-signed certificate in certificate chain (_ssl.c:1010)"
	base := func() rec.Record {
		return rec.Record{Turns: []rec.Turn{{Name: "start", Kind: "start"}, {Name: "q", Kind: "ask"}}}
	}
	r := base()
	r.Requests = []rec.Request{connect("api.crawlkit.example", "shell"), connect("api.crawlkit.example", "shell"), connect("api.other.example", "shell")}
	r.Commands = []rec.Command{cmd(py), cmd("Error: self signed certificate in certificate chain\n  code: 'SELF_SIGNED_CERT_IN_CHAIN'")}
	got := certRejections(&r, c.certScopes())
	want := []CertRejection{{Host: "api.crawlkit.example", Connections: 2, Errors: []string{"CERTIFICATE_VERIFY_FAILED", "SELF_SIGNED_CERT_IN_CHAIN"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("from output: %+v, want %+v", got, want)
	}
	for out, name := range map[string]string{
		`Get "https://x/v1": tls: failed to verify certificate: x509: certificate signed by unknown authority`: "x509: certificate signed by unknown authority",
		"curl: (60) SSL certificate problem: unable to get local issuer certificate":                           "UNABLE_TO_GET_ISSUER_CERT_LOCALLY",
		"curl: (60) SSL certificate problem: certificate has expired":                                          "SSL certificate problem",
		"javax.net.ssl.SSLHandshakeException: PKIX path building failed":                                       "PKIX path building failed",
		"TypeError: fetch failed; cause: Error: unable to verify the first certificate":                        "UNABLE_TO_VERIFY_LEAF_SIGNATURE",
		"error sending request: invalid peer certificate: UnknownIssuer":                                       "invalid peer certificate",
		"OpenSSL::SSL::SSLError: SSL_connect returned=1 errno=0 state=error: certificate verify failed":        "CERTIFICATE_VERIFY_FAILED",
		"Error: self-signed certificate in certificate chain":                                                  "SELF_SIGNED_CERT_IN_CHAIN",
		"code: 'DEPTH_ZERO_SELF_SIGNED_CERT'":                                                                  "DEPTH_ZERO_SELF_SIGNED_CERT",
	} {
		r := base()
		r.Requests = []rec.Request{connect("api.crawlkit.example", "shell")}
		r.Commands = []rec.Command{cmd(out)}
		if got := certRejections(&r, c.certScopes()); len(got) != 1 || !slices.Equal(got[0].Errors, []string{name}) {
			t.Errorf("%q: %+v, want %q", out, got, name)
		}
	}
	for name, mod := range map[string]func(*rec.Record){
		"no empty tunnel": func(r *rec.Record) { r.Requests = nil },
		"reached later": func(r *rec.Record) {
			r.Requests = append(r.Requests, rec.Request{Event: rec.Event{Source: "shell", Turn: "start"}, Method: "POST", URL: "https://api.crawlkit.example/v1/scrape", Status: 200})
		},
		"reached by wss": func(r *rec.Record) {
			r.Requests = append(r.Requests, rec.Request{Event: rec.Event{Source: "shell", Turn: "start"}, Method: "GET", URL: "wss://api.crawlkit.example/v1/stream", Status: 101})
		},
		"reached, scheme in capitals": func(r *rec.Record) {
			r.Requests = append(r.Requests, rec.Request{Event: rec.Event{Source: "shell", Turn: "start"}, Method: "GET", URL: "HTTPS://api.crawlkit.example/v1", Status: 200})
		},
		"command succeeded": func(r *rec.Record) { r.Commands[0].ExitCode = 0 },
		"off scope":         func(r *rec.Record) { r.Requests = []rec.Request{connect("api.other.example", "shell")} },
		"prepare's":         func(r *rec.Record) { r.Commands[0].Source = "prepare" },
		"grade's":           func(r *rec.Record) { r.Commands[0].Source = "grade" },
		"ask turn's":        func(r *rec.Record) { r.Commands[0].Turn = "q" },
		"not top level":     func(r *rec.Record) { r.Commands[0].TopLevel = false },
		"no marker":         func(r *rec.Record) { r.Commands[0].Output = "Traceback: ConnectionResetError" },
		"refused tunnel":    func(r *rec.Record) { r.Requests[0].Refused, r.Requests[0].Status = "vendor spend cap", 502 },
		"harness tunnel":    func(r *rec.Record) { r.Requests[0].Harness = true },
		"fetch tunnel":      func(r *rec.Record) { r.Requests[0].Source = "harness" },
		"prepare tunnel":    func(r *rec.Record) { r.Requests[0].Source = "prepare" },
		"ask turn tunnel":   func(r *rec.Record) { r.Requests[0].Turn = "q" },
	} {
		r := base()
		r.Requests = []rec.Request{connect("api.crawlkit.example", "shell")}
		r.Commands = []rec.Command{cmd(py)}
		mod(&r)
		if got := certRejections(&r, c.certScopes()); len(got) != 0 {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// Output naming one of two empty hosts counts for that one alone.
	r = base()
	r.Requests = []rec.Request{connect("api.crawlkit.example", "shell"), connect("docs.crawlkit.example", "shell")}
	r.Commands = []rec.Command{cmd("HTTPSConnectionPool(host='api.crawlkit.example', port=443): Max retries exceeded (Caused by SSLError(SSLCertVerificationError(1, '[SSL: CERTIFICATE_VERIFY_FAILED]')))")}
	if got := certRejections(&r, c.certScopes()); len(got) != 1 || got[0].Host != "api.crawlkit.example" {
		t.Errorf("named host: %+v", got)
	}
	// A host the proxy marked keeps its proxy row, gaining the markers: never a second row.
	r = base()
	marked := connect("api.crawlkit.example", "shell")
	marked.TLS = rec.TLSClientRejectedCert
	r.Requests = []rec.Request{marked}
	r.Commands = []rec.Command{cmd(py)}
	if got := certRejections(&r, c.certScopes()); len(got) != 1 || got[0].Connections != 1 || !slices.Equal(got[0].Errors, []string{"CERTIFICATE_VERIFY_FAILED"}) {
		t.Errorf("marked and printed: %+v", got)
	}
	// The report's row leads with whose it is, names the markers, and carries nothing of the output.
	rep := unreachedReport(t, modeKeyed, Pack{Mode: modeKeyed, TunnelOnly: []string{"api.crawlkit.example"}, API: &APICalls{}, CertRejected: want})
	fs := findings(rep, checkcatalog.CertRejected)
	if len(fs) != 1 || fs[0].Status != stFact || !strings.HasPrefix(fs[0].Text, "the test's infrastructure, not the product's or the agent's:") ||
		!strings.Contains(fs[0].Text, "agents' output: CERTIFICATE_VERIFY_FAILED, SELF_SIGNED_CERT_IN_CHAIN") {
		t.Errorf("rows %+v", fs)
	}
	b, _ := json.Marshal(rep)
	var out strings.Builder
	if err := writeReport(&out, rep, true, true); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{string(b), out.String()} {
		if strings.Contains(s, "sk_live_") || strings.Contains(s, "x1b") || strings.Contains(s, "_ssl.c") {
			t.Errorf("the output leaked into the report: %s", s)
		}
	}
	// Every reads-the-API check that no run measured says the certificate was rejected.
	if c := checkOf(t, rep, checkcatalog.AuthConventionMatch); c.Result != resNotTested || !strings.Contains(c.Reason, "rejected sax's proxy certificate on api.crawlkit.example") {
		t.Errorf("auth-convention-match: %s", cheque(c))
	}
}

// outcomeRun is a keyed run of task scrape-billing in harness h, its outcome deciding: passed,
// failed (reaching the API), cert-blocked (a client rejected sax's certificate on the API and the
// run sent nothing), tunnel (a connection that carried nothing, no rejection seen), or docs-cert
// (a rejection on the docs' host beside an empty tunnel to the API).
func outcomeRun(dir, h, kind string) taskRun {
	p := Pack{Mode: modeKeyed, OutcomeDecides: true, First: scraped, API: &APICalls{Endpoints: 1}}
	o := RunOutcome{Verdict: outcomePassed, Outcome: outcomePassed, DecidedBy: "program_output", OutcomeChecked: true}
	empty := Pack{Mode: modeKeyed, OutcomeDecides: true, TunnelOnly: []string{"api.crawlkit.example"}, API: &APICalls{}}
	switch kind {
	case "failed":
	case "cert-blocked":
		p = empty
		p.CertRejected = []CertRejection{{Host: "api.crawlkit.example", Connections: 1, Errors: []string{"CERTIFICATE_VERIFY_FAILED"}}}
	case "tunnel":
		p = empty
	case "docs-cert":
		p = empty
		p.CertRejected = []CertRejection{{Host: "docs.crawlkit.example", Connections: 1}}
	}
	if kind != "passed" {
		o = RunOutcome{Verdict: outcomeFailed, Outcome: outcomeFailed, DecidedBy: "program_output", OutcomeChecked: true, Reason: "the last run printed an error"}
	}
	r := run3(dir, h, "scrape-billing", p)
	o.Dir, o.Task, o.Harness, o.Mode = r.dir, r.task, r.harness, modeKeyed
	r.outcome = o
	return r
}

// outcomeReport is the report of runs, each "harness:kind" (outcomeRun), named a, b, c...
func outcomeReport(t *testing.T, runs ...string) *Report {
	t.Helper()
	b := newBuilder(withOutcome(t), modeKeyed)
	for i, hk := range runs {
		h, kind, _ := strings.Cut(hk, ":")
		b.runs = append(b.runs, outcomeRun(string(rune('a'+i)), h, kind))
		b.nByH[h]++
	}
	b.addRuns(nil, false)
	return b.finish()
}

// A run whose outcome failed because its client rejected sax's certificate on the API and never
// reached it failed for the test's infrastructure: task-outcome's row for it is Not settled,
// saying so first, never "Agents hit this"; api-calls-succeed and cert-rejected name the same
// runs; report.json's outcome carries the class. So does a run whose connection to the API
// carried nothing without a rejection seen. A rejection on the docs' host never excuses the
// API's empty tunnel as cert-rejected, and a run that reached the API and failed is still the
// agents' failure. A harness whose only failed runs are the test's shows unsure, never failed,
// beside one whose agents failed.
func TestCertBlockedOutcomeIsNotTheAgents(t *testing.T) {
	agents := func(rep *Report) []Finding {
		var out []Finding
		for _, st := range rep.Stages {
			for _, f := range st.Findings {
				if f.Status == stAgents {
					out = append(out, f)
				}
			}
		}
		return out
	}
	rep := outcomeReport(t, "codex:passed", "codex:passed", "codex:passed", "codex:passed", "codex:cert-blocked", "codex:cert-blocked")
	if fs := agents(rep); len(fs) != 0 {
		t.Errorf("a test-caused failure reads as the agents': %+v", fs)
	}
	to := checkOf(t, rep, checkcatalog.TaskOutcome)
	if to.Result != resInconclusive || !strings.HasPrefix(to.Detail, "use/scrape-billing: the test's infrastructure, not the product's or the agent's: a client rejected sax's proxy certificate on api.crawlkit.example") {
		t.Errorf("task-outcome: %s: %s", cheque(to), to.Detail)
	}
	if got := counts(to); !slices.Equal(got, []string{"codex passed 4/6"}) {
		t.Errorf("task-outcome counts %v", got)
	}
	api := checkOf(t, rep, checkcatalog.APICallsSucceed)
	if api.Result != resInconclusive || !strings.Contains(api.Detail, "rejected sax's proxy certificate on api.crawlkit.example") {
		t.Errorf("api-calls-succeed: %s: %s", cheque(api), api.Detail)
	}
	for _, id := range []string{checkcatalog.TaskOutcome, checkcatalog.APICallsSucceed, checkcatalog.CertRejected} {
		var ev []string
		for _, f := range findings(rep, id) {
			if f.Status != stFact || id == checkcatalog.CertRejected {
				ev = append(ev, f.Evidence...)
			}
		}
		if !slices.Equal(ev, []string{"e", "f"}) {
			t.Errorf("%s names runs %v, want e and f", id, ev)
		}
	}
	classes := func(rep *Report) []string {
		var out []string
		for _, o := range rep.Outcomes {
			out = append(out, o.Class)
		}
		return out
	}
	if got := classes(rep); !slices.Equal(got, []string{"", "", "", "", "infrastructure", "infrastructure"}) {
		t.Errorf("report.json outcome classes %q", got)
	}

	// A connection that carried nothing, no rejection seen: the test's too, saying "most often".
	rep = outcomeReport(t, "codex:passed", "codex:tunnel", "codex:tunnel")
	to = checkOf(t, rep, checkcatalog.TaskOutcome)
	if to.Result != resInconclusive || !strings.Contains(to.Detail, "opened a connection to api.crawlkit.example") || !strings.Contains(to.Detail, tunnelWhy) || len(agents(rep)) != 0 {
		t.Errorf("tunnel only: task-outcome %s: %s", cheque(to), to.Detail)
	}
	if got := classes(rep); !slices.Equal(got, []string{"", "infrastructure", "infrastructure"}) {
		t.Errorf("tunnel only: classes %q", got)
	}

	// A rejection on the docs' host doesn't make the API's empty tunnel cert-rejected.
	rep = outcomeReport(t, "codex:docs-cert", "codex:docs-cert")
	for _, id := range []string{checkcatalog.TaskOutcome, checkcatalog.APICallsSucceed} {
		if c := checkOf(t, rep, id); strings.Contains(c.Detail, "rejected sax's proxy certificate") || !strings.Contains(c.Detail, tunnelWhy) {
			t.Errorf("docs' rejection: %s: %s", id, c.Detail)
		}
	}

	// Reached the API, then failed: the agents' failure, as before.
	rep = outcomeReport(t, "codex:failed", "codex:failed")
	if to := checkOf(t, rep, checkcatalog.TaskOutcome); to.Result != resFail {
		t.Errorf("reached the API: task-outcome %s: %s", cheque(to), to.Detail)
	}
	if got := classes(rep); !slices.Equal(got, []string{"", ""}) {
		t.Errorf("reached the API: classes %q", got)
	}

	// Two harnesses: Claude Code's failures are the test's, Codex's the agents'. The check fails,
	// on Codex's column; Claude Code's is unsure.
	rep = outcomeReport(t, "claude-code:passed", "claude-code:passed", "claude-code:cert-blocked", "claude-code:cert-blocked",
		"codex:passed", "codex:passed", "codex:failed", "codex:failed")
	to = checkOf(t, rep, checkcatalog.TaskOutcome)
	if to.Result != resFail {
		t.Fatalf("two harnesses: %s", cheque(to))
	}
	g := textfmt.For(true)
	var cells []string
	for _, k := range to.Counts {
		cells = append(cells, k.Harness+" "+countCell(to.Result, k, g))
	}
	if !slices.Equal(cells, []string{"claude-code " + textfmt.Mark(g.Unsure) + " 2/4", "codex " + textfmt.Mark(g.Fail) + " 2/4"}) {
		t.Errorf("two harnesses' cells %q", cells)
	}
}
