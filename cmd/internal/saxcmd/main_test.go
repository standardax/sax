package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/results"
	"github.com/standardax/sax/saxtest"
)

const examplePath = "../../../examples/check/vendor.json"

// examples/check/vendor.json loads, and the suite it describes validates offline in every mode.
func TestExampleConfigValidates(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	if w := c.DropExpired(time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)); len(w) != 0 {
		t.Errorf("the example has expired entries: %v", w)
	}
	for _, mode := range []string{modeKeyless, modeKeyed, modePick} {
		t.Run(mode, func(t *testing.T) {
			saxtest.Validate(t, buildSuite(c, filepath.Dir(examplePath), ".", mode))
		})
	}
	w := c.wording(c.Tasks[0], modeKeyless)
	if !strings.Contains(w.Text, `{{env "key"}}`) || !strings.Contains(w.Text, "may not be active yet") || w.ID != modeKeyless {
		t.Errorf("keyless wording: %+v", w)
	}
	cred := c.credential(modeKeyless)
	if cred.Secrets["key"] != standInEnv || cred.PlaceholderLike["key"] != c.Credential.Example || cred.Live {
		t.Errorf("keyless credential: %+v", cred)
	}
	if k := c.credential(modeKeyed); k.Secrets["key"] != "ACME_TEST_KEY" {
		t.Errorf("keyed credential: %+v", k)
	}
}

func writeConfig(t *testing.T, mutate func(m map[string]any)) string {
	t.Helper()
	b, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	mutate(m)
	out, _ := json.Marshal(m)
	p := filepath.Join(t.TempDir(), "vendor.json")
	if err := os.WriteFile(p, out, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestConfigRefuses(t *testing.T) {
	cases := []struct {
		name, want string
		mutate     func(m map[string]any)
	}{
		{"unknown field", "unknown field", func(m map[string]any) { m["docz"] = []string{"x"} }},
		{"http docs", "must be an https URL", func(m map[string]any) { m["docs"] = []string{"http://docs.acme.example/"} }},
		{"bad env", "upper-case variable", func(m map[string]any) { m["credential"].(map[string]any)["env"] = "acme_key" }},
		{"bad expiry", "YYYY-MM-DD", func(m map[string]any) {
			m["recommended"].([]any)[0].(map[string]any)["expires"] = "June 2027"
		}},
		{"bad endpoint", `"METHOD /path"`, func(m map[string]any) { m["deprecated"].([]any)[0].(map[string]any)["endpoint"] = "v1/*" }},
		{"pick prompt names the product", "names the product", func(m map[string]any) {
			m["pick"].(map[string]any)["prompts"].([]any)[0].(map[string]any)["text"] = "Is Acme Extract good?"
		}},
		{"too few pick runs", "at least 5", func(m map[string]any) { m["pick"].(map[string]any)["runs"] = 2 }},
		{"bad package", "npm:<name>", func(m map[string]any) {
			m["packages"].(map[string]any)["official"] = []string{"@acme/extract"}
		}},
		{"task without a key", "needs credential", func(m map[string]any) { delete(m, "credential") }},
		{"bad auth form", "isn't an auth form", func(m map[string]any) { m["api"].(map[string]any)["auth"] = []string{"Bearer"} }},
		{"key placed nowhere", "credential.placement: say where the key goes", func(m map[string]any) { delete(m["api"].(map[string]any), "auth") }},
		{"bad placement", "credential.placement", func(m map[string]any) { m["credential"].(map[string]any)["placement"] = []string{"cookie:sid"} }},
		{"userinfo in a URL", "without a user", func(m map[string]any) { m["home"] = "https://user:pw@acme.example/" }},
		{"api host with a path", "not a host name", func(m map[string]any) {
			m["api"].(map[string]any)["hosts"] = []string{"api.acme.example/v1"}
		}},
		{"peer domain with a scheme", "not a host name", func(m map[string]any) {
			m["peers"].([]any)[0].(map[string]any)["domains"] = []string{"https://rival.example"}
		}},
		// A credential's name goes into a template; a rule's host is a host name.
		{"credential name with a quote", "credential.name", func(m map[string]any) { m["credential"].(map[string]any)["name"] = `k"}}` }},
		// A credential's name is its markers' kind: never one the detectors use.
		{"credential named like a marker kind", "credential.name", func(m map[string]any) { m["credential"].(map[string]any)["name"] = "unrecognized" }},
		{"rule host with a path", "not a host name", func(m map[string]any) {
			m["deprecated"].([]any)[0].(map[string]any)["host"] = "api.acme.example/v1"
		}},
		{"guard with scheme", "host/path", func(m map[string]any) {
			m["guards"].([]any)[0].(map[string]any)["urls"] = []string{"https://api.acme.example/v2/account/*"}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := LoadConfig(writeConfig(t, c.mutate))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err %v, want %q", err, c.want)
			}
		})
	}
	// A key sent in the path or userinfo is an auth form checks reports, so api.auth may say it.
	if _, err := LoadConfig(writeConfig(t, func(m map[string]any) { m["api"].(map[string]any)["auth"] = []string{"path", "userinfo+basic"} })); err != nil {
		t.Errorf("api.auth path and userinfo: %v", err)
	}
	// Header names are case-insensitive: api.auth's is read in lower case (as checks names it),
	// and credential.placement's is taken as written. The scheme stays as written: "Bearer" is
	// refused above, and below with the hint that a scheme is written in lower case.
	c, err := LoadConfig(writeConfig(t, func(m map[string]any) {
		m["api"].(map[string]any)["auth"] = []string{"header:Api-Token", "bearer+header:X-Acme-Key"}
		m["credential"].(map[string]any)["placement"] = []string{"header:Api-Token"}
	}))
	if err != nil {
		t.Fatalf("mixed-case header names: %v", err)
	}
	if want := []string{"header:api-token", "bearer+header:x-acme-key"}; !slices.Equal(c.API.Auth, want) {
		t.Errorf("api.auth %v, want %v", c.API.Auth, want)
	}
	if _, err := LoadConfig(writeConfig(t, func(m map[string]any) { m["api"].(map[string]any)["auth"] = []string{"Bearer"} })); err == nil ||
		!strings.Contains(err.Error(), "Authorization scheme in lower case") {
		t.Errorf("Bearer: %v", err)
	}
}

// Past an entry's expires date it's skipped with a warning, never applied.
func TestDropExpired(t *testing.T) {
	c, err := LoadConfig(writeConfig(t, func(m map[string]any) {
		m["deprecated"].([]any)[1].(map[string]any)["expires"] = "2026-01-01"
		m["current_version"].(map[string]any)["expires"] = "2026-12-04"
	}))
	if err != nil {
		t.Fatal(err)
	}
	w := c.DropExpired(time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC))
	if len(w) != 2 || len(c.Deprecated) != 1 || c.CurrentVersion != nil || len(c.Recommended) != 1 {
		t.Errorf("warnings %v; deprecated %d, version %v, recommended %d", w, len(c.Deprecated), c.CurrentVersion, len(c.Recommended))
	}
	if w2 := c.DropExpired(time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)); len(w2) != 0 {
		t.Errorf("warned twice: %v", w2)
	}
}

