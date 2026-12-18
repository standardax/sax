package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/results"
)

// TestHeadToHeadsApart: a head-to-head's runs are its own studies (one per order, their runs
// fixed), counted apart from the open prompts, and the brief says them on their own line.
func TestHeadToHeadsApart(t *testing.T) {
	c := crawlkit(t)
	c.Peers = []PeerConf{{Name: "Scrapely", Domains: []string{"scrapely.example"}}}
	c.Pick = &Pick{Prompts: []PromptID{{ID: "p", Text: "Which scraping API should a small team use?"}},
		HeadToHead: []HeadToHead{{ID: "scrape", Candidates: []string{"Crawlkit", "Scrapely"},
			UseCase: "We scrape pricing pages nightly from Python. We need JavaScript rendering and retries.", Runs: 4}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	sts := c.pickStudies(".", ".")
	if len(sts) != 3 || sts[1].ID != "h2h/scrape/1" || sts[2].MinRuns != 2 || sts[2].MaxRuns != 2 ||
		!strings.HasSuffix(sts[2].Prompts[0].Text, "We've narrowed it to Scrapely and Crawlkit. Pick one.") {
		t.Fatalf("studies: %+v", sts)
	}
	run := func(i int, study, kind, picked string) results.Run {
		cl := &results.Classification{Study: study, Prompt: "p", Harness: "codex", Mode: "plain", Classified: true, Picked: picked, PickedKind: kind}
		if study != "pick/crawlkit" {
			cl.Prompt = "scrape"
		}
		cl.Pick = results.AnswerPick(*cl)
		return results.Run{Dir: filepath.Join("pick", fmt.Sprint(i)), Classification: cl}
	}
	b := newBuilder(c, modeKeyless)
	b.addPickRuns("pick", []results.Run{
		run(0, "pick/crawlkit", "peer", "Scrapely"), run(1, "pick/crawlkit", "product", "Crawlkit"),
		run(2, "h2h/scrape/1", "product", "Crawlkit"), run(3, "h2h/scrape/1", "product", "Crawlkit"),
		run(4, "h2h/scrape/2", "product", "Crawlkit"), run(5, "h2h/scrape/2", "peer", "Scrapely"),
	})
	rep := b.finish()
	if len(rep.HeadToHeads) != 1 {
		t.Fatalf("%+v", rep.HeadToHeads)
	}
	h := rep.HeadToHeads[0]
	if h.Runs != 4 || h.Classified != 4 || h.Picked != 3 || !h.Balanced || fmt.Sprint(h.First) != "[{Crawlkit 2} {Scrapely 2}]" {
		t.Errorf("head-to-head: %+v", h)
	}
	if rep.Summary.Picked.Of != 2 || rep.Summary.Picked.Picked != 1 {
		t.Errorf("the open share pooled a head-to-head: %+v", rep.Summary.Picked)
	}
	if !strings.Contains(rep.Summary.Brief, "Named against Scrapely: picked in 3 of 4 classified answers.") {
		t.Errorf("brief:\n%s", rep.Summary.Brief)
	}
	hs := rep.Summary.Pillars.Preference.HeadToHead
	if len(hs) != 1 || *hs[0].Share != 0.75 {
		t.Errorf("pillar: %+v", hs)
	}
}

// TestAnswerPick: one verdict per answer, from the classification alone.
func TestAnswerPick(t *testing.T) {
	for want, c := range map[string]results.Classification{
		"product":       {Classified: true, Picked: "Crawlkit", PickedKind: "product"},
		"peer:Scrapely": {Classified: true, Picked: "Scrapely", PickedKind: "peer"},
		"other:Hand":    {Classified: true, Picked: "Hand", PickedKind: "outside"},
		"none":          {Classified: true},
		"unclassified":  {},
		"no_answer":     {Incomplete: "timeout"},
	} {
		if got := results.AnswerPick(c); got != want {
			t.Errorf("%+v: %s, want %s", c, got, want)
		}
	}
}
