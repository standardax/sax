package main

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

// registered is a host's registered domain: its last two labels, three under a country code's
// common second level.
func TestRegisteredDomain(t *testing.T) {
	for in, want := range map[string]string{
		"api.vendor.test":        "vendor.test",
		"API.Vendor.Test.":       "vendor.test",
		"vendor.test":            "vendor.test",
		"a.b.vendor.co.uk":       "vendor.co.uk",
		"docs.vendor.com.au":     "vendor.com.au",
		"api.vendor.co":          "vendor.co",
		"www.co.example":         "co.example",
		"localhost":              "",
		"127.0.0.1":              "",
		"[::1]":                  "",
		"":                       "",
		"searchapi.vendor.co.jp": "vendor.co.jp",
	} {
		if got := registered(in); got != want {
			t.Errorf("registered(%q) = %q, want %q", in, got, want)
		}
	}
	c := crawlkit(t)
	c.API.Hosts = []string{"eu.crawlkit-api.example"}
	c.MCP = "https://mcp.crawlkit.dev/mcp"
	got := c.vendorDomains()
	want := []string{"crawlkit-api.example", "crawlkit.dev", "crawlkit.example"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("vendorDomains %v, want %v", got, want)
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
	for _, want := range []string{"search-prod.acme.example (2 runs)", "docs2.acme.example (looks like the docs; 1 run)"} {
		if !strings.Contains(fs[0].Text, want) {
			t.Errorf("nonexistent-host text %q lacks %q", fs[0].Text, want)
		}
	}
	if strings.Contains(fs[0].Text, "npmjs") {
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