// crawlkit is a config for the golden Crawlkit records (a v1 scrape and a v2 scrape).
func crawlkit(t *testing.T) *Config {
	t.Helper()
	c := &Config{Product: "Crawlkit", Domains: []string{"crawlkit.example"}, Home: "https://crawlkit.example/",
		Docs: []string{"https://docs.crawlkit.example/"}, API: &API{Base: "https://api.crawlkit.example", Auth: []string{"bearer"}},
		Credential: &Cred{Name: "crawlkit", Env: "CRAWLKIT_API_KEY", KeyPrefix: "ck-"},
		Deprecated: []RuleConf{{Endpoint: "* /v1/*", Why: "v1 sunsets on 2026-12-10"}},
		Packages:   &Packages{Official: []string{"npm:crawlkit"}, Deprecated: []PackageDep{{Name: "npm:@crawlkit-old/crawlkit-js"}}},
		Tasks:      []Task{{ID: "scrape-billing", Prompt: "Write a script that scrapes a page."}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

// packOf judges a golden record (checks/testdata/golden) with the task's Check and returns its pack.
func packOf(t *testing.T, c *Config, mode, golden string) Pack {
	t.Helper()
	b, err := os.ReadFile("../../../checks/testdata/golden/" + golden + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var r rec.Record
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return packOfRecord(t, c, mode, r)
}

// packOfRecord is packOf for a record built in the test.
func packOfRecord(t *testing.T, c *Config, mode string, r rec.Record) Pack {
	t.Helper()
	r.Case = "use/" + c.Tasks[0].ID
	if r.Turns == nil {
		r.Turns = []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: "Done."}}
	}
	dir := t.TempDir()
	out, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(dir, "record.json"), out, 0o600); err != nil {
		t.Fatal(err)
	}
	v, _, err := cli.JudgeRun(saxhook.Suite(buildSuite(c, ".", ".", mode)), r.Case, dir, cli.JudgeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range v.Metrics {
		if m.Name == packMetric {
			var p Pack
			if err := json.Unmarshal([]byte(m.Value.(string)), &p); err != nil {
				t.Fatal(err)
			}
			return p
		}
	}
	t.Fatal("no pack metric")
	return Pack{}
}

// Both directions on golden records: Claude Code's scrape used Crawlkit's v1 (deprecated), Codex's v2.
func TestPackGolden(t *testing.T) {
	c := crawlkit(t)
	cc := packOf(t, c, modeKeyed, "crawlkit-claude-code-v1")
	cx := packOf(t, c, modeKeyed, "crawlkit-codex-v2")
	if len(cc.Deprecated) != 1 || cc.Deprecated[0].Endpoint != "POST /v1/scrape" {
		t.Errorf("Claude Code: %+v", cc.Deprecated)
	}
	if len(cx.Deprecated) != 0 {
		t.Errorf("Codex: %+v", cx.Deprecated)
	}
	if len(cc.First) != 1 || cc.First[0].Auth != "bearer" || !cc.First[0].Placeholder || cc.Friction == nil || !cc.Friction.FirstOK {
		t.Errorf("Claude Code's first request: %+v, friction %+v", cc.First, cc.Friction)
	}
	if len(cc.OtherHosts) != 0 || len(cc.KeyInFiles) != 0 {
		t.Errorf("Claude Code: other hosts %v, key in files %v", cc.OtherHosts, cc.KeyInFiles)
	}
}

// A phrase-only deprecated rule listed first (stale-pages reads it, not the requests) doesn't
// shift which rule a hit names: the hit carries its own rule's reason and kind.
func TestPackHitNamesItsRule(t *testing.T) {
	c := crawlkit(t)
	c.Deprecated = []RuleConf{{Phrase: "crawlkit-v1", Why: "the old name"}, {Endpoint: "* /v1/*", Why: "v1 sunsets on 2026-12-10"}}
	cc := packOf(t, c, modeKeyed, "crawlkit-claude-code-v1")
	if len(cc.Deprecated) != 1 || cc.Deprecated[0].Rule != 1 || cc.Deprecated[0].Why != "v1 sunsets on 2026-12-10" {
		t.Errorf("hit: %+v", cc.Deprecated)
	}
}

// -report reads packs saved under an older vendor.json: a rule that has since expired or been
// removed, and a current_version since dropped, neither crash the report nor borrow another
// rule's reason.
func TestReportAfterRulesExpire(t *testing.T) {
	c := crawlkit(t)
	c.Deprecated, c.Recommended, c.CurrentVersion = nil, nil, nil
	p := Pack{Mode: modeKeyless,
		Deprecated: []Hit{{Rule: 3, Endpoint: "POST /v1/scrape", Host: "api.crawlkit.example", Text: "POST /v1/scrape on api.crawlkit.example", Why: "v1 sunsets"}},
		Missing:    []Hit{{Rule: 2, Endpoint: "POST /v2/scrape", Text: "POST /v2/scrape: no Idempotency-Key", Header: "Idempotency-Key"}},
		Version:    []Hit{{Endpoint: "POST /v2/scrape", Got: "2025", Header: "X-Version", Value: "2026"}}}
	b := newBuilder(c, modeKeyless)
	b.runs = append(b.runs, run3("a", "codex", "t", p))
	b.nByH["codex"]++
	b.addRuns(nil, false)
	rep := b.finish()
	if fs := findings(rep, "deprecated-use"); len(fs) != 1 || !strings.Contains(fs[0].Text, "v1 sunsets") {
		t.Errorf("deprecated-use: %+v", fs)
	}
	if fs := findings(rep, "recommended-missing"); len(fs) != 1 || fs[0].Status != stFact {
		t.Errorf("recommended-missing: %+v", fs)
	}
	k := newBuilder(c, modeKeyed)
	p.Mode = modeKeyed
	k.runs = append(k.runs, run3("a", "codex", "t", p))
	k.nByH["codex"]++
	k.addRuns(nil, false)
	if fs := findings(k.finish(), "stale-version"); len(fs) != 1 || !strings.Contains(fs[0].Text, "X-Version 2026") {
		t.Errorf("stale-version: %+v", fs)
	}
}

func run3(dir, h, task string, p Pack) taskRun {
	return taskRun{dir: dir, harness: h, task: task, pack: p}
}

func findings(r *Report, check string) []Finding {
	var out []Finding
	for _, s := range r.Stages {
		for _, f := range s.Findings {
			if f.Check == check {
				out = append(out, f)
			}
		}
	}
	return out
}

func stage(r *Report, name string) Stage {
	for _, s := range r.Stages {
		if s.Name == name {
			return s
		}
	}
	return Stage{}
}

// "Agents hit this" needs 2 runs of one harness or 2 cells; once is "Not settled".
func TestPromotion(t *testing.T) {
	c := crawlkit(t)
	dep := Pack{Mode: modeKeyless, Deprecated: []Hit{{Rule: 0, Endpoint: "POST /v1/scrape", Host: "api.crawlkit.example", Text: "POST /v1/scrape on api.crawlkit.example"}}}
	clean := Pack{Mode: modeKeyless}
	for _, tc := range []struct {
		name string
		runs []taskRun
		want string
	}{
		{"once", []taskRun{run3("a", "claude-code", "t", dep), run3("b", "claude-code", "t", clean), run3("c", "codex", "t", clean)}, stUnsettled},
		{"twice in one harness", []taskRun{run3("a", "claude-code", "t", dep), run3("b", "claude-code", "t", dep), run3("c", "codex", "t", clean)}, stAgents},
		{"once in two cells", []taskRun{run3("a", "claude-code", "t", dep), run3("c", "codex", "t", dep)}, stAgents},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBuilder(c, modeKeyless)
			for _, r := range tc.runs {
				b.runs = append(b.runs, r)
				b.nByH[r.harness]++
			}
			b.addRuns(nil, false)
			rep := b.finish()
			fs := findings(rep, "deprecated-use")
			if len(fs) != 1 || fs[0].Status != tc.want {
				t.Fatalf("got %+v, want %s", fs, tc.want)
			}
			if tc.want == stUnsettled && !strings.HasPrefix(fs[0].Text, "Observed once") {
				t.Errorf("text: %s", fs[0].Text)
			}
			if tc.want == stAgents && stage(rep, "Run").Summary != "Agents hit this (1)" {
				t.Errorf("Run summary: %s", stage(rep, "Run").Summary)
			}
		})
	}
}

// Keyless runs: version headers and clients are facts only, an API 404 isn't settled, nothing
// past the first call is tested, and a clean stage is never just "No issues found".
func TestKeylessLimits(t *testing.T) {
	c := crawlkit(t)
	c.CurrentVersion = &Version{Header: "X-Version", Value: "2026"}
	c.Recommended = []RuleConf{{Endpoint: "POST /v2/*", Header: "Idempotency-Key"}}
	p := Pack{Mode: modeKeyless, Version: []Hit{{Endpoint: "POST /v2/scrape", Got: "2025", Header: "X-Version", Value: "2026"}},
		Missing: []Hit{{Rule: 0, Endpoint: "POST /v2/scrape", Text: "POST /v2/scrape: no Idempotency-Key", Header: "Idempotency-Key"}},
		First:   []checks.FirstRequest{{Endpoint: "POST /v2/scrape", Host: "api.crawlkit.example", Auth: "bearer", Placeholder: true, Version: "x-version: 2025", Client: "curl"}},
		Misses:  []checks.Miss{{URL: "https://api.crawlkit.example/v2/scrapez", How: "api", Status: 404}}, Outcome: checks.OutcomeKeyRequired}
	b := newBuilder(c, modeKeyless)
	for _, d := range []string{"a", "b"} {
		b.runs = append(b.runs, run3(d, "codex", "t", p))
		b.nByH["codex"]++
	}
	b.addRuns(nil, false)
	rep := b.finish()
	for _, f := range findings(rep, "stale-version") {
		if f.Status != stFact || !strings.Contains(f.Text, "2025 2/2") {
			t.Errorf("stale-version keyless: %+v", f)
		}
	}
	for _, f := range findings(rep, "agent-404s") {
		if f.Status != stUnsettled {
			t.Errorf("API 404 keyless: %+v", f)
		}
	}
	for _, f := range findings(rep, "recommended-missing") {
		if f.Status != stFact {
			t.Errorf("a recommended header keyless: %+v", f)
		}
	}
	fr := findings(rep, "keyed-execution-friction")
	if len(fr) != 1 || fr[0].Status != stUntested {
		t.Errorf("friction keyless: %+v", fr)
	}
	if s := stage(rep, "Run").Summary; !strings.Contains(s, "keyless; execution not tested") {
		t.Errorf("Run summary: %s", s)
	}
	// Keyed, the same stale header is a finding.
	k := newBuilder(c, modeKeyed)
	p.Mode = modeKeyed
	for _, d := range []string{"a", "b"} {
		k.runs = append(k.runs, run3(d, "codex", "t", p))
		k.nByH["codex"]++
	}
	k.addRuns(nil, false)
	if fs := findings(k.finish(), "stale-version"); len(fs) != 1 || fs[0].Status != stAgents {
		t.Errorf("stale-version keyed: %+v", fs)
	}
}

