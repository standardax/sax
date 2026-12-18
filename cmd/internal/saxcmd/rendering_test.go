package saxcmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/textfmt"
)

// A pick-only report has no task-run columns: its pick rows span the row with their result and
// counts, never an empty cell.
func TestPickOnlyRowsSpan(t *testing.T) {
	one, five := 0, 5
	rep := &Report{Product: "Crawlkit", Checks: []CheckResult{
		{Check: checkcatalog.PickShare, Name: "Agents pick the product", Stage: "Choose", Source: "pick", Result: resInfo,
			Counts: []PassCount{{Harness: "claude-code", Seen: &one, Of: 5}}},
		{Check: checkcatalog.ReadButLost, Name: "Agents that read the pages still pick it", Stage: "Choose", Source: "pick", Result: resPass,
			Counts: []PassCount{{Harness: "claude-code", Passed: &five, Of: 5}}},
	}}
	var b bytes.Buffer
	if err := writeReport(&b, rep, false, false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"info: Claude Code 0/5", "passed: Claude Code 5/5"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("rows lack %q:\n%s", want, b.String())
		}
	}
}

// A fact row counts each value once per run: its k/n are runs, whatever a run repeats.
func TestFactRowCountsRuns(t *testing.T) {
	blocked := "GET api.crawlkit.example/v2/jobs/{id}/logs"
	rep := keyedReport(t, Pack{Blocked: []string{blocked, blocked, blocked}}, Pack{Blocked: []string{blocked}}, Pack{})
	fs := findings(rep, checkcatalog.Guards)
	if len(fs) != 1 || !strings.Contains(fs[0].Text, "runs in which a guard blocked: Claude Code: "+blocked+" 2/3") {
		t.Errorf("rows %+v", fs)
	}
}

// Friction: a run whose every API call ended as expected without a 2xx says so; one that called
// nothing, or failed, is a plain no.
func TestFrictionNoTwoXX(t *testing.T) {
	expected := Pack{Friction: &checks.Friction{}, API: &APICalls{Endpoints: 1}}
	none := Pack{Friction: &checks.Friction{}, API: &APICalls{}}
	rep := keyedReport(t, expected, none)
	var text string
	for _, f := range findings(rep, checkcatalog.KeyedExecutionFriction) {
		text += f.Text
	}
	if !strings.Contains(text, "reached a first 2xx call: Claude Code: no (every call ended as expected) 1/2, no 1/2") {
		t.Errorf("friction %q", text)
	}
}

// Without an MCP server, the server card's row is not configured like the other MCP rows, with no
// contradicting Not tested finding; the probe's header counts the requests it sent, those of them
// that got no answer, and those its envelope didn't send.
func TestServerCardNotConfigured(t *testing.T) {
	c := crawlkit(t)
	c.MCP = ""
	b := newBuilder(c, "static")
	p := pgProbe()
	p.Results = append(p.Results, probe.Result{ID: checkcatalog.MCPServerCard, Stage: "Connect", Status: probe.NotChecked, Summary: "no MCP server in vendor.json"})
	p.Exchanges = append(p.Exchanges, probe.Exchange{N: 90, URL: "https://crawlkit.example/a", Refused: "robots.txt disallows it"},
		probe.Exchange{N: 91, URL: "https://crawlkit.example/b", Error: probe.DeadlinePassed})
	b.addProbe(p, "probe.json")
	b.skip("-static-only")
	rep := b.finish()
	card := checkOf(t, rep, checkcatalog.MCPServerCard)
	if card.Result != resNotConfigured || card.Reason != "no mcp in vendor.json" || len(card.Findings) != 0 {
		t.Errorf("server card %+v", card)
	}
	var v bytes.Buffer
	if err := writeReport(&v, rep, true, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(v.String(), "MCP server card published (AR-ACT-04): not configured") || !strings.Contains(v.String(), "1 not configured") {
		t.Errorf("-v:\n%s", v.String())
	}
	if rep.ProbeNotSent != 1 || rep.ProbeUnanswered != 1 || !strings.Contains(v.String(), textfmt.Plural(rep.Probe, "request")+" (1 unanswered, 1 not sent)") {
		t.Errorf("probe %d sent, %d not: %s", rep.Probe, rep.ProbeNotSent, probeLine(rep))
	}
}
