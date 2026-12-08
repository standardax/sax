package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
)

// -standards takes all, none, or known standards' names each once; an empty, unknown or repeated
// name, or all and none beside others, is refused.
func TestStandardsFlag(t *testing.T) {
	for v, want := range map[string][]string{
		"all":              checkcatalog.Standards(),
		"none":             {},
		"agentready":       {"agentready"},
		" ietf,agentready": {"ietf", "agentready"},
	} {
		var f standardsFlag
		if err := f.Set(v); err != nil || !f.set || !slices.Equal(f.names, want) {
			t.Errorf("Set(%q) = %v, %v; want %v", v, f.names, err, want)
		}
	}
	for _, v := range []string{"", "agentready,", "w3c", "all,ietf", "ietf,none", "ietf,ietf"} {
		var f standardsFlag
		if err := f.Set(v); err == nil {
			t.Errorf("Set(%q) took %v", v, f.names)
		}
	}
	var stderr bytes.Buffer
	if code := run(context.Background(), []string{"-config", "vendor.json", "-standards", ""}, &bytes.Buffer{}, &stderr); code != 2 ||
		!strings.Contains(stderr.String(), "-standards") {
		t.Errorf("an empty -standards: exit %d, %s", code, stderr.String())
	}
}

// The flag wins over vendor.json's standards; [] in the file is none; with neither, all run.
// The file's names are checked like the flag's.
func TestStandardsSelected(t *testing.T) {
	c := crawlkit(t)
	if got := selectedStandards(standardsFlag{}, c); !slices.Equal(got, checkcatalog.Standards()) {
		t.Errorf("default: %v, want all", got)
	}
	none := []string{}
	c.Standards = &none
	if got := selectedStandards(standardsFlag{}, c); got == nil || len(got) != 0 {
		t.Errorf("standards: []: %v, want none", got)
	}
	if got := selectedStandards(standardsFlag{set: true, names: []string{"ietf"}}, c); !slices.Equal(got, []string{"ietf"}) {
		t.Errorf("the flag beside the file: %v", got)
	}
	if tg := c.target(selectedStandards(standardsFlag{set: true, names: []string{"ietf"}}, c)); !slices.Equal(tg.Standards, []string{"ietf"}) {
		t.Errorf("the probe's target: %v", tg.Standards)
	}
	for _, bad := range [][]string{{"all"}, {"none"}, {"agentready", "agentready"}, {"w3c"}} {
		c.Standards = &bad
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "standards:") {
			t.Errorf("standards: %v: %v", bad, err)
		}
	}
}

// stdProbe is pgProbe with three published-standards results: found, invalid and not checked.
func stdProbe() *probe.Report {
	p := pgProbe()
	p.Results = append(p.Results,
		probe.Result{ID: checkcatalog.Sitemap, Stage: "Find", Status: probe.Fact, Observed: probe.ObservedFound,
			Summary: "https://crawlkit.example/sitemap.xml: a urlset of 12 URLs", Evidence: []int{1}},
		probe.Result{ID: checkcatalog.JSONLD, Stage: "Find", Status: probe.Fact, Observed: probe.ObservedInvalid,
			Summary: "a JSON-LD block on https://crawlkit.example/ doesn't parse as JSON: unexpected end"},
		probe.Result{ID: checkcatalog.APICatalog, Stage: "Find", Status: probe.NotChecked,
			Summary: "https://crawlkit.example/.well-known/api-catalog not read (robots.txt disallows it)"},
	)
	return p
}