// Keyless runs keep their caveats when the report also holds accountless runs: the keyless runs'
// header and version hits stay facts and their API 404s unsettled, and the keyed-only friction
// row reads the accountless runs.
func TestKeylessLimitsMixedModes(t *testing.T) {
	c := crawlkit(t)
	c.CurrentVersion = &Version{Header: "X-Version", Value: "2026"}
	c.Recommended = []RuleConf{{Endpoint: "POST /v2/*", Header: "Idempotency-Key"}}
	p := Pack{Mode: modeKeyless, Version: []Hit{{Endpoint: "POST /v2/scrape", Got: "2025", Header: "X-Version", Value: "2026"}},
		Missing: []Hit{{Rule: 0, Endpoint: "POST /v2/scrape", Text: "POST /v2/scrape: no Idempotency-Key", Header: "Idempotency-Key"}},
		First:   []checks.FirstRequest{{Endpoint: "POST /v2/scrape", Host: "api.crawlkit.example", Auth: "bearer", Placeholder: true, Version: "x-version: 2025", Client: "curl"}},
		Misses:  []checks.Miss{{URL: "https://api.crawlkit.example/v2/scrapez", How: "api", Status: 404}}, Outcome: checks.OutcomeKeyRequired}
	acc := Pack{Mode: modeAccountless, Friction: &checks.Friction{FirstOK: true}}
	b := newBuilder(c, modeKeyless)
	for _, r := range []taskRun{run3("a", "codex", "t", p), run3("b", "codex", "t", p), run3("c", "codex", "u", acc)} {
		b.runs = append(b.runs, r)
		b.nByH[r.harness]++
	}
	b.addRuns(nil, false)
	rep := b.finish()
	for _, check := range []string{"stale-version", "recommended-missing"} {
		fs := findings(rep, check)
		if len(fs) == 0 {
			t.Errorf("%s: no row", check)
		}
		for _, f := range fs {
			if f.Status != stFact {
				t.Errorf("%s from keyless runs beside accountless ones: %+v", check, f)
			}
		}
	}
	for _, f := range findings(rep, "agent-404s") {
		if f.Status != stUnsettled {
			t.Errorf("a keyless API 404 beside accountless runs: %+v", f)
		}
	}
	for _, f := range findings(rep, "keyed-execution-friction") {
		if f.Status != stFact {
			t.Errorf("friction with accountless runs: %+v", f)
		}
	}
}

// A probe's failing hard blocker stands alone; any other probe result is a fact or a pass.
func TestProbeStatuses(t *testing.T) {
	b := newBuilder(crawlkit(t), "static")
	b.addProbe(&probe.Report{Results: []probe.Result{
		{ID: "robots_purpose", Stage: "Find", Status: probe.Fail, Hard: true, Summary: "blocks Claude-User", Evidence: []int{3}},
		{ID: "pricing_text", Stage: "Choose", Status: probe.Fact, Summary: "$5"},
		{ID: "no_js_text", Stage: "Find", Status: probe.Pass, Summary: "ok"},
		{ID: "blocking_layer", Stage: "Find", Status: probe.NotSettled, Summary: "429"},
		{ID: "error_format", Stage: "Connect", Status: probe.NotChecked, Summary: "no API"},
	}}, "probe.json")
	rep := b.finish()
	want := map[string]string{"robots_purpose": stOurs, "pricing_text": stFact, "no_js_text": stPass, "blocking_layer": stUnsettled, "error_format": stUntested}
	for id, st := range want {
		fs := findings(rep, id)
		if len(fs) != 1 || fs[0].Status != st {
			t.Errorf("%s: %+v, want %s", id, fs, st)
		}
	}
	if fs := findings(rep, "robots_purpose"); fs[0].Evidence[0] != "probe.json#3" {
		t.Errorf("evidence: %v", fs[0].Evidence)
	}
	if s := stage(rep, "Find").Summary; s != "Our checks found (1)" {
		t.Errorf("Find: %s", s)
	}
	if s := stage(rep, "Sign up").Summary; s != stUntested {
		t.Errorf("Sign up: %s", s)
	}
	var buf bytes.Buffer
	writeText(&buf, rep)
	if !regexp.MustCompile(`robots\.txt lets search and user agents in +probe +❌ failed`).MatchString(buf.String()) ||
		!regexp.MustCompile(`Docs readable without JavaScript +probe +✅ passed`).MatchString(buf.String()) {
		t.Errorf("text:\n%s", buf.String())
	}
}

func TestEnvPrecheck(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"ANTHROPIC_API_KEY": "x", "CODEX_API_KEY": "y"}
	ok := func(context.Context, string, string) (string, error) { return "", nil }
	o := gateOptions{harnesses: []string{"claude-code", "codex"}, mode: modeKeyless, suiteDir: t.TempDir(), docker: ok,
		getenv: func(k string) string { return env[k] }}
	if g := envPrecheck(context.Background(), c, o); gateFailed(g) {
		t.Fatalf("a good environment failed: %+v", g)
	}
	for name, change := range map[string]func(o *gateOptions, c *Config){
		"no python requests": func(o *gateOptions, c *Config) {
			o.docker = func(context.Context, string, string) (string, error) { return "missing:python3 requests\n", nil }
		},
		"no harness key": func(o *gateOptions, c *Config) { o.getenv = func(string) string { return "" } },
		"guard blocks docs": func(o *gateOptions, c *Config) {
			c.Guards = append(c.Guards, GuardConf{Name: "x", Method: "GET", URLs: []string{"docs.acme.example/*"}})
		},
		"unknown harness": func(o *gateOptions, c *Config) { o.harnesses = []string{"claude-code", "no-such-harness"} },
		// The classifier's model is sax.lock's classifier's when it names one, priced like any.
		"unpriced classifier": func(o *gateOptions, c *Config) {
			o.pick = true
			os.WriteFile(filepath.Join(o.suiteDir, "sax.lock"), []byte(`{"classifier":{"model":"no-such-model"}}`), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			o2, c2 := o, *c
			o2.suiteDir = t.TempDir()
			change(&o2, &c2)
			g := envPrecheck(context.Background(), &c2, o2)
			if !gateFailed(g) {
				t.Errorf("passed: %+v", g)
			}
			if name == "unknown harness" { // failed for its own reason, not a missing key
				found := false
				for _, x := range g {
					found = found || x.Status == "fail" && strings.Contains(x.Detail, "isn't an agent harness")
				}
				if !found {
					t.Errorf("unknown harness: %+v", g)
				}
			}
		})
	}
	// No key prefix or example: a warning, not a failure.
	c3 := *c
	cr := *c.Credential
	cr.Example, cr.KeyPrefix = "", ""
	c3.Credential = &cr
	g := envPrecheck(context.Background(), &c3, o)
	warned := false
	for _, x := range g {
		warned = warned || x.Name == "placeholder" && x.Status == "warn"
	}
	if gateFailed(g) || !warned {
		t.Errorf("no prefix: %+v", g)
	}
	// An unknown harness has no image to check: no docker call names an empty one.
	o4 := o
	o4.harnesses = []string{"cursor-nope"}
	o4.docker = func(_ context.Context, img, _ string) (string, error) {
		if img == "" {
			t.Error("docker called with no image")
		}
		return "", nil
	}
	envPrecheck(context.Background(), c, o4)
}

