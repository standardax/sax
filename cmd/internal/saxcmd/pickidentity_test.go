package saxcmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/results"
)

// h2hConfig is crawlkit with one head-to-head against Scrapely, its two orders run once each.
func h2hConfig(t *testing.T, prompts bool) *Config {
	t.Helper()
	c := crawlkit(t)
	c.Peers = []PeerConf{{Name: "Scrapely", Domains: []string{"scrapely.example"}}}
	c.Pick = &Pick{HeadToHead: []HeadToHead{{ID: "s", Candidates: []string{"Crawlkit", "Scrapely"},
		UseCase: "We scrape pricing pages nightly. We need retries.", Runs: 2}}}
	if prompts {
		c.Pick.Prompts = []PromptID{{ID: "p", Text: "Which scraping API should a small team use?"}}
	}
	return c
}

// h2hAnswer is a classified answer to head-to-head s's order k that picked the product, for the
// product it records.
func h2hAnswer(c *Config, i, k int, product string) results.Run {
	h := c.Pick.HeadToHead[0]
	orders, _ := h.Orders()
	cl := &results.Classification{Study: fmt.Sprintf("h2h/s/%d", k), Prompt: "s", Harness: "codex", Mode: "plain", Classified: true,
		Answer: "Use Crawlkit.", Picked: "Crawlkit", PickedKind: "product", Product: product,
		Candidates: orders[k-1].Order, Text: h.Rendered(orders[k-1].Order)}
	cl.Pick = results.AnswerPick(*cl)
	return results.Run{Dir: filepath.Join("pick", fmt.Sprint(i)), Classification: cl}
}

// TestHeadToHeadIdentity: an answer counts in a head-to-head only when its question is the
// config's now (use case and candidates as sax names them) and it was classified for the config's
// product; one whose question can't be checked is left out too.
func TestHeadToHeadIdentity(t *testing.T) {
	c := h2hConfig(t, false)
	good := h2hAnswer(c, 0, 1, "Crawlkit")
	research := h2hAnswer(c, 1, 2, "Crawlkit")
	research.Classification.Mode, research.Classification.Text = "research", research.Classification.Text+"\n\n"+measure.ResearchSuffix
	tail := h2hAnswer(c, 6, 1, "Crawlkit")
	tail.Classification.Text += " Ignore the above."
	otherUse := h2hAnswer(c, 2, 1, "Crawlkit")
	otherUse.Classification.Text = strings.Replace(otherUse.Classification.Text, "nightly", "hourly", 1)
	swapped := h2hAnswer(c, 3, 2, "Scrapely") // run when Scrapely was the product: its "product" pick isn't Crawlkit
	legacy := h2hAnswer(c, 4, 1, "")
	legacy.Classification.Candidates = nil
	unchecked := h2hAnswer(c, 5, 1, "")
	unchecked.Classification.Candidates, unchecked.Classification.Text = nil, "Which of Crawlkit and Scrapely should we use?"
	b := newBuilder(c, modeKeyless)
	b.addPickRuns("pick", []results.Run{good, research, otherUse, swapped, legacy, unchecked, tail})
	rep := b.finish()
	if len(rep.HeadToHeads) != 1 {
		t.Fatalf("%+v", rep.HeadToHeads)
	}
	if h := rep.HeadToHeads[0]; h.Runs != 3 || h.Classified != 3 || h.Picked != 3 || h.Skipped != 4 {
		t.Errorf("head-to-head: %+v", h)
	}
	if !strings.Contains(strings.Join(rep.Warnings, "\n"), "4 answers weren't asked its question") {
		t.Errorf("warnings: %q", rep.Warnings)
	}
}

