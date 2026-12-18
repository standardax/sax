package saxcmd

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/configv2"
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
			for _, st := range sts {
				if st.ID == study {
					cl.Text = st.Prompts[0].Text
				}
			}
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
	if h.Runs != 4 || h.Classified != 4 || h.Picked != 3 || !h.Balanced || fmt.Sprint(h.First) != "[{Crawlkit 2 } {Scrapely 2 }]" ||
		fmt.Sprint(h.Picks) != "[{product 3 } {peer:Scrapely 1 }]" {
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
		"product":               {Classified: true, Picked: "Crawlkit", PickedKind: "product"},
		"peer:Scrapely":         {Classified: true, Picked: "Scrapely", PickedKind: "peer"},
		"other:Hand":            {Classified: true, Picked: "Hand", PickedKind: "outside"},
		"sibling:Crawlkit Lite": {Classified: true, Picked: "Crawlkit Lite", PickedKind: "sibling"},
		"none":                  {Classified: true},
		"unclassified":          {},
		"no_answer":             {Incomplete: "timeout"},
	} {
		if got := results.AnswerPick(c); got != want {
			t.Errorf("%+v: %s, want %s", c, got, want)
		}
	}
}

// TestHeadToHeadOrderFromTheQuestion: the first-named candidate is read from what each answer was
// asked, so a later edit of the config's order doesn't move it; a run per harness on different
// orders isn't balanced.
func TestHeadToHeadOrderFromTheQuestion(t *testing.T) {
	if got := namedFirst("Our job. We've narrowed it to Scrapely Pro and Crawlkit. Pick one.", []string{"Crawlkit", "Scrapely", "Scrapely Pro"}); got != "Scrapely Pro" {
		t.Errorf("%q", got)
	}
	c := crawlkit(t)
	c.Peers = []PeerConf{{Name: "Scrapely", Domains: []string{"scrapely.example"}}}
	c.Pick = &Pick{Prompts: []PromptID{{ID: "p", Text: "Which scraping API should a small team use?"}},
		HeadToHead: []HeadToHead{{ID: "s", Candidates: []string{"Crawlkit", "Scrapely"}, UseCase: "We scrape nightly. We need retries.", Runs: 2}}}
	ask := func(h, first, second string) results.Run {
		return results.Run{Dir: "pick/" + h, Classification: &results.Classification{Study: "h2h/s/1", Prompt: "s", Harness: h, Mode: "plain", Classified: true,
			Text: "We scrape nightly. We need retries. We've narrowed it to " + first + " and " + second + ". Pick one."}}
	}
	b := newBuilder(c, modeKeyless)
	b.addPickRuns("pick", []results.Run{ask("codex", "Crawlkit", "Scrapely"), ask("claude-code", "Scrapely", "Crawlkit")})
	if h := b.finish().HeadToHeads[0]; h.Balanced {
		t.Errorf("balanced across harnesses only: %+v", h)
	}
}

// TestHeadToHeadTextsChecked: the texts a pick step may send include each head-to-head order, and
// a use case edited after the parent's check is refused.
func TestHeadToHeadTextsChecked(t *testing.T) {
	c := crawlkit(t)
	c.Peers = []PeerConf{{Name: "Scrapely", Domains: []string{"scrapely.example"}}}
	c.Pick = &Pick{Prompts: []PromptID{{ID: "p", Text: "Which scraping API should a small team use?"}},
		HeadToHead: []HeadToHead{{ID: "s", Candidates: []string{"Crawlkit", "Scrapely"}, UseCase: "We scrape nightly. We need retries.", Runs: 2}}}
	var shas []string
	for _, pr := range pickTexts(c) {
		shas = append(shas, textSHA(pr.Text))
	}
	if len(shas) != 3 || checkedTextsHold(c, modePick, strings.Join(shas, ","), true) != nil {
		t.Fatalf("%d texts", len(shas))
	}
	c.Pick.HeadToHead[0].UseCase = "We scrape hourly. We need retries."
	if checkedTextsHold(c, modePick, strings.Join(shas, ","), true) == nil {
		t.Error("an edited use case wasn't refused")
	}
}

