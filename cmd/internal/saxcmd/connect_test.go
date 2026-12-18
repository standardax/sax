package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/rec"
)

// nonexistent-host looks under each declared domain and each configured host, with their
// subdomains: a configured host's sibling counts only when domains lists their parent, a tenant
// of a shared platform never makes the platform's other tenants the vendor's, and IP addresses
// and one-label names are no scope.
func TestHostScopes(t *testing.T) {
	c := crawlkit(t)
	c.Domains = []string{"Crawlkit.example.", "crawlkit-extra.example", "localhost", "10.0.0.1"}
	c.API.Hosts = []string{"api.vendor-cloud.example:8443"}
	c.Docs = []string{"https://acme.platform-docs.example/"}
	c.MCP = "https://[::1]:8080/mcp"
	want := []string{"acme.platform-docs.example", "api.crawlkit.example", "api.vendor-cloud.example", "crawlkit-extra.example", "crawlkit.example"}
	if got := c.hostScopes(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("hostScopes %v, want %v", got, want)
	}
	var reqs []rec.Request
	for _, h := range []string{"typo.crawlkit-extra.example", "eu.vendor-cloud.example", "v2.acme.platform-docs.example",
		"other.platform-docs.example", "unrelated.example", "sub.localhost", "localhost", "10.0.0.1", "eu.api.vendor-cloud.example"} {
		reqs = append(reqs, nxReq("CONNECT", "https://"+h+":443"))
	}
	p := packOfRecord(t, c, modeKeyless, keylessRecord(ckPH, reqs...))
	got := strings.Join(p.Hosts.NoSuchHost, ",")
	if want := "eu.api.vendor-cloud.example,typo.crawlkit-extra.example,v2.acme.platform-docs.example"; got != want {
		t.Errorf("no_such_host %q, want %q", got, want)
	}
}

// keylessRecord is a keyless run's record whose requests are reqs, the key's placeholder ph.
func keylessRecord(ph string, reqs ...rec.Request) rec.Record {
	return rec.Record{Harness: rec.Harness{Name: "claude-code"}, Placeholders: map[string]string{"key/key": ph},
		Keyless: &rec.Keyless{Credentials: []string{"key"}, Cap: 5}, Requests: reqs}
}

const ckPH = "acme_sk_PlaceHolder0123456789abcdef01"

func nxReq(method, u string) rec.Request {
	return rec.Request{Event: rec.Event{Source: "shell", Turn: "start"}, Method: method, URL: u, Status: 502, Lookup: rec.LookupNoSuchHost}
}

func authOKReq(u, body string) rec.Request {
	return rec.Request{Event: rec.Event{Source: "shell", Turn: "start"}, Method: "GET", URL: u, Status: 200,
		Header: map[string][]string{"Authorization": {"Bearer " + ckPH}}, RespBody: []byte(body),
		RespHeader: map[string][]string{"Content-Type": {"application/json"}}}
}