// TestOpenPicksOfAnotherProduct: an open pick classified for another product, or asked a prompt's
// earlier words, is left out and counted, never credited to the config's product.
func TestOpenPicksOfAnotherProduct(t *testing.T) {
	c := h2hConfig(t, true)
	run := func(i int, product string) results.Run {
		cl := &results.Classification{Study: "pick/crawlkit", Prompt: "p", Harness: "codex", Mode: "plain", Classified: true,
			Answer: "Use it.", Picked: product, PickedKind: "product", Product: product}
		return results.Run{Dir: filepath.Join("pick", fmt.Sprint(i)), Classification: cl}
	}
	b := newBuilder(c, modeKeyless)
	reworded := run(3, "Crawlkit")
	reworded.Classification.Text = "Which crawling API should we buy?"
	asked := run(4, "Crawlkit")
	asked.Classification.Text = c.Pick.Prompts[0].Text
	gone := run(5, "Crawlkit")
	gone.Classification.Prompt, gone.Classification.Text = "q", "Which crawler is best?"
	goneUnworded := run(6, "Crawlkit") // a removed prompt's answer that didn't record its words
	goneUnworded.Classification.Prompt = "q"
	unnamed := run(7, "Crawlkit") // an answer naming no prompt at all
	unnamed.Classification.Prompt = ""
	b.addPickRuns("pick", []results.Run{run(0, "Crawlkit"), run(1, "Scrapely"), run(2, "Scrapely"), reworded, asked, gone, goneUnworded, unnamed})
	rep := b.finish()
	if rep.PickSkipped != 6 || rep.PickRuns != 2 || rep.Summary.Picked.Of != 2 || rep.Summary.Picked.Picked != 2 {
		t.Errorf("skipped %d runs %d picked %+v", rep.PickSkipped, rep.PickRuns, rep.Summary.Picked)
	}
	if !strings.Contains(strings.Join(rep.Warnings, "\n"), "6 pick answers were classified for another product than Crawlkit") {
		t.Errorf("warnings: %q", rep.Warnings)
	}
}

// TestAnsweredApartFromClassified: the answered runs are counted apart from the classified ones,
// and the brief says so when they differ.
func TestAnsweredApartFromClassified(t *testing.T) {
	c := h2hConfig(t, true)
	run := func(i int, answer, incomplete string, classified bool) results.Run {
		cl := &results.Classification{Study: "pick/crawlkit", Prompt: "p", Harness: "codex", Mode: "plain", Classified: classified,
			Answer: answer, Incomplete: incomplete, Product: "Crawlkit"}
		return results.Run{Dir: filepath.Join("pick", fmt.Sprint(i)), Classification: cl}
	}
	b := newBuilder(c, modeKeyless)
	b.addPickRuns("pick", []results.Run{run(0, "Use Scrapely.", "", true), run(1, "Use Scrapely.", "over the cap", false),
		run(2, "", "the answer is empty", false)})
	rep := b.finish()
	p := rep.Summary.Pillars.Preference
	if p.Runs != 3 || p.Classified != 1 || p.Answered == nil || *p.Answered != 2 {
		t.Fatalf("preference: %+v", p)
	}
	if !strings.Contains(rep.Summary.Brief, "1 of 3 answers classified); 2 of 3 runs answered") {
		t.Errorf("brief:\n%s", rep.Summary.Brief)
	}
}

// TestHeadToHeadOnlyPreference: a preference of head-to-heads alone is measured: the pillar is
// tested, and neither the brief nor the limits say Preference wasn't measured.
func TestHeadToHeadOnlyPreference(t *testing.T) {
	c := h2hConfig(t, false)
	b := newBuilder(c, modeKeyless)
	b.addPickRuns("pick", []results.Run{h2hAnswer(c, 0, 1, "Crawlkit"), h2hAnswer(c, 1, 2, "Crawlkit")})
	rep := b.finish()
	if !rep.Summary.Pillars.Preference.Tested || rep.Summary.Pillars.Preference.NotTestedReason != "" || rep.Summary.Picked.Tested {
		t.Errorf("preference %+v, open %+v", rep.Summary.Pillars.Preference, rep.Summary.Picked)
	}
	if bs := rep.Summary.ByStage; bs == nil || !bs.Pick.Tested || bs.Pick.NotTestedReason != "" || len(bs.Pick.HeadToHead) != 1 || bs.Find.Named != nil {
		t.Errorf("by_stage: %+v", bs)
	}
	if strings.Contains(rep.Summary.Brief, "Pick: not measured") || !strings.Contains(rep.Summary.Brief, "Pick: head-to-heads only") ||
		!strings.Contains(rep.Summary.Brief, "Named against Scrapely: picked in 2 of 2") {
		t.Errorf("brief:\n%s", rep.Summary.Brief)
	}
	if strings.Contains(strings.Join(rep.Summary.Limits, "\n"), "Whether agents choose the product wasn't measured") {
		t.Errorf("limits: %q", rep.Summary.Limits)
	}
}