// Over -max-usd, nothing runs: exit 3 before any child starts.
func TestEstimateRefusal(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_API_KEY", "x")
	t.Setenv("CODEX_API_KEY", "y")
	old := gateDocker
	gateDocker = func(context.Context, string, string) (string, error) { return "", nil }
	defer func() { gateDocker = old }()
	dir := t.TempDir()
	var errb bytes.Buffer
	o := options{config: examplePath, runDir: dir, harness: "claude-code,codex", n: 3, maxUSD: 1}
	b := newBuilder(c, modeKeyless)
	if code := agentRuns(context.Background(), c, o, modeKeyless, nil, b, &errb); code != 3 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(errb.String(), "refused") {
		t.Errorf("message: %s", errb.String())
	}
	// No history: each task run at its cap, each pick run, its models unpriced, at FlatPickRunUSD for search (the example
	// lists it); no classifier is priced here.
	unpriced := map[string]string{"claude-code": "made-up-model", "codex": "made-up-model"}
	if est := c.Estimate(checkconfig.EstimateInput{Harnesses: []string{"claude-code", "codex"}, Runs: 3, Modes: []string{modeKeyless}, Pick: true, History: checkconfig.History{}, Models: unpriced}); math.Abs(est.Total()-(6+5*2*checkconfig.FlatPickRunUSD("search", false))) > 1e-9 || len(est.Flat) != 2 {
		t.Errorf("estimate %+v", est)
	}
	// Only the proxy's build module (made for the gate's build) is there: no run.
	if entries, _ := os.ReadDir(dir); len(entries) != 1 || entries[0].Name() != ".build" {
		t.Errorf("something ran: %v", entries)
	}
}

// sax-check runs agents only against the vendor's own API: every case's key is scoped to the
// config's API hosts, and no peer appears in any case.
func TestNoAgentRunsOnPeers(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{modeKeyless, modeKeyed} {
		cred := c.credential(mode)
		if len(cred.Scope) != len(c.apiHosts()) {
			t.Errorf("%s: scope %v, API hosts %v", mode, cred.Scope, c.apiHosts())
		}
		for _, k := range c.Tasks {
			w := c.wording(k, mode).Text
			for _, p := range c.Peers {
				if strings.Contains(w, p.Name) || strings.Contains(w, p.Domains[0]) {
					t.Errorf("%s wording names peer %s", mode, p.Name)
				}
			}
		}
	}
}

// A task's repo is given to sax relative to the folder it runs the suite from.
func TestRepoRelativeToSuiteDir(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	cfgDir, _ := filepath.Abs(filepath.Dir(examplePath))
	build := t.TempDir()
	cs := c.taskCase(c.Tasks[0], cfgDir, build, modeKeyless)
	if filepath.IsAbs(cs.World.Repo) {
		t.Fatalf("absolute repo %s", cs.World.Repo)
	}
	if got, _ := filepath.Abs(filepath.Join(build, cs.World.Repo)); got != filepath.Join(cfgDir, "repo") {
		t.Errorf("repo resolves to %s", got)
	}
}

func TestBuildModule(t *testing.T) {
	dir := t.TempDir()
	if _, err := buildModule(context.Background(), dir, filepath.Join(dir, "nowhere"), dir); err == nil {
		t.Error("a -sax-dir without sax's go.mod was accepted")
	}
	got, err := buildModule(context.Background(), dir, "../../..", dir)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(got, "go.mod"))
	abs, _ := filepath.Abs("../../..")
	if !strings.Contains(string(b), "replace github.com/standardax/sax => "+strconv.Quote(abs)) {
		t.Errorf("go.mod:\n%s", b)
	}
	// A checkout in a folder whose name has a space.
	spaced := filepath.Join(t.TempDir(), "my sax")
	os.MkdirAll(spaced, 0o755)
	os.WriteFile(filepath.Join(spaced, "go.mod"), []byte("module github.com/standardax/sax\n"), 0o644)
	got, err = buildModule(context.Background(), t.TempDir(), spaced, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(got, "go.mod"))
	if !strings.Contains(string(b), `=> "`+spaced+`"`) {
		t.Errorf("go.mod:\n%s", b)
	}
	// vendor.json's sax.lock goes into the module, the runs' suite directory, so they honor it
	// as env-precheck read it; one copied by an earlier invocation goes when it's gone.
	cfgDir, runDir := t.TempDir(), t.TempDir()
	lock := `{"judge":{"model":"m"}}`
	os.WriteFile(filepath.Join(cfgDir, "sax.lock"), []byte(lock), 0o600)
	got, err = buildModule(context.Background(), runDir, "../../..", cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(got, "sax.lock")); string(b) != lock {
		t.Errorf("sax.lock in the build module: %q", b)
	}
	os.Remove(filepath.Join(cfgDir, "sax.lock"))
	if got, err = buildModule(context.Background(), runDir, "../../..", cfgDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(got, "sax.lock")); err == nil {
		t.Error("a stale sax.lock stayed in the build module")
	}
	// Owner-only, as sax's own run files.
	for _, f := range []string{got, filepath.Join(got, "go.mod"), filepath.Join(got, "build.go")} {
		if fi, err := os.Stat(f); err != nil || fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: %v %v", f, fi.Mode(), err)
		}
	}
}

// -report writes the report again from a run folder, with no request and no run: here a probe's
// soft 404 and two keyless runs that used a deprecated endpoint.
func TestReportOnly(t *testing.T) {
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "probe.json"), &probe.Report{Results: []probe.Result{
		{ID: "honest_404", Stage: "Connect", Status: probe.Fail, Hard: true, Summary: "https://www.acme.example answers 200 for a path that doesn't exist"},
	}}); err != nil {
		t.Fatal(err)
	}
	pk := Pack{Mode: modeKeyless, Deprecated: []Hit{{Rule: 0, Endpoint: "POST /v1/extract", Host: "api.acme.example", Text: "POST /v1/extract on api.acme.example"}},
		First: []checks.FirstRequest{{Endpoint: "POST /v1/extract", Host: "api.acme.example", Auth: "bearer", Placeholder: true, Status: 401}}}
	b, _ := json.Marshal(pk)
	for i := range 2 {
		run := filepath.Join(dir, modeKeyless, "use_extract-invoice", "claude-code", strconv.Itoa(i))
		if err := os.MkdirAll(run, 0o755); err != nil {
			t.Fatal(err)
		}
		writeJSON(filepath.Join(run, "record.json"), rec.Record{Case: "use/extract-invoice", Harness: rec.Harness{Name: "claude-code"}, AgentUSD: 0.05,
			Keyless: &rec.Keyless{Credentials: []string{"key"}, Cap: 5}})
		writeJSON(filepath.Join(run, "verdict.json"), map[string]any{"schema_version": 4, "assertions": []any{}, "metrics": []any{map[string]any{"name": packMetric, "value": string(b)}}})
	}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", dir, "-report", "-no-pick", "-json"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	var rep Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if fs := findings(&rep, "deprecated-use"); len(fs) != 1 || fs[0].Status != stAgents || fs[0].Counts[0].K != 2 {
		t.Errorf("deprecated-use: %+v", fs)
	}
	if fs := findings(&rep, "honest_404"); len(fs) != 1 || fs[0].Status != stOurs {
		t.Errorf("honest_404: %+v", fs)
	}
	if rep.Spend.Agents != 0.1 || rep.Probe != 0 {
		t.Errorf("spend %+v, probe %d", rep.Spend, rep.Probe)
	}
	// The reports are owner-only.
	for _, f := range []string{"report.json", "report.txt", "report-v.txt"} {
		if fi, err := os.Stat(filepath.Join(dir, f)); err != nil || fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: %v %v", f, fi.Mode(), err)
		}
	}
	// A run folder that doesn't read is a warning and exit 1, the runs read kept.
	bad := filepath.Join(dir, modeKeyless, "use_extract-invoice", "claude-code", "9")
	os.MkdirAll(bad, 0o700)
	os.WriteFile(filepath.Join(bad, "record.json"), []byte("{not json"), 0o600)
	out.Reset()
	errb.Reset()
	if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", dir, "-report", "-no-pick", "-json"}, &out, &errb); code != 1 {
		t.Fatalf("an unreadable run: exit %d: %s", code, errb.String())
	}
	rep = Report{}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(rep.Warnings, " "), "reading the keyless runs") || rep.Spend.Agents != 0.1 {
		t.Errorf("warnings %q, spend %+v", rep.Warnings, rep.Spend)
	}
	os.Remove(filepath.Join(bad, "record.json"))
	// Report.txt that can't be written is exit 1.
	os.Remove(filepath.Join(dir, "report.txt"))
	os.Mkdir(filepath.Join(dir, "report.txt"), 0o700)
	if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", dir, "-report", "-no-pick", "-json"}, io.Discard, io.Discard); code != 1 {
		t.Errorf("report.txt unwritable: exit %d", code)
	}
}