// -report re-grades a run folder from its records for $0: runs judged again (as -rejudge does,
// with this sax-check's pack) report hosts that don't exist and auth errors answered 200, each
// counted per harness; runs judged before the checks leave them Not tested.
func TestReportRegradesConnectChecks(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	records := []rec.Record{
		keylessRecord(ckPH, nxReq("CONNECT", "https://search-prod.acme.example:443"), authOKReq("https://api.acme.example/v2/extract", `{"error":"Invalid API Key","success":false}`)),
		keylessRecord(ckPH, nxReq("CONNECT", "https://search-prod.acme.example:443"), nxReq("CONNECT", "https://docs2.acme.example:443"),
			authOKReq("https://api.acme.example/v2/extract", `{"status":{"error":"yes","message":"Authentication failed"}}`)),
		keylessRecord(ckPH, nxReq("CONNECT", "https://registry.npmjs.example:443")), // not the vendor's
	}
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "probe.json"), &probe.Report{}); err != nil {
		t.Fatal(err)
	}
	write := func(old bool) {
		for i, r := range records {
			p := packOfRecord(t, c, modeKeyless, r)
			if old {
				p.Hosts, p.AuthStatus = nil, nil // a pack judged before the checks
			}
			pk, _ := json.Marshal(p)
			run := filepath.Join(dir, modeKeyless, "use_extract-invoice", "claude-code", strconv.Itoa(i))
			if err := os.MkdirAll(run, 0o755); err != nil {
				t.Fatal(err)
			}
			r.Case = "use/extract-invoice"
			writeJSON(filepath.Join(run, "record.json"), r)
			writeJSON(filepath.Join(run, "verdict.json"), map[string]any{"schema_version": 4, "assertions": []any{}, "metrics": []any{map[string]any{"name": packMetric, "value": string(pk)}}})
		}
	}
	cfg := examplePath
	report := func() *Report {
		var out, errb bytes.Buffer
		if code := run(context.Background(), []string{"-config", cfg, "-run-dir", dir, "-report", "-no-pick", "-json"}, &out, &errb); code != 0 {
			t.Fatalf("exit %d: %s", code, errb.String())
		}
		var rep Report
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatal(err)
		}
		return &rep
	}

	write(true)
	rep := report()
	for _, id := range []string{checkcatalog.NonexistentHost, checkcatalog.AuthErrorStatus} {
		if got := cheque(checkOf(t, rep, id)); got != "not_tested (runs judged before this check; run -report -rejudge)" {
			t.Errorf("old packs, %s: %s", id, got)
		}
	}

	write(false)
	rep = report()
	fs := findings(rep, checkcatalog.NonexistentHost)
	if len(fs) != 1 || fs[0].Status != stAgents || fs[0].Stage != checkcatalog.StageConnect || fs[0].Counts[0].K != 2 || fs[0].Counts[0].N != 3 {
		t.Fatalf("nonexistent-host rows: %+v", fs)
	}
	for _, want := range []string{"search-prod.acme.example (2 runs)", "docs2.acme.example (1 run)"} {
		if !strings.Contains(fs[0].Text, want) {
			t.Errorf("nonexistent-host text %q lacks %q", fs[0].Text, want)
		}
	}
	if strings.Contains(fs[0].Text, "npmjs") || strings.Contains(fs[0].Text, "looks like") {
		t.Errorf("a registry host counted: %q", fs[0].Text)
	}
	if r := checkOf(t, rep, checkcatalog.NonexistentHost); r.Result != resFail {
		t.Errorf("nonexistent-host: %+v", r)
	}
	fs = findings(rep, checkcatalog.AuthErrorStatus)
	if len(fs) != 1 || fs[0].Status != stAgents || fs[0].Counts[0].K != 2 {
		t.Fatalf("auth-error-status rows: %+v", fs)
	}
	for _, want := range []string{"api.acme.example", "GET /v2/extract", `{"error":"Invalid API Key","success":false}`} {
		if !strings.Contains(fs[0].Text, want) {
			t.Errorf("auth-error-status text %q lacks %q", fs[0].Text, want)
		}
	}
	if r := checkOf(t, rep, checkcatalog.AuthErrorStatus); r.Result != resFail {
		t.Errorf("auth-error-status: %+v", r)
	}
	if fs := findings(rep, checkcatalog.FirstRequestValidity); len(fs) > 0 {
		for _, f := range fs {
			if strings.Contains(f.Text, "search-prod") {
				t.Errorf("folded into first-request-validity: %+v", f)
			}
		}
	}
}

// A keyed run's 2xx may be the API's real answer: auth-error-status doesn't read keyed runs, and
// is Not tested with only them; nonexistent-host reads every mode.
func TestAuthErrorStatusKeyedNotTested(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	r := keylessRecord(ckPH, nxReq("CONNECT", "https://search-prod.acme.example:443"), authOKReq("https://api.acme.example/v2/extract", `{"error":"x"}`))
	r.Keyless = nil
	p := packOfRecord(t, c, modeKeyed, r)
	if p.AuthStatus != nil || p.Hosts == nil || len(p.Hosts.NoSuchHost) != 1 {
		t.Fatalf("keyed pack: %+v %+v", p.AuthStatus, p.Hosts)
	}
	b := newBuilder(c, modeKeyed)
	for i := range 2 {
		run := run3(strconv.Itoa(i), "codex", "t", p)
		b.runs = append(b.runs, run)
		b.nByH[run.harness]++
	}
	b.addRuns(nil, false)
	rep := b.finish()
	if got := cheque(checkOf(t, rep, checkcatalog.AuthErrorStatus)); got != "not_tested (keyed runs only: a 2xx may be the API's real answer; measured on keyless runs)" {
		t.Errorf("auth-error-status: %s", got)
	}
	if r := checkOf(t, rep, checkcatalog.NonexistentHost); r.Result != resFail {
		t.Errorf("nonexistent-host: %+v", r)
	}
}

// auth-error-status's quote scrubs key-shaped strings the record's redaction of configured values
// doesn't cover (a token the API echoed) before it cuts the body to 160 bytes.
func TestAuthErrorQuoteScrubbed(t *testing.T) {
	got := quoteBody(`{"error":"invalid key","echo":"sk_live_abcdefgh12345678","pad":"` + strings.Repeat("é", 200) + `"}`)
	if strings.Contains(got, "sk_live_") || !strings.Contains(got, "[redacted]") || len(got) > 160+len("…") || !utf8.ValidString(got) {
		t.Errorf("quote %q", got)
	}
}