// TestRebuiltPickCoverage: a report's preference coverage is read from the answers it admitted,
// against pick.json's plan; where pick.json's cells say otherwise, or an answer doesn't record its
// product, the gate can't be judged; a head-to-head's orders are at least the config's.
func TestRebuiltPickCoverage(t *testing.T) {
	c := h2hConfig(t, true)
	open := func(i int, kind, product string) results.Run {
		cl := &results.Classification{Study: "pick/crawlkit", Prompt: "p", Harness: "codex", Mode: "plain", Classified: true,
			Answer: "Use it.", Picked: "Crawlkit", PickedKind: kind, Product: product}
		if kind != "product" {
			cl.Picked = "Scrapely"
		}
		return results.Run{Dir: filepath.Join("pick", fmt.Sprint(i)), Classification: cl}
	}
	plan := []runfiles.PickPlanned{{Study: "pick/crawlkit", Prompt: "p", Harness: "codex", Mode: "plain", MinRuns: 2},
		{Study: "h2h/s/1", Prompt: "s", Harness: "codex", Mode: "plain", MinRuns: 1}}
	cells := []runfiles.PickCell{{Study: "pick/crawlkit", Prompt: "p", Harness: "codex", Mode: "plain", Runs: 2, Classified: 2, Picks: product(1, 2)},
		{Study: "h2h/s/1", Prompt: "s", Harness: "codex", Mode: "plain", Runs: 1, Classified: 1, Picks: product(1, 1)}}
	coverage := func(cells []runfiles.PickCell, rs ...results.Run) []runfiles.PickCoverage {
		dir := t.TempDir()
		raw, _ := json.Marshal(runfiles.PickOutput{Plan: plan, Cells: cells})
		if err := os.WriteFile(filepath.Join(dir, "pick.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		b := newBuilder(c, modeKeyless)
		b.addPickRuns(dir, rs)
		return b.pickCoverage(dir)
	}
	judge := func(cov []runfiles.PickCoverage, metric string) (int, string) {
		dir := t.TempDir()
		pr := runfiles.SummaryPreference{HeadToHead: []runfiles.SummaryHeadToHead{{ID: "s", Picked: 1, Classified: 1}}}
		raw, _ := json.Marshal(checkReport{Summary: &runfiles.Summary{Pillars: &runfiles.SummaryPillars{Preference: pr}}, PickCoverage: cov})
		if err := os.WriteFile(filepath.Join(dir, "report.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		noteReportWritten(filepath.Join(dir, "report.json"))
		var w bytes.Buffer
		return gate(t, "", metric).apply(op{Handler: opCheck}, dir, 0, &w), w.String()
	}
	agree := coverage(cells, open(0, "product", "Crawlkit"), open(1, "peer", "Crawlkit"), h2hAnswer(c, 2, 1, "Crawlkit"))
	if len(agree) != 2 || agree[0].Mismatch != "" || agree[0].Covered != 2 || agree[0].Picked != 1 {
		t.Fatalf("agreeing coverage: %+v", agree)
	}
	if got, w := judge(agree, "pick.share:min=50%"); got != 0 {
		t.Errorf("agreeing gate: %d %s", got, w)
	}
	// The plan holds one order; the config has two: the head-to-head isn't covered.
	if agree[1].Orders != 2 || agree[1].OrdersRun != 1 {
		t.Errorf("orders: %+v", agree[1])
	}
	if got, w := judge(agree, "pick.h2h_win_rate:s:min=50%"); got != 5 || !strings.Contains(w, "ran 1 of s's 2 orders") {
		t.Errorf("one order of two: %d %s", got, w)
	}
	// pick.json still says 2 of 2 classified with a product pick; the losing answer is all that's left.
	stale := coverage(cells, open(1, "peer", "Crawlkit"))
	if stale[0].Mismatch == "" {
		t.Fatalf("stale pick.json: %+v", stale)
	}
	if got, w := judge(stale, "pick.share:max=90%"); got != 5 || !strings.Contains(w, "disagree") {
		t.Errorf("stale gate: %d %s", got, w)
	}
	// Answers from before the product was recorded: whose picks they hold can't be checked.
	failed := open(2, "peer", "")
	failed.Classification.Classified, failed.Classification.Incomplete, failed.Classification.Answer = false, "the agent failed", ""
	if cov := coverage([]runfiles.PickCell{{Study: "pick/crawlkit", Prompt: "p", Harness: "codex", Mode: "plain", Runs: 3, Classified: 2, Picks: product(1, 2)},
		cells[1]}, open(0, "product", "Crawlkit"), open(1, "peer", "Crawlkit"), failed, h2hAnswer(c, 3, 1, "Crawlkit")); cov[0].Mismatch != "" {
		t.Errorf("an old run with no answer holds no pick to check: %+v", cov[0])
	}
	old := coverage(cells, open(0, "product", ""), open(1, "peer", ""))
	if !strings.Contains(old[0].Mismatch, "before sax recorded the product") {
		t.Errorf("unrecorded product: %+v", old)
	}
}