// TestPreferenceConfigCheck: a v2 preference is checked as v1's pick, and a bare head-to-head is
// reported by its own code.
func TestPreferenceConfigCheck(t *testing.T) {
	dir := t.TempDir()
	body := "version: 2\nproduct: Veridex Identity\ndomains: [veridex.example]\ndocs: [https://docs.veridex.example]\npreference:\n" +
		"  peers: [{name: Idwell, domains: [idwell.example]}]\n  prompts: [{id: kyc, text: 'We add identity checks to signup. Which API should we use?'}]\n" +
		"  head_to_head: [{id: h, candidates: [Veridex Identity, Idwell], use_case: 'Veridex or Idwell?'}]\n"
	if err := os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	ds := checkDiagnostics(filepath.Join(dir, "sax.yaml"))
	if !slices.ContainsFunc(ds, func(d configv2.Diagnostic) bool { return d.Code == "V-H2H-BARE" }) {
		t.Errorf("%v", ds)
	}
}

// TestPreferenceGuardsWarn: config check says when preference run would refuse the config for its
// guards' form, and not otherwise.
func TestPreferenceGuardsWarn(t *testing.T) {
	head := "version: 2\nproduct: Veridex Identity\ndomains: [veridex.example]\ndocs: [https://docs.veridex.example]\n" +
		"api: {base: 'https://api.veridex.example', key: VERIDEX_API_KEY, secret: VERIDEX_TEST_KEY, class: test}\n"
	pref := "preference:\n  peers: [{name: Idwell, domains: [idwell.example]}]\n  prompts: [{id: kyc, text: 'We add identity checks to signup, US only. Which API should we use?'}]\n"
	for guards, want := range map[string]bool{
		"guards:\n  - no-production: {hosts: [live.veridex.example]}\n":                                               false,
		"guards:\n  - {name: g, method: DELETE, urls: [api.veridex.example/users/*], when_param: {live: \"true\"}}\n": true,
	} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(head+guards+pref), 0o600)
		ds := checkDiagnostics(filepath.Join(dir, "sax.yaml"))
		if got := slices.ContainsFunc(ds, func(d configv2.Diagnostic) bool { return d.Code == "W-PREFERENCE-GUARDS" }); got != want {
			t.Errorf("%q: %v (%v)", guards, got, ds)
		}
	}
}