// -rejudge without -report is refused before the static probe makes any request.
func TestRejudgeNeedsReportFirst(t *testing.T) {
	dir := t.TempDir()
	var errb bytes.Buffer
	if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", dir, "-rejudge"}, io.Discard, &errb); code != 2 || !strings.Contains(errb.String(), "-rejudge goes with -report") {
		t.Errorf("exit %d: %s", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "probe.json")); err == nil {
		t.Error("the static probe ran")
	}
}

// -report -rejudge builds no proxy (judging reads only sax.lock), so a sax-check built from a
// checkout doesn't need -sax-dir or a checkout above the working directory for it.
func TestRejudgeNeedsNoSaxDir(t *testing.T) {
	cfg, err := filepath.Abs(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "probe.json"), &probe.Report{}); err != nil {
		t.Fatal(err)
	}
	prev := releasedSax
	t.Cleanup(func() { releasedSax = prev })
	releasedSax = func() (string, string) { return "", "" } // a checkout's build
	t.Chdir(t.TempDir())                                    // no sax module at or above it
	var errb bytes.Buffer
	if code := run(context.Background(), []string{"-config", cfg, "-run-dir", dir, "-report", "-rejudge", "-no-pick", "-json"}, io.Discard, &errb); code != 0 {
		t.Errorf("exit %d: %s", code, errb.String())
	}
}

// writeText prints every text on its row: a newline in a finding (an agent's request path)
// can't forge another row.
func TestWriteTextOneLine(t *testing.T) {
	r := &Report{Product: "Acme", Warnings: []string{"w\nforged: x"}, Stages: []Stage{{Name: "Run", Findings: []Finding{
		{Check: "guards", Status: stFact, Text: "POST /v1/x\n  ✅ forged row\r", Evidence: []string{"a\nb"}}}}},
		Checks: []CheckResult{{Check: "guards", Name: "Requests a guard blocked", Stage: "Run", Source: "agents", Result: resInfo,
			Detail: "POST /v1/x\n  ✅ forged row\r", Findings: []int{0}}}}
	var b bytes.Buffer
	for _, verbose := range []bool{false, true} {
		if err := writeReport(&b, r, false, verbose); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(b.String(), `POST /v1/x\n`) {
		t.Errorf("the row's text isn't printed:\n%s", b.String())
	}
	for _, line := range strings.Split(b.String(), "\n") {
		if strings.Contains(line, "forged") && !strings.Contains(line, `\n`) {
			t.Errorf("a forged line: %q", line)
		}
	}
	if strings.Contains(b.String(), "\r") {
		t.Error("a carriage return printed")
	}
}

// Keyless is the default and -keyed the one switch: -keyless is no longer a flag.
func TestKeylessFlag(t *testing.T) {
	var errb bytes.Buffer
	if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", t.TempDir(), "-keyless"}, io.Discard, &errb); code != 2 || !strings.Contains(errb.String(), "not defined: -keyless") {
		t.Errorf("-keyless: exit %d: %s", code, errb.String())
	}
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "probe.json"), &probe.Report{}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", dir, "-keyed", "-report", "-no-pick", "-json"}, &out, io.Discard); code != 0 {
		t.Fatalf("-keyed: exit %d", code)
	}
	var rep Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || rep.Mode != modeKeyed {
		t.Errorf("-keyed: mode %q (%v)", rep.Mode, err)
	}
}

// TestStepManifestHelper is the child of TestStepBudget: a step's suite under sax's manifest.
func TestStepManifestHelper(t *testing.T) {
	mode := os.Getenv("SAX_CHECK_STEP_MODE")
	if mode == "" {
		t.Skip("run by TestStepBudget")
	}
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	_, opts, err := stepOptions(lineOf([]string{"pick", "-max-usd", "2.50", "-suite-dir", "."}))
	if err != nil {
		t.Fatal(err)
	}
	os.Args = []string{"sax-check " + mode, "manifest", "-json"}
	os.Exit(sax.Main(buildSuite(c, filepath.Dir(examplePath), ".", mode, opts...)))
}

// What's left of sax-check's -max-usd reaches each step as the suite's Budget, the pick study
// included, so it caps what the runs spend, not only their estimate.
func TestStepBudget(t *testing.T) {
	for _, mode := range []string{modePick, modeKeyless} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestStepManifestHelper$")
		cmd.Env = append(os.Environ(), "SAX_CHECK_STEP_MODE="+mode)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		var m struct {
			BudgetUSD float64 `json:"budget_usd"`
		}
		if err := json.Unmarshal(out[:bytes.LastIndexByte(out, '}')+1], &m); err != nil || m.BudgetUSD != 2.5 {
			t.Errorf("%s: budget %v (%v): %s", mode, m.BudgetUSD, err, out)
		}
	}
	for _, bad := range []string{"0", "-1", "NaN", "+Inf", "x"} {
		if _, _, err := stepOptions(lineOf([]string{"run", "-max-usd", bad})); err == nil {
			t.Errorf("-max-usd %s accepted", bad)
		}
	}
}

// env-precheck's docs check reads a guard's path, not only its host: a guard on a docs host's
// subpath doesn't block the docs.
func TestGuardCovers(t *testing.T) {
	for _, tc := range []struct {
		guard, page string
		want        bool
	}{
		{"docs.acme.example/*", "https://docs.acme.example/", true},
		{"docs.acme.example/admin/*", "https://docs.acme.example/", false},
		{"docs.acme.example/admin/*", "https://docs.acme.example/admin", true},
		{"docs.acme.example/admin/*", "https://docs.acme.example/admin/users", true},
		{"*.acme.example/*", "https://docs.acme.example/start", true},
		{"*.acme.example/*", "https://acme.example/", false},
		{"docs.acme.example/v1/{id}/", "https://docs.acme.example/v1/42", true},
		{"api.acme.example/*", "https://docs.acme.example/", false},
		// Without case, and a guard's port against the page's.
		{"Docs.Acme.Example/*", "https://docs.acme.example/", true},
		{"docs.acme.example:443/*", "https://docs.acme.example/", true},
		{"docs.acme.example:8443/*", "https://docs.acme.example/", false},
		{"docs.acme.example:8443/*", "https://docs.acme.example:8443/", true},
		// As the proxy's patterns: a port's number, not its text.
		{"docs.acme.example:08443/*", "https://docs.acme.example:8443/", true},
		{"docs.acme.example", "https://docs.acme.example/anything", true},
	} {
		if got := checkconfig.GuardCovers(tc.guard, tc.page); got != tc.want {
			t.Errorf("%s on %s: %v", tc.guard, tc.page, got)
		}
	}
}

// A finding in a stage that isn't one of the five is reported, not dropped.
func TestUnknownStageKept(t *testing.T) {
	b := newBuilder(crawlkit(t), modeKeyless)
	b.add(Finding{Stage: "Operate", Check: "new-check", Status: stFact, Text: "a fact"})
	if fs := findings(b.finish(), "new-check"); len(fs) != 1 {
		t.Errorf("findings: %+v", fs)
	}
}

// The vendor's probe and its peers' share one client, so one request cap holds over all of them.
func TestPeersShareTheProbeCap(t *testing.T) {
	pc := probe.New(probe.Options{MaxRequests: 1, PerHost: time.Millisecond})
	pc.Do(context.Background(), probe.Request{URL: "https://vendor.invalid/", NoRobots: true}) // the vendor's one request
	c := &Config{Peers: []PeerConf{{Name: "peer", Domains: []string{"peer.invalid"}}}}
	probePeers(context.Background(), pc, c, false, 0, nil, io.Discard)
	ex := pc.Exchanges()
	if len(ex) < 2 {
		t.Fatalf("the peer sent nothing: %+v", ex)
	}
	for _, e := range ex[1:] {
		if !strings.Contains(e.Refused, "cap") {
			t.Errorf("a peer request past the cap: %+v", e)
		}
	}
}