// The published-standards rows are info or not tested, never in the summary's count, folded into
// one line where only the invalid one shows; -v lists every row; AgentReady is credited in the
// footer only when its rows show.
func TestStandardsFold(t *testing.T) {
	b := newBuilder(crawlkit(t), "static")
	b.addProbe(stdProbe(), "probe.json")
	b.skip("-static-only")
	rep := b.finish()
	var std []CheckResult
	for _, c := range rep.Checks {
		if c.Standard {
			std = append(std, c)
		}
	}
	if len(std) != 3 || std[0].Check != checkcatalog.Sitemap || std[0].Result != resInfo || std[0].Observed != probe.ObservedFound ||
		std[2].Check != checkcatalog.JSONLD || std[2].Observed != probe.ObservedInvalid ||
		std[1].Check != checkcatalog.APICatalog || std[1].Result != resNotTested || std[1].Observed != "" {
		t.Fatalf("the published-standards rows: %+v", std)
	}
	if line := summaryLine(rep.Checks); !strings.HasPrefix(line, fmt.Sprintf("%d checks: ", len(own()))) {
		t.Errorf("the summary counts the published-standards rows: %s", line)
	}
	var text, verbose bytes.Buffer
	if err := writeReport(&text, rep, true, false); err != nil {
		t.Fatal(err)
	}
	if err := writeReport(&verbose, rep, true, true); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Also checked: published standards (3): 1 found, 1 invalid, 1 not tested; -v lists them",
		"JSON-LD on the home page and docs (AR-READ-08): invalid",
		"a JSON-LD block on https://crawlkit.example/ doesn't parse as JSON",
		agentReadyCredit,
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("the report lacks %q:\n%s", want, text.String())
		}
	}
	for _, folded := range []string{"Sitemap listed in robots.txt", "API catalog published"} {
		if strings.Contains(text.String(), folded) {
			t.Errorf("the default report shows %q, a row that isn't invalid", folded)
		}
		if !strings.Contains(verbose.String(), folded) {
			t.Errorf("-v doesn't list %q", folded)
		}
	}
	if !strings.Contains(verbose.String(), "API catalog published (RFC 9727) (RFC9727): not tested") || !strings.Contains(verbose.String(), "evidence: probe.json#1") {
		t.Errorf("-v's rows:\n%s", verbose.String())
	}
	raw, _ := json.Marshal(rep)
	if !strings.Contains(string(raw), `"standard":true,"observed":"invalid"`) {
		t.Errorf("report.json doesn't carry the explicit state: %s", raw)
	}

	// Without AgentReady's rows (only ietf ran), no fold line names them and no credit shows.
	b = newBuilder(crawlkit(t), "static")
	p := pgProbe()
	p.Results = append(p.Results, probe.Result{ID: checkcatalog.APICatalog, Stage: "Find", Status: probe.Fact, Observed: probe.ObservedNotFound, Summary: "no API catalog"})
	b.addProbe(p, "probe.json")
	b.skip("-static-only")
	text.Reset()
	if err := writeReport(&text, b.finish(), true, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text.String(), "AgentReady") || !strings.Contains(text.String(), "published standards (1): 1 not found") {
		t.Errorf("an ietf-only report:\n%s", text.String())
	}
}

// A published-standards document robots.txt keeps the probe from, on the API's host, isn't one of
// the API's paths: no warning names it.
func TestStandardsNoRobotsWarning(t *testing.T) {
	b := newBuilder(crawlkit(t), "static")
	p := pgProbe()
	p.Results = append(p.Results, probe.Result{ID: checkcatalog.APICatalog, Stage: "Find", Status: probe.NotChecked, Evidence: []int{90},
		Summary: "https://api.crawlkit.example/.well-known/api-catalog not read"})
	p.Exchanges = append(p.Exchanges, probe.Exchange{N: 90, Check: checkcatalog.APICatalog, Method: "GET", URL: "https://api.crawlkit.example/.well-known/api-catalog",
		Refused: "robots.txt on api.crawlkit.example disallows /.well-known/api-catalog for sax-check"})
	b.addProbe(p, "probe.json")
	for _, w := range b.rep.Warnings {
		if strings.Contains(w, checkcatalog.APICatalog) {
			t.Errorf("warning: %s", w)
		}
	}
}

// Text a site controls (a server card's name, a JSON-LD type) can't reorder a report line: format
// characters are shown escaped, as control characters are.
func TestOneLineEscapesFormatCharacters(t *testing.T) {
	if got := oneLine("card\u202Eevil\u200B"); got != `card\u202eevil\u200b` {
		t.Errorf("oneLine = %q", got)
	}
}