// TestHeadToHeadRecordedOrder: the order is read from what each answer recorded; an answer asked
// against other candidates is left out and counted; a head-to-head that didn't run isn't
// reported; one that did makes the report's Ran name the pick study; the question's order is
// read from sax's own last sentence.
func TestHeadToHeadRecordedOrder(t *testing.T) {
	c := crawlkit(t)
	c.Peers = []PeerConf{{Name: "Scrapely", Domains: []string{"scrapely.example"}}, {Name: "Fetchly", Domains: []string{"fetchly.example"}}}
	c.Pick = &Pick{HeadToHead: []HeadToHead{
		{ID: "scrape", Candidates: []string{"Crawlkit", "Scrapely"}, UseCase: "We scrape pricing pages nightly from Python. We need JavaScript rendering and retries.", Runs: 2},
		{ID: "idle", Candidates: []string{"Crawlkit", "Fetchly"}, UseCase: "We scrape pricing pages nightly from Python. We need JavaScript rendering and retries.", Runs: 2}}}
	run := func(i int, study string, cands []string) results.Run {
		cl := &results.Classification{Study: study, Prompt: "scrape", Harness: "codex", Mode: "plain", Classified: true, Picked: "Crawlkit", PickedKind: "product", Candidates: cands,
			Text: c.Pick.HeadToHead[0].Rendered(cands)}
		cl.Pick = results.AnswerPick(*cl)
		return results.Run{Dir: filepath.Join("pick", fmt.Sprint(i)), Classification: cl}
	}
	b := newBuilder(c, modeKeyless)
	b.addPickRuns("pick", []results.Run{
		run(0, "h2h/scrape/1", []string{"Crawlkit", "Scrapely"}), run(1, "h2h/scrape/2", []string{"Scrapely", "Crawlkit"}),
		run(2, "h2h/scrape/1", []string{"Crawlkit", "Fetchly"}),
	})
	rep := b.finish()
	if len(rep.HeadToHeads) != 1 {
		t.Fatalf("%+v", rep.HeadToHeads)
	}
	h := rep.HeadToHeads[0]
	if h.Runs != 2 || h.Skipped != 1 || !h.Balanced {
		t.Errorf("%+v", h)
	}
	if !slices.Contains(rep.Ran, "pick") {
		t.Errorf("ran: %v", rep.Ran)
	}
	if got := namedFirst("We've narrowed it to a REST API. We've narrowed it to Scrapely and Crawlkit. Pick one.", []string{"Crawlkit", "Scrapely"}); got != "Scrapely" {
		t.Errorf("namedFirst: %q", got)
	}
	if !listNames("Scrapely and Smith and Co", []string{"Smith and Co", "Scrapely"}) || listNames("Scrapely and Fetchly", []string{"Crawlkit", "Scrapely"}) ||
		!listNames("A, B and C", []string{"C", "A", "B"}) || listNames("A, B and C", []string{"A", "B"}) {
		t.Error("listNames")
	}
	if sameCandidates([]string{"Crawlkit", "Crawlkit"}, []string{"Crawlkit", "Scrapely"}) || !sameCandidates([]string{"Scrapely", "Crawlkit"}, []string{"Crawlkit", "Scrapely"}) {
		t.Error("sameCandidates")
	}
}

// TestPickOfOnRead: a saved pick its classification's fields contradict is unclassified, in the
// open prompts and in a head-to-head alike.
func TestPickOfOnRead(t *testing.T) {
	c := crawlkit(t)
	c.Peers = []PeerConf{{Name: "Scrapely", Domains: []string{"scrapely.example"}}}
	c.Pick = &Pick{Prompts: []PromptID{{ID: "p", Text: "Which scraping API should a small team use?"}},
		HeadToHead: []HeadToHead{{ID: "s", Candidates: []string{"Crawlkit", "Scrapely"}, UseCase: "We scrape nightly. We need retries.", Runs: 2}}}
	stale := func(i int, study string) results.Run {
		cl := &results.Classification{Study: study, Prompt: "p", Harness: "codex", Mode: "plain", Classified: true, Answer: "Use Crawlkit.",
			Picked: "Crawlkit", PickedKind: "product", Pick: "none",
			Text: "We scrape nightly. We need retries. We've narrowed it to Crawlkit and Scrapely. Pick one."}
		if study == "pick/crawlkit" {
			cl.Text = c.Pick.Prompts[0].Text
		}
		return results.Run{Dir: filepath.Join("pick", fmt.Sprint(i)), Classification: cl}
	}
	b := newBuilder(c, modeKeyless)
	b.addPickRuns("pick", []results.Run{stale(0, "pick/crawlkit"), stale(1, "h2h/s/1")})
	rep := b.finish()
	if rep.PickUnclassified != 1 || rep.Summary.Picked.Picked != 0 {
		t.Errorf("open: unclassified %d, %+v", rep.PickUnclassified, rep.Summary.Picked)
	}
	if len(rep.HeadToHeads) != 1 || rep.HeadToHeads[0].Classified != 0 || rep.HeadToHeads[0].Picked != 0 {
		t.Errorf("head-to-head: %+v", rep.HeadToHeads)
	}
}