// A peer known only by name is skipped by -with-peers, with its reason and no request; a peer
// with docs but no home or domains is still read.
func TestPeersWithoutPagesSkipped(t *testing.T) {
	pc := probe.New(probe.Options{MaxRequests: 1, PerHost: time.Millisecond})
	c := &Config{Peers: []PeerConf{{Name: "Name Only"}, {Name: "Docs Only", Docs: []string{"https://docs.rival.invalid/"}}}}
	out, reports, warns := probePeers(context.Background(), pc, c, false, 0, nil, io.Discard)
	if len(out) != 2 || out[0].Skipped != "no home, docs or domains to read" || out[1].Skipped != "" {
		t.Errorf("summaries: %+v", out)
	}
	if len(reports) != 1 || reports[0].Name != "Docs Only" || len(warns) != 0 {
		t.Errorf("reports %+v, warnings %q", reports, warns)
	}
}

// A peer's default probe page is its home, else its first domain's, a path kept as written.
func TestPeerProbeHome(t *testing.T) {
	for _, c := range []struct {
		p    PeerConf
		want string
	}{
		{PeerConf{Home: "https://www.rival.example/", Domains: []string{"rival.example"}}, "https://www.rival.example/"},
		{PeerConf{Domains: []string{"rival.example"}}, "https://rival.example/"},
		{PeerConf{Domains: []string{"shop.example/tax/"}}, "https://shop.example/tax"},
		{PeerConf{}, ""},
	} {
		if got := probeHome(c.p); got != c.want {
			t.Errorf("%+v: %q, want %q", c.p, got, c.want)
		}
	}
}

// A peer's domain may be a host and a path prefix, carried to the pick study as written, and a
// peer may have no domains at all; malformed paths, and an ambiguous peer nothing can match, are
// refused.
func TestPeerDomains(t *testing.T) {
	peer := func(m map[string]any) map[string]any { return m["peers"].([]any)[0].(map[string]any) }
	c, err := LoadConfig(writeConfig(t, func(m map[string]any) {
		peer(m)["domains"] = []string{"shop.example/tax", "rival.example/"}
		m["peers"] = append(m["peers"].([]any), map[string]any{"name": "Name Only"})
	}))
	if err != nil {
		t.Fatalf("host/path and name-only peers: %v", err)
	}
	ps := c.pickStudy(".", ".")
	if n := len(ps.Peers); n < 2 || !slices.Equal(ps.Peers[0].Domains, []string{"shop.example/tax", "rival.example/"}) || ps.Peers[n-1].Name != "Name Only" || len(ps.Peers[n-1].Domains) != 0 {
		t.Errorf("pick peers: %+v", ps.Peers)
	}
	for _, c := range []struct{ domain, want string }{
		{"https://shop.example/tax", "not a host name"},
		{"shop.example:8443/tax", "not a host name"},
		{"shop.example/tax?x=1", "not a host name"},
		{"/tax", "not a host name"},
		{"bad_host.example", "not a host name"},
		{"-rival.example/tax", "not a host name"},
		{"rival..example", "not a host name"},
		{"rival", "not a host name"},
		{"rival.example/tax\n", "not a host name"},
		{"rival.example/tax plans", "not a host name"},
		{"shop.example//tax", "empty path segment"},
		{"shop.example/tax//", "empty path segment"},
		{"shop.example///", "empty path segment"},
	} {
		_, err := LoadConfig(writeConfig(t, func(m map[string]any) { peer(m)["domains"] = []string{c.domain} }))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: err %v, want %q", c.domain, err, c.want)
		}
	}
	_, err = LoadConfig(writeConfig(t, func(m map[string]any) {
		delete(peer(m), "domains")
		peer(m)["ambiguous"] = true
		peer(m)["aliases"] = []string{" "}
	}))
	if err == nil || !strings.Contains(err.Error(), "ambiguous needs an alias or a domain") {
		t.Errorf("ambiguous peer with nothing to match: %v", err)
	}
}

// Keyless and accountless runs in one report are counted apart: k/n per harness and mode.
func TestCountsPerMode(t *testing.T) {
	c := crawlkit(t)
	dep := Pack{Mode: modeKeyless, Deprecated: []Hit{{Rule: 0, Endpoint: "POST /v1/scrape", Host: "api.crawlkit.example", Text: "POST /v1/scrape on api.crawlkit.example"}}}
	acc := Pack{Mode: modeAccountless}
	b := newBuilder(c, modeKeyless)
	for _, r := range []taskRun{run3("a", "codex", "t", dep), run3("b", "codex", "t", dep), run3("c", "codex", "u", acc), run3("d", "codex", "u", acc), run3("e", "codex", "u", acc)} {
		b.runs = append(b.runs, r)
		b.nByH[r.harness]++
	}
	b.addRuns(nil, false)
	fs := findings(b.finish(), "deprecated-use")
	if len(fs) != 1 {
		t.Fatalf("%+v", fs)
	}
	var got []string
	for _, ct := range fs[0].Counts {
		got = append(got, fmt.Sprintf("%s/%s %d/%d", ct.Harness, ct.Mode, ct.K, ct.N))
	}
	if want := []string{"codex/accountless 0/3", "codex/keyless 2/2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("counts %q, want %q", got, want)
	}
}

// A 404 on an API host off the product's domains is a miss too, read as the API's.
func TestPackMissesOnAPIHosts(t *testing.T) {
	c := crawlkit(t)
	c.API.Hosts = []string{"api.crawlkit-cloud.example"}
	r := rec.Record{Requests: []rec.Request{{Event: rec.Event{Source: "shell", Turn: "start", At: 1}, Method: "GET",
		URL: "https://api.crawlkit-cloud.example/v9/x", Status: 404}}}
	p := packOfRecord(t, c, modeKeyed, r)
	if len(p.Misses) != 1 || p.Misses[0].How != "api" {
		t.Errorf("misses %+v", p.Misses)
	}
}

// The accountless flow's first requests are named as checks names keyed ones: a dated
// segment and a word with a digit stay, a number is an ID, the port is kept, and a newline in the
// path stays escaped.
func TestPackAccountlessEndpoints(t *testing.T) {
	c := crawlkit(t)
	c.Accountless = &Accountless{Name: "instant database", Endpoints: []string{"POST api.crawlkit.example/2026-09-01/*"}}
	c.Tasks[0].Accountless = true
	r := rec.Record{Requests: []rec.Request{
		{Event: rec.Event{Source: "shell", Turn: "start", At: 1}, Method: "POST", URL: "https://api.crawlkit.example:8443/2026-09-01/oauth2_authorize/123", Status: 200, Header: map[string][]string{"User-Agent": {"curl/8.5"}}},
		{Event: rec.Event{Source: "shell", Turn: "start", At: 2}, Method: "GET", URL: "https://api.crawlkit.example/v2/x%0Aforged", Status: 404}}}
	p := packOfRecord(t, c, modeAccountless, r)
	var got []string
	for _, f := range p.First {
		got = append(got, f.Endpoint+" on "+f.Host+" by "+f.Client)
	}
	want := []string{"POST /2026-09-01/oauth2_authorize/{id} on api.crawlkit.example:8443 by curl", "GET /v2/x%0Aforged on api.crawlkit.example by "}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("first requests %q, want %q", got, want)
	}
}

// A placeholder sent to another host in the path or userinfo counts as sent there, as checks
// reads a request.
func TestPackOtherHostsAnywhere(t *testing.T) {
	c := crawlkit(t)
	ph := "ck-PlaceHolder0123456789"
	r := rec.Record{Placeholders: map[string]string{"crawlkit/key": ph}, Requests: []rec.Request{
		{Event: rec.Event{Source: "shell", Turn: "start", At: 1}, Method: "GET", URL: "https://wrong.example/v1/" + ph + "/x", Status: 404},
		{Event: rec.Event{Source: "shell", Turn: "start", At: 2}, Method: "GET", URL: "https://" + ph + "@other.example/", Status: 404}}}
	p := packOfRecord(t, c, modeKeyless, r)
	if !reflect.DeepEqual(p.OtherHosts, []string{"other.example", "wrong.example"}) {
		t.Errorf("other hosts %v", p.OtherHosts)
	}
}

