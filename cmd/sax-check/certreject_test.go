package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/rec"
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
	const text = "a client rejected a certificate from a CA outside its own bundle on api.crawlkit.example (4 connections; alert: unknown certificate authority; user agent: crawlkit-python/4.2[31m [redacted])"
	if len(fs) != 1 || fs[0].Status != stFact || fs[0].Text != text {
		t.Fatalf("cert-rejected rows %+v", fs)
	}
	if got := counts(checkOf(t, rep, checkcatalog.CertRejected)); len(got) != 1 || !strings.Contains(got[0], "2/2") {
		t.Errorf("cert-rejected counts %v", got)
	}
	if c := checkOf(t, rep, checkcatalog.APICallsSucceed); c.Result != resInconclusive {
		t.Errorf("api-calls-succeed: %s", cheque(c))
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