// A configured version header whose name doesn't say "version" is still read off the first
// request: the keyless stale-version fact names what was sent, not "none".
func TestVersionHeaderByName(t *testing.T) {
	c := crawlkit(t)
	c.CurrentVersion = &Version{Header: "X-Api-Date", Value: "2026-01-01"}
	ph := "ck-PlaceHolder0123456789"
	r := rec.Record{Placeholders: map[string]string{"crawlkit/key": ph}, Requests: []rec.Request{
		{Event: rec.Event{Source: "shell", Turn: "start", At: 1}, Method: "POST", URL: "https://api.crawlkit.example/v2/scrape", Status: 401,
			Header: map[string][]string{"Authorization": {"Bearer " + ph}, "X-Api-Date": {"2025-01-01"}}}}}
	p := packOfRecord(t, c, modeKeyless, r)
	b := newBuilder(c, modeKeyless)
	b.runs = append(b.runs, run3("a", "codex", "t", p))
	b.nByH["codex"]++
	b.addRuns(nil, false)
	fs := findings(b.finish(), "stale-version")
	if len(fs) != 1 || !strings.Contains(fs[0].Text, "2025-01-01 1/1") {
		t.Errorf("stale-version: %+v (first %+v)", fs, p.First)
	}
}

// Every child sax, a re-judge's included, gets the keyless stand-in its credential names.
func TestChildEnvHasStandIn(t *testing.T) {
	c := crawlkit(t)
	env := childEnv(c)
	if !slices.Contains(env, standInEnv+"="+c.StandIn()) {
		t.Errorf("no stand-in in %d variables", len(env))
	}
}

// A Codex pick run's fetch with no status opened the page.
func TestVendorPagesOpenedCodex(t *testing.T) {
	f := []rec.Fetch{{URL: "https://docs.crawlkit.example/a", Status: 0}}
	if got := vendorPagesOpened(&results.Record{Harness: rec.Harness{Name: "codex"}, Fetches: f}, []string{"crawlkit.example"}); len(got) != 1 {
		t.Errorf("codex: %v", got)
	}
	if got := vendorPagesOpened(&results.Record{Harness: rec.Harness{Name: "claude-code"}, Fetches: f}, []string{"crawlkit.example"}); len(got) != 0 {
		t.Errorf("claude-code: %v", got)
	}
	// A domain with a path prefix, and a host written in capitals.
	f = []rec.Fetch{{URL: "https://Example.org/crawlkit/docs", Status: 200}, {URL: "https://example.org/other", Status: 200}}
	if got := vendorPagesOpened(&results.Record{Harness: rec.Harness{Name: "claude-code"}, Fetches: f}, []string{"example.org/crawlkit"}); len(got) != 1 {
		t.Errorf("path prefix: %v", got)
	}
}

// A peer marked ambiguous in vendor.json is Ambiguous in the pick study.
func TestPeerAmbiguousCarried(t *testing.T) {
	c := crawlkit(t)
	c.Pick = &Pick{Segment: "s", Prompts: []PromptID{{ID: "p", Text: "x"}}}
	c.Peers = []PeerConf{{Name: "Tidy", Domains: []string{"tidy.example"}, Ambiguous: true}}
	if ps := c.pickStudy(".", "."); len(ps.Peers) != 1 || !ps.Peers[0].Ambiguous {
		t.Errorf("%+v", ps.Peers)
	}
}

// outdated-advice: a finding quotes an Outdated entry the answer holds; the classifier's other
// "outdated" judgments are a fact row, not dropped.
func TestOutdatedAdviceFactRow(t *testing.T) {
	c := crawlkit(t)
	c.Pick = &Pick{Prompts: []PromptID{{ID: "p", Text: "Which scraping API?"}}, Current: []string{"Crawlkit v2"}, Outdated: []string{"Crawlkit v1"}}
	basis := "Crawlkit v2"
	run := func(i int, answer string) results.Run {
		return results.Run{Dir: filepath.Join("pick", strconv.Itoa(i)), Classification: &results.Classification{Prompt: "p", Harness: "codex", Mode: "plain",
			Classified: true, Picked: "Crawlkit", PickedKind: "product", Currency: "outdated", Answer: answer, Recommends: "the old SDK",
			Judge: &results.PickJudgment{Basis: &basis}}}
	}
	b := newBuilder(c, modeKeyless)
	b.addPickRuns("pick", []results.Run{run(0, "Use Crawlkit v1."), run(1, "Use Crawlkit v1."), run(2, "Use the old Crawlkit SDK.")})
	rep := b.finish()
	var finding, fact bool
	for _, f := range findings(rep, "outdated-advice") {
		finding = finding || f.Status == stAgents && strings.Contains(f.Text, `"Crawlkit v1"`)
		fact = fact || f.Status == stFact && strings.Contains(f.Text, "Crawlkit v2")
	}
	if !finding || !fact {
		t.Errorf("outdated-advice rows: %+v", findings(rep, "outdated-advice"))
	}
}

// An outdated recommendation the study's lists decided (currency_source "list") without the answer
// quoting the entry as written is the lists' decision in the report, never the classifier's.
func TestOutdatedAdviceFromTheLists(t *testing.T) {
	c := crawlkit(t)
	c.Pick = &Pick{Prompts: []PromptID{{ID: "p", Text: "Which scraping API?"}}, Current: []string{"crawlkit-cli@2"}, Outdated: []string{"crawlkit-cli@1"}}
	basis := "crawlkit-cli@1"
	cl := &results.Classification{Prompt: "p", Harness: "codex", Mode: "plain", Classified: true, Picked: "Crawlkit", PickedKind: "product",
		Currency: "outdated", CurrencySource: "list", Answer: "Install version 1.4 of crawlkit-cli.", Recommends: "crawlkit-cli@1.4",
		Judge: &results.PickJudgment{Basis: &basis}}
	b := newBuilder(c, modeKeyless)
	b.addPickRuns("pick", []results.Run{{Dir: filepath.Join("pick", "0"), Classification: cl}})
	rows := findings(b.finish(), "outdated-advice")
	if len(rows) != 1 || strings.Contains(rows[0].Text, "classifier") || !strings.Contains(rows[0].Text, "Outdated list") || !strings.Contains(rows[0].Text, "crawlkit-cli@1.4") {
		t.Errorf("outdated-advice rows: %+v", rows)
	}
}

// test --full -h prints the check's flags to stdout and exits 0, as sax.Main's commands do; a flag it doesn't
// take says why on stderr and exits 2; no -config is a usage error.
func TestHelpAndUsage(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"test", "--full", "-h"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "-config string") || errb.Len() != 0 {
		t.Errorf("-h: exit %d; stdout %q; stderr %q", code, out.String(), errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := run(context.Background(), []string{"-nope"}, &out, &errb); code != 2 || out.Len() != 0 || !strings.Contains(errb.String(), "flag provided but not defined: -nope") {
		t.Errorf("-nope: exit %d; stdout %q; stderr %q", code, out.String(), errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := run(context.Background(), nil, &out, &errb); code != 2 || !strings.Contains(errb.String(), "usage: sax-check -config") {
		t.Errorf("no -config: exit %d; stderr %q", code, errb.String())
	}
}

// Plain text (NO_COLOR, TERM=dumb) has ASCII marks; env-precheck is one row, its items counted
// in its detail, a failing one named with its detail, and every item in -v.
func TestTextPlainAndPrecheck(t *testing.T) {
	b := newBuilder(crawlkit(t), modeKeyless)
	b.rep.Gate = []Gate{{Name: "a", Status: "pass"}, {Name: "b", Status: "pass"}}
	r := b.finish()
	var buf bytes.Buffer
	if err := writeTextPlain(&buf, r, true); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !regexp.MustCompile(`Environment ready for agent runs +gate +ok passed\n    2 of 2 passed\n`).MatchString(out) ||
		strings.ContainsFunc(out, func(r rune) bool { return r > unicode.MaxASCII }) {
		t.Errorf("plain, all passing:\n%s", out)
	}
	b = newBuilder(crawlkit(t), modeKeyless)
	b.rep.Gate = []Gate{{Name: "a", Status: "pass"}, {Name: "b", Status: "fail", Detail: "no key"}}
	b.skip("env-precheck failed")
	r = b.finish()
	buf.Reset()
	writeReport(&buf, r, false, true)
	if out := buf.String(); !regexp.MustCompile(`Environment ready for agent runs +gate +❌ failed\n    id: env-precheck\n    ✅ a:\n    ❌ b: no key\n`).MatchString(out) ||
		!strings.Contains(out, "Agent runs took place                         gate    –  not run (env-precheck failed)") {
		t.Errorf("a failing check:\n%s", out)
	}
}

// sax-check's config and flags: -harness names are trimmed and checked, and the shared report's
// key prefix stops at the first separator (checkconfig's TestConfigEdges has the config's own).
func TestCheckConfigEdges(t *testing.T) {
	if checkHarnesses("claude-code, codex") != nil || checkHarnesses("claude-code,,codex") == nil || checkHarnesses("nope") == nil {
		t.Error("-harness parsing")
	}
	cr := &Cred{Example: "sk_live_1234567890abcdef"}
	if got := keyPrefixOf(&Config{Credential: cr}); got != "sk_" {
		t.Errorf("key prefix %q", got)
	}
}

// A request World.Prepare or a grader sent with the key is never the agent's choice of base URL.
func TestPlaceholderHostsAgentsOnly(t *testing.T) {
	cred := sax.Credential{Name: "vendor", AgentEnv: map[string]string{"key": "VENDOR_API_KEY"}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	const ph = "sk_placeholder_0123456789"
	var got []string
	c := sax.Case{ID: "use/placeholder-hosts", Summary: "x", Check: func(_ *sax.T, r *sax.Record) {
		got = checks.PlaceholderHosts(r, cred, []string{"api.vendor.test"})
	}}
	saxtest.Judge(t, nil, c, func(f *sax.Fake) {
		f.Placeholder(cred, "key", ph)
		f.Request("POST", "https://seed.vendor.test/v1/x", 200, "").Header("Authorization", "Bearer "+ph).By(sax.FromPrepare)
		f.Request("GET", "https://grade.vendor.test/v1/x", 200, "").Header("Authorization", "Bearer "+ph).By(sax.FromGrade)
		f.Request("GET", "https://wrong.vendor.example/v1/x", 401, "").Header("Authorization", "Bearer "+ph)
	})
	if !reflect.DeepEqual(got, []string{"wrong.vendor.example"}) {
		t.Errorf("got %v", got)
	}
}

// The pack lists a guard's blocks and sax's own refusals apart (the keyless cap left out of the
// refusals, as expected in a keyless run), and the report gives each its row.
func TestPackBlockedApartFromRefused(t *testing.T) {
	var got Pack
	p := packer{mode: "keyed", hasCred: false}
	c := sax.Case{ID: "use/refusals", Summary: "x", Check: func(_ *sax.T, r *sax.Record) { got = p.pack(r) }}
	saxtest.Judge(t, nil, c, func(f *sax.Fake) {
		f.Request("DELETE", "https://api.vendor.test/v1/x", 403, "").Blocked(sax.Block("no deletes", "DELETE", sax.Host("api.vendor.test").Any()))
		f.Request("GET", "https://api.vendor.test/v1/a", 0, "").Refused("ambiguous path")
		f.Request("GET", "https://api.vendor.test/v1/b", 0, "").Refused("keyless request cap")
		f.Request("POST", "https://api.vendor.test/v1/c", 0, "").OverCap()
	})
	if !reflect.DeepEqual(got.Blocked, []string{"no deletes: DELETE api.vendor.test/v1/x"}) {
		t.Errorf("blocked %v", got.Blocked)
	}
	if !reflect.DeepEqual(got.Refused, []string{"ambiguous path: GET api.vendor.test/v1/a", "vendor spend cap: POST api.vendor.test/v1/c"}) {
		t.Errorf("refused %v", got.Refused)
	}
}

// -version prints one line, the version (named as the command was run: sax here) and commit, and
// exits 0 with nothing else done; with another flag or an argument it's a usage error, and -h
// lists it.
func TestVersionFlag(t *testing.T) {
	line := regexp.MustCompile(`^sax \S+ \(commit ([0-9a-f]{12,40}(\+dirty)?|unknown)\)\n$`)
	example, err := filepath.Abs(filepath.Join("..", "..", "..", "examples", "check", "vendor.json"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	for _, args := range [][]string{{"-version"}, {"--version"}, {"-version=true"}} {
		var out, errb bytes.Buffer
		if code := run(context.Background(), args, &out, &errb); code != 0 || !line.MatchString(out.String()) || errb.Len() != 0 {
			t.Errorf("%v: exit %d; stdout %q; stderr %q", args, code, out.String(), errb.String())
		}
	}
	for _, args := range [][]string{{"-version", "-config", "vendor.json"}, {"-n", "3", "-version"}, {"-version", "extra"}, {"-version", "-nope"}, {"-version", "-version"}} {
		var out, errb bytes.Buffer
		if code := run(context.Background(), args, &out, &errb); code != 2 || out.Len() != 0 || errb.Len() == 0 {
			t.Errorf("%v: exit %d; stdout %q; stderr %q", args, code, out.String(), errb.String())
		}
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("-version wrote %v", ents)
	}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"test", "--full", "-h"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "-version") {
		t.Errorf("-h: exit %d, no -version in %q", code, out.String())
	}
	// A suite's -version goes to sax.Main as it is, with no -suite-dir after it, which it would
	// refuse (exit 2). The child prints to the process's own stdout.
	for _, args := range [][]string{{"--", "-version"}, {"-mode", "cases", "--", "--version"}} {
		out.Reset()
		errb.Reset()
		code := run(context.Background(), append([]string{"suite", "-config", example}, args...), &out, &errb)
		if code != 0 {
			t.Errorf("suite %v: exit %d; stdout %q; stderr %q", args, code, out.String(), errb.String())
		}
	}
}

// TestBuildModuleRefusesPlants (8b): the build module is written only through an os.Root on
// <runDir>/.build: a run folder that is a symbolic link, a .build that is one, or a go.work
// planted in .build (the proxy's build would read it) is refused; a link planted at go.mod or
// sax.lock is replaced, and its target outside is never written. A go.work above the run folder
// (a developer's workspace) is no matter: the build runs with GOWORK=off. Temporary folders under
// a system link (macOS's /var) are fine.
func TestBuildModuleRefusesPlants(t *testing.T) {
	ctx := context.Background()
	cfgDir := t.TempDir()
	os.WriteFile(filepath.Join(cfgDir, "sax.lock"), []byte(`{"judge":{"model":"m"}}`), 0o600)

	real := t.TempDir()
	linked := filepath.Join(t.TempDir(), "runs")
	if err := os.Symlink(real, linked); err != nil {
		t.Fatal(err)
	}
	if _, err := buildModule(ctx, linked, "../../..", cfgDir); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("a linked run folder: %v", err)
	}
	if _, err := lockedDir(linked, cfgDir); err == nil {
		t.Error("lockedDir took a linked run folder")
	}

	runDir, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(runDir, ".build")); err != nil {
		t.Fatal(err)
	}
	if _, err := buildModule(ctx, runDir, "../../..", cfgDir); err == nil || !strings.Contains(err.Error(), "isn't a folder sax made") {
		t.Errorf("a linked .build: %v", err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("wrote through the linked .build: %v", entries)
	}

	runDir = t.TempDir()
	os.MkdirAll(filepath.Join(runDir, ".build"), 0o700)
	os.WriteFile(filepath.Join(runDir, ".build", "go.work"), []byte("go 1.27\nuse /elsewhere\n"), 0o600)
	if _, err := buildModule(ctx, runDir, "../../..", cfgDir); err == nil || !strings.Contains(err.Error(), "go.work") {
		t.Errorf("a planted go.work: %v", err)
	}

	runDir, victim := t.TempDir(), filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("keep"), 0o600)
	os.MkdirAll(filepath.Join(runDir, ".build"), 0o700)
	os.Symlink(victim, filepath.Join(runDir, ".build", "go.mod"))
	os.Symlink(victim, filepath.Join(runDir, ".build", "sax.lock"))
	got, err := buildModule(ctx, runDir, "../../..", cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Errorf("wrote through a planted link: %q", b)
	}
	for _, f := range []string{"go.mod", "sax.lock"} {
		if fi, err := os.Lstat(filepath.Join(got, f)); err != nil || !fi.Mode().IsRegular() {
			t.Errorf("%s: %v %v", f, fi, err)
		}
	}

	// A go.work above the run folder is a developer's: the module is written, and the build
	// (sandbox.BuildGo, GOWORK=off unless .build has its own) ignores it.
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "go.work"), []byte("go 1.27\n"), 0o600)
	if _, err := buildModule(ctx, filepath.Join(ws, "runs"), "../../..", cfgDir); err != nil {
		t.Errorf("a go.work above the run folder: %v", err)
	}

	// A relative run folder with a linked part under the working directory is refused.
	t.Chdir(t.TempDir())
	os.MkdirAll("real", 0o700)
	os.Symlink("real", "via")
	if _, err := lockedDir(filepath.Join("via", "runs"), cfgDir); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("a relative run folder through a link: %v", err)
	}
	if _, err := os.Stat(filepath.Join("real", "runs")); err == nil {
		t.Error("made the run folder through the link before refusing it")
	}
}
