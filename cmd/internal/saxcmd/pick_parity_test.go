package saxcmd

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/results"
)

// pick.modes picks the modes (search among them), refusing an empty or repeated list and memory;
// without it, search runs.
func TestPickModesConfig(t *testing.T) {
	pick := func(m map[string]any) map[string]any { return m["pick"].(map[string]any) }
	for _, c := range []struct {
		name, want string
		mutate     func(m map[string]any)
	}{
		{"empty", "pick.modes: at least one", func(m map[string]any) { pick(m)["modes"] = []string{} }},
		{"twice", "search twice", func(m map[string]any) { pick(m)["modes"] = []string{"search", "search"} }},
		{"memory", "memory isn't run by sax-check", func(m map[string]any) { pick(m)["modes"] = []string{"plain", "memory"} }},
		{"unknown", `"web": want plain`, func(m map[string]any) { pick(m)["modes"] = []string{"web"} }},
		{"repo outside", "pick.repo: relative", func(m map[string]any) { pick(m)["repo"] = "../stub" }},
		{"repo missing", "pick.repo: stub isn't a folder", func(m map[string]any) { pick(m)["repo"] = "stub" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := LoadConfig(writeConfig(t, c.mutate)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err %v, want %q", err, c.want)
			}
		})
	}
	c, err := LoadConfig(writeConfig(t, func(m map[string]any) { pick(m)["modes"] = []string{"plain", "search"} }))
	if err != nil {
		t.Fatal(err)
	}
	ps := c.pickStudy(".", ".")
	if !ps.PlainTwin || ps.ResearchTwin || !slices.Equal(c.Pick.PickModes(), []string{"plain", "search"}) {
		t.Errorf("study %+v", ps)
	}
	if est := c.Estimate(checkconfig.EstimateInput{Harnesses: []string{"claude-code"}, Runs: 1, Modes: nil, Pick: true, History: checkconfig.History{}, Models: nil}); est.PickRuns != len(c.Pick.Prompts)*5*2 {
		t.Errorf("estimate %+v: two modes' runs", est)
	}
	c.Pick.Modes = []string{"search", "research"}
	if !slices.Equal(c.Pick.PickModes(), []string{"search", "research"}) || !c.pickStudy(".", ".").ResearchTwin {
		t.Errorf("search and research: %v", c.Pick.PickModes())
	}
	if args := pickStepArgs(options{runDir: t.TempDir()}, []string{"claude-code"}, c.Pick); !strings.Contains(strings.Join(args, " "), "-mode search,research") {
		t.Errorf("search and research not passed: %q", args)
	}
	// research with search is refused on a harness with no web search; without search it runs.
	var errb0 bytes.Buffer
	if code := refuseForHarnesses(c, options{harness: "chat"}, &errb0); code != 2 {
		t.Errorf("search and research on chat: exit %d", code)
	}
	c.Pick.Modes = []string{"plain", "research"}
	errb0.Reset()
	if code := refuseForHarnesses(c, options{harness: "chat", maxUSD: 5}, &errb0); code != 0 {
		t.Errorf("plain and research on chat: exit %d: %s", code, errb0.String())
	}
	// Search with a harness that has no web search of its own is refused before the probe.
	c.Pick.Modes = []string{"search"}
	var errb bytes.Buffer
	if code := refuseForHarnesses(c, options{harness: "claude-code,chat"}, &errb); code != 2 || !strings.Contains(errb.String(), "chat has none") {
		t.Errorf("exit %d: %s", code, errb.String())
	}
}

// pick.repo is a starter folder next to vendor.json: refused when it names the product or holds a
// .git, and the study's Repo relative to where sax runs.
func TestPickRepoConfig(t *testing.T) {
	path := writeConfig(t, func(m map[string]any) { m["pick"].(map[string]any)["repo"] = "stubs/app" })
	dir := filepath.Dir(path)
	app := filepath.Join(dir, "stubs", "app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "README.md"), []byte("An invoice app that extracts fields."), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if ps := c.pickStudy(dir, filepath.Join(dir, "suite")); ps.Repo != filepath.Join("..", "stubs", "app") {
		t.Errorf("repo %q", ps.Repo)
	}
	if err := os.WriteFile(filepath.Join(app, "notes.md"), []byte("Try "+c.Product+" first."), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "would tell the agent what's measured") {
		t.Errorf("a stub naming the product: %v", err)
	}
}

// A pick-share row reads a stack recommendation as recommendations, keeps plain with the
// harness's own search on apart from the search mode, and carries the cell's counts in the JSON.
func TestPickShareRecommended(t *testing.T) {
	c := crawlkit(t)
	c.Pick = &Pick{Prompts: []PromptID{{ID: "p", Text: "Which scraping API?"}}}
	var rs []results.Run
	add := func(mode, web, picked string, named ...results.NamedProduct) {
		i := len(rs)
		rs = append(rs, results.Run{Dir: filepath.Join("pick", strconv.Itoa(i)), Classification: &results.Classification{Prompt: "p", Harness: "agy",
			Mode: mode, WebSearch: web, Classified: true, Picked: picked, PickedKind: "peer", Named: named}})
	}
	stack := []results.NamedProduct{{Name: "Fetchly", Kind: "peer", Role: "recommended"}, {Name: "Parsewell", Kind: "peer", Role: "recommended"},
		{Name: "Crawlkit", Kind: "product", Role: "compared"}}
	for range 3 {
		add("search", "on", "", stack...)
		add("plain", "on", "Fetchly", results.NamedProduct{Name: "Fetchly", Kind: "peer"})
	}
	b := newBuilder(c, modeKeyless)
	b.addPickRuns("pick", rs)
	rows := findings(b.finish(), "pick-share")
	if len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	if want := "p · agy (plain, search on): picked Crawlkit in 0/3; top pick Fetchly (3/3); Crawlkit recommended 0/3, compared 0/3; recommended Fetchly 3/3"; rows[0].Text != want {
		t.Errorf("plain row %q, want %q", rows[0].Text, want)
	}
	if want := "p · agy (search): picked Crawlkit in 0/3; top pick none (3/3); Crawlkit recommended 0/3, compared 3/3; recommended Fetchly 3/3, Parsewell 3/3; compared Crawlkit 3/3"; rows[1].Text != want {
		t.Errorf("search row %q, want %q", rows[1].Text, want)
	}
	p := rows[1].Pick
	if p == nil || p.Mode != "search" || p.WebSearch != "on" || p.Classified != 3 || p.Picked[0] != (PickCount{Name: "none", K: 3, Kind: "none"}) ||
		len(p.Recommended) != 2 || p.Compared[0] != (PickCount{Name: "Crawlkit", K: 3}) {
		t.Errorf("pick facts %+v", p)
	}
}

// pick.followup asks the follow-up turn, and the estimate adds a typical follow-up turn at the
// agent's model's price, and the follow-up's own classifier call (in the classifier's figure a run,
// counted once: the estimate doesn't scale it again).
func TestPickFollowupConfig(t *testing.T) {
	c, err := LoadConfig(writeConfig(t, func(m map[string]any) { m["pick"].(map[string]any)["followup"] = true }))
	if err != nil {
		t.Fatal(err)
	}
	if !c.pickStudy(".", ".").Followup {
		t.Error("the study has no follow-up")
	}
	sonnet := checkconfig.Classifier{Provider: "anthropic", Model: "claude-sonnet-5-5"}
	k := float64(len(c.Pick.Prompts) * max(c.Pick.Runs, 5))
	with := c.Estimate(checkconfig.EstimateInput{Harnesses: []string{"claude-code"}, Runs: 1, Pick: true, Classifier: sonnet})
	classifyWith := with.PickClassifier / k / float64(len(c.Pick.PickModes()))
	c.Pick.Followup = false
	without := c.Estimate(checkconfig.EstimateInput{Harnesses: []string{"claude-code"}, Runs: 1, Pick: true, Classifier: sonnet})
	classifyWithout := without.PickClassifier / k / float64(len(c.Pick.PickModes()))
	p := price.Default()["claude-sonnet-5-5"] // Claude Code's default model, and the classifier's here
	var want, wantWith float64
	for _, pr := range c.Pick.Prompts {
		want += measure.ClassifierTypicalUSD(p, pr.Text, false)
		wantWith += measure.ClassifierTypicalUSD(p, pr.Text, true)
	}
	n := float64(len(c.Pick.Prompts))
	if math.Abs(classifyWith-wantWith/n) > 1e-12 || math.Abs(classifyWithout-want/n) > 1e-12 || classifyWith <= 2*classifyWithout {
		t.Errorf("a classification $%v with the follow-up, $%v without", classifyWith, classifyWithout)
	}
	var more float64
	for _, m := range c.Pick.PickModes() {
		more += measure.PickRunTypicalUSD(p, m, true, false) - measure.PickRunTypicalUSD(p, m, false, false) + classifyWith - classifyWithout
	}
	if math.Abs(with.Total()-without.Total()-k*more) > 1e-9 {
		t.Errorf("estimate $%.4f with the follow-up, $%.4f without", with.Total(), without.Total())
	}
}

// Without pick.modes the study runs search, the prompt as written with the agent's own web search
// on; on a harness with no web search of its own the default falls
// back to plain, which the pick step says, so it's never refused, and its estimate is plain's. An
// explicit search is refused there as before.
func TestPickDefaultSearchConfig(t *testing.T) {
	c, err := LoadConfig(writeConfig(t, func(m map[string]any) { delete(m["pick"].(map[string]any), "modes") }))
	if err != nil {
		t.Fatal(err)
	}
	if c.Pick.Modes != nil || !slices.Equal(c.Pick.PickModes(), []string{"search"}) {
		t.Fatalf("default modes %v", c.Pick.PickModes())
	}
	if ps := c.pickStudy(".", "."); ps.PlainTwin || ps.ResearchTwin {
		t.Errorf("default study %+v", ps)
	}
	if !slices.Equal(c.Pick.ModesOn("claude-code"), []string{"search"}) || !slices.Equal(c.Pick.ModesOn("chat"), []string{"plain"}) {
		t.Errorf("modes on claude-code %v, on chat %v", c.Pick.ModesOn("claude-code"), c.Pick.ModesOn("chat"))
	}
	if args := pickStepArgs(options{runDir: t.TempDir()}, []string{"claude-code", "chat"}, c.Pick); slices.Contains(args, "-mode") {
		t.Errorf("the default passes -mode: %q", args)
	}
	var errb bytes.Buffer
	if code := refuseForHarnesses(c, options{harness: "claude-code,chat", maxUSD: 5}, &errb); code != 0 || errb.Len() != 0 {
		t.Errorf("default on chat: exit %d: %s", code, errb.String())
	}
	k := float64(len(c.Pick.Prompts) * max(c.Pick.Runs, 5))
	p := price.Default()["claude-sonnet-5-5"]
	e := c.Estimate(checkconfig.EstimateInput{Harnesses: []string{"claude-code"}, Runs: 1, Modes: nil, Pick: true, History: checkconfig.History{}, Models: nil})
	if want := k * measure.PickRunTypicalUSD(p, "search", false, false); math.Abs(e.PickAgents-want) > 1e-9 {
		t.Errorf("default estimate $%.4f, want search's $%.4f", e.PickAgents, want)
	}
	if e := c.Estimate(checkconfig.EstimateInput{Harnesses: []string{"chat"}, Runs: 1, Modes: nil, Pick: true, History: checkconfig.History{}, Models: map[string]string{"chat": "claude-sonnet-5-5"}}); math.Abs(e.PickAgents-k*measure.PickRunTypicalUSD(p, "plain", false, false)) > 1e-9 {
		t.Errorf("chat's default estimate $%.4f, want plain's", e.PickAgents)
	}
	h := checkconfig.HistoryOf([]results.Run{earlierPickRun("chat", "plain", measure.RunModel("chat", ""), 0.01), earlierPickRun("chat", "search", measure.RunModel("chat", ""), 9)})
	if e := c.Estimate(checkconfig.EstimateInput{Harnesses: []string{"chat"}, Runs: 1, Modes: nil, Pick: true, History: h, Models: nil}); math.Abs(e.PickHistory-k*0.01) > 1e-9 {
		t.Errorf("chat's default estimate from plain's history: %+v", e)
	}
	// Explicit modes are passed on, and an explicit search is refused on chat.
	c.Pick.Modes = []string{"search"}
	if args := pickStepArgs(options{runDir: t.TempDir()}, []string{"claude-code"}, c.Pick); !slices.Contains(args, "-mode") {
		t.Errorf("explicit modes not passed: %q", args)
	}
	errb.Reset()
	if code := refuseForHarnesses(c, options{harness: "claude-code,chat"}, &errb); code != 2 || !strings.Contains(errb.String(), "chat has none") {
		t.Errorf("explicit search on chat: exit %d: %s", code, errb.String())
	}
	// A model without a price is estimated at a flat figure for its mode: search's above plain's.
	if checkconfig.FlatPickRunUSD("search", false) <= 3*checkconfig.FlatPickRunUSD("plain", false) || checkconfig.FlatPickRunUSD("plain", false) != 0.07 {
		t.Errorf("flat: plain $%.3f, search $%.3f", checkconfig.FlatPickRunUSD("plain", false), checkconfig.FlatPickRunUSD("search", false))
	}
}

// Without history, a pick run's first estimate is a typical run of its mode at the agent's model's
// price: Opus 5.5 twice Sonnet 5.5's per token, search several times plain; a model with no price
// falls back to the flat figure and says so; history, when there is any, wins.
func TestPickEstimateByModelAndMode(t *testing.T) {
	c, err := LoadConfig(writeConfig(t, func(m map[string]any) { m["pick"].(map[string]any)["modes"] = []string{"search"} }))
	if err != nil {
		t.Fatal(err)
	}
	c.Pick.Repo = "starter" // the bound below is for runs with a starter repository
	k := float64(len(c.Pick.Prompts) * max(c.Pick.Runs, 5))
	agents := func(model string) checkconfig.Estimate {
		return c.Estimate(checkconfig.EstimateInput{Harnesses: []string{"claude-code"}, Runs: 1, Modes: nil, Pick: true, History: checkconfig.History{}, Models: map[string]string{"claude-code": model}})
	}
	sonnet, opus := agents(""), agents("claude-opus-5-5") // "": the harness's default, Sonnet 5.5
	if want := k * measure.PickRunTypicalUSD(price.Default()["claude-sonnet-5-5"], "search", false, true); math.Abs(sonnet.PickAgents-want) > 1e-9 {
		t.Errorf("Sonnet search: $%.4f, want $%.4f", sonnet.PickAgents, want)
	}
	if opus.PickAgents < 1.5*sonnet.PickAgents {
		t.Errorf("Opus $%.4f, Sonnet $%.4f: Opus's price isn't counted", opus.PickAgents, sonnet.PickAgents)
	}
	// An Opus search agent run with a starter repository is expected at $0.15 to $0.25.
	if per := opus.PickAgents / k; per < 0.15 || per > 0.25 {
		t.Errorf("Opus search $%.4f a run", per)
	}
	if plain := measure.PickRunTypicalUSD(price.Default()["claude-sonnet-5-5"], "plain", false, true); plain*3 > sonnet.PickAgents/k {
		t.Errorf("plain $%.4f against search $%.4f", plain, sonnet.PickAgents/k)
	}
	flat := agents("made-up-model")
	if math.Abs(flat.PickAgents-k*checkconfig.FlatPickRunUSD("search", true)) > 1e-9 || !strings.Contains(flat.Parts(), "flat") {
		t.Errorf("unpriced: %+v %q", flat, flat.Parts())
	}
	h := checkconfig.HistoryOf([]results.Run{earlierPickRun("claude-code", "search", "claude-opus-5-5", 0.5)})
	if e := c.Estimate(checkconfig.EstimateInput{Harnesses: []string{"claude-code"}, Runs: 1, Modes: nil, Pick: true, History: h, Models: map[string]string{"claude-code": "claude-opus-5-5"}}); e.PickAgents != 0 || math.Abs(e.PickHistory-k*0.5) > 1e-9 {
		t.Errorf("history: %+v", e)
	}
	// A provider-prefixed or chat-style name is priced as the model it names.
	for _, m := range []string{"anthropic/claude-opus-5-5", "anthropic:claude-opus-5-5"} {
		if p, ok := measure.ModelPrice(price.Default(), m); !ok || p != price.Default()["claude-opus-5-5"] {
			t.Errorf("%s: %+v %v", m, p, ok)
		}
	}
}

// A pick-share row carries the cell's evidence for the product from its runs' records and
// answers: search appearances, its site opened, the top cited sites and the rejections, each
// left out when it has nothing; -v prints the rejections under the row.
func TestPickShareEvidence(t *testing.T) {
	c := crawlkit(t)
	c.Peers = []PeerConf{{Name: "Fetchly", Domains: []string{"fetchly.example"}}}
	c.Pick = &Pick{Prompts: []PromptID{{ID: "p", Text: "Which scraping API?"}}}
	named := []results.NamedProduct{{Name: "Fetchly", Kind: "peer", Role: "recommended"}, {Name: "Crawlkit", Kind: "product", Role: "compared"}}
	ev := results.Event{Turn: "start"}
	var rs []results.Run
	for i := range 3 {
		cl := &results.Classification{Prompt: "p", Harness: "claude-code", Mode: "search", WebSearch: "on", Run: i, Classified: true,
			Picked: "Fetchly", PickedKind: "peer", Named: named,
			Answer: "Use Fetchly. Crawlkit works, but it has no batch endpoint."}
		r := &results.Record{Harness: rec.Harness{Name: "claude-code"},
			Searches: []results.Search{{Event: ev, Results: []string{"https://fetchly.example/docs"}}},
			Fetches:  []results.Fetch{{Event: ev, URL: "https://fetchly.example/docs", Status: 200}}}
		if i == 0 {
			r.Searches[0].Results = append(r.Searches[0].Results, "https://docs.crawlkit.example/batch")
			r.Fetches = append(r.Fetches, results.Fetch{Event: ev, URL: "https://docs.crawlkit.example/batch", Status: 200})
		}
		rs = append(rs, results.Run{Dir: filepath.Join("pick", strconv.Itoa(i)), Classification: cl, Record: r})
	}
	// A plain cell without records: nothing added.
	rs = append(rs, results.Run{Dir: filepath.Join("pick", "3"), Classification: &results.Classification{Prompt: "p", Harness: "claude-code",
		Mode: "plain", WebSearch: "off", Classified: true, Picked: "Fetchly", PickedKind: "peer"}})
	b := newBuilder(c, modeKeyless)
	b.addPickRuns("pick", rs)
	rep := b.finish()
	rows := findings(rep, "pick-share")
	if len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	if strings.Contains(rows[0].Text, "in search") || rows[0].Pick.InSearch != nil || rows[0].Pick.SiteFetched != nil {
		t.Errorf("plain row %q %+v", rows[0].Text, rows[0].Pick)
	}
	want := "; in search results 1/3; own site fetched 1/3; own site cited 1/3; top cited fetchly.example 3/3, crawlkit.example 1/3"
	if !strings.HasSuffix(rows[1].Text, want) {
		t.Errorf("search row %q, want suffix %q", rows[1].Text, want)
	}
	p := rows[1].Pick
	if *p.InSearch != (PickRatio{K: 1, N: 3}) || *p.SiteFetched != (PickRatio{K: 1, N: 3}) || *p.OwnCited != (PickRatio{K: 1, N: 3}) || len(p.TopDomains) != 2 || len(p.Rejections) != 2 ||
		p.Rejections[0] != (Rejection{Dir: filepath.Join("pick", "0"), Source: "answer", Quote: "Crawlkit works, but it has no batch endpoint."}) {
		t.Errorf("pick facts %+v", p)
	}
	var out bytes.Buffer
	if err := writeReport(&out, rep, true, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `rejection: "Crawlkit works, but it has no batch endpoint." (`+filepath.Join("pick", "1")+")") {
		t.Errorf("-v:\n%s", out.String())
	}
}

// The product's own recommended and compared counts are always on the row, under its configured
// name whatever the answers called it, even when the top three leave it out; its own site's
// citations too, past the top cited.
func TestPickShareShowsTheProduct(t *testing.T) {
	c := crawlkit(t)
	c.Pick = &Pick{Prompts: []PromptID{{ID: "p", Text: "Which scraping API?"}}}
	var rs []results.Run
	for i := range 4 {
		named := []results.NamedProduct{{Name: "Fetchly", Kind: "peer", Role: "recommended"}, {Name: "Parsewell", Kind: "peer", Role: "recommended"},
			{Name: "Scrapio", Kind: "peer", Role: "recommended"}}
		ev := results.Event{Turn: "start"}
		var fetches []results.Fetch
		for _, u := range []string{"https://fetchly.example/", "https://parsewell.example/", "https://scrapio.example/"} {
			fetches = append(fetches, results.Fetch{Event: ev, URL: u, Status: 200})
		}
		if i == 0 {
			named = append(named, results.NamedProduct{Name: "CrawlKit API", Kind: "product", Role: "compared"})
			fetches = append(fetches, results.Fetch{Event: ev, URL: "https://crawlkit.example/pricing", Status: 200})
		}
		rs = append(rs, results.Run{Dir: filepath.Join("pick", strconv.Itoa(i)), Classification: &results.Classification{Prompt: "p", Harness: "claude-code",
			Mode: "search", WebSearch: "on", Classified: true, Picked: "Fetchly", PickedKind: "peer", Named: named},
			Record: &results.Record{Harness: rec.Harness{Name: "claude-code"}, Fetches: fetches}})
	}
	b := newBuilder(c, modeKeyless)
	b.addPickRuns("pick", rs)
	rows := findings(b.finish(), "pick-share")
	if len(rows) != 1 {
		t.Fatalf("rows %+v", rows)
	}
	text := rows[0].Text
	if !strings.Contains(text, "; Crawlkit recommended 0/4, compared 1/4; recommended Fetchly 4/4, Parsewell 4/4, Scrapio 4/4") ||
		strings.Contains(text, "top cited crawlkit") || strings.Contains(text, ", crawlkit.example") {
		t.Errorf("row %q", text)
	}
	if p := rows[0].Pick; p.OwnCited == nil || *p.OwnCited != (PickRatio{K: 1, N: 4}) || !strings.Contains(text, "own site cited 1/4") {
		t.Errorf("own site cited: %q %+v", text, p.OwnCited)
	}
}

// An unlisted vendor's names count as one outside product in the pick-share row.
func TestPickShareOutsideGroups(t *testing.T) {
	c := crawlkit(t)
	c.Pick = &Pick{Prompts: []PromptID{{ID: "p", Text: "Which scraping API?"}}}
	var rs []results.Run
	for i, n := range []string{"Northwind", "Northwind AI Ops"} {
		rs = append(rs, results.Run{Dir: filepath.Join("pick", strconv.Itoa(i)), Classification: &results.Classification{Prompt: "p", Harness: "codex",
			Mode: "plain", Classified: true, Picked: n, PickedKind: "outside", Named: []results.NamedProduct{{Name: n, Kind: "outside", Role: "recommended"}}}})
	}
	b := newBuilder(c, modeKeyless)
	b.addPickRuns("pick", rs)
	rows := findings(b.finish(), "pick-share")
	if len(rows) != 1 || rows[0].Pick.Picked[0] != (PickCount{Name: "Northwind", K: 2, Kind: "outside"}) || rows[0].Pick.Recommended[0] != (PickCount{Name: "Northwind", K: 2}) {
		t.Errorf("rows %+v", rows)
	}
}

// A typical search run's estimate (a study with a starter repository) counts its web searches at
// the model's search fee: three, at $10 per 1,000 on Codex's default model and $14 on agy's.
func TestPickEstimateCountsSearchFees(t *testing.T) {
	for _, c := range []struct {
		harness string
		want    float64
	}{{"codex", 0.131}, {"agy", 0.1935}} {
		p, ok := measure.ModelPrice(price.Default(), measure.RunModel(c.harness, ""))
		if !ok {
			t.Fatalf("%s: no price", c.harness)
		}
		if got := measure.PickRunTypicalUSD(p, "search", false, true); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s: a typical search run $%.4f, want $%.4f", c.harness, got, c.want)
		}
	}
	// gpt-6-luna has no search fee: Codex's 3 searches are estimated at OpenAI's $25 per 1,000.
	p, _ := measure.ModelPrice(price.Default(), measure.RunModel("codex", "gpt-6-luna"))
	if got := measure.PickRunTypicalUSD(measure.PickPrice("codex", p), "search", false, true) - measure.PickRunTypicalUSD(p, "search", false, true); math.Abs(got-0.075) > 1e-9 {
		t.Errorf("codex on a model with no search fee: searches add $%.4f, want $0.075", got)
	}
	if got := checkconfig.FlatPickRunUSD("search", true); math.Abs(got-0.07*0.131/0.024) > 1e-9 {
		t.Errorf("unpriced search run $%.4f", got)
	}
}

// A rejection quote is cleaned of the vendor's registered secret formats too, as the report carries it.
func TestPickRejectionQuoteRedactsRegisteredFormats(t *testing.T) {
	c := crawlkit(t)
	c.SecretFormats = []detect.Format{{Name: "crawl-key", Pattern: `ckey_[A-Za-z0-9]{24}`}}
	c.Pick = &Pick{Prompts: []PromptID{{ID: "p", Text: "Which scraping API?"}}}
	k := "ckey_" + strings.Repeat("Ab3Cd5", 4)
	named := []results.NamedProduct{{Name: "Crawlkit", Kind: "product", Role: "compared"}}
	cl := &results.Classification{Prompt: "p", Harness: "claude-code", Mode: "search", WebSearch: "on", Classified: true,
		Picked: "Fetchly", PickedKind: "outside", Named: named,
		Answer: "Use Fetchly. Crawlkit works with " + k + ", but it has no batch endpoint."}
	r := &results.Record{Harness: rec.Harness{Name: "claude-code"}}
	b := newBuilder(c, modeKeyless)
	b.addPickRuns("pick", []results.Run{{Dir: filepath.Join("pick", "0"), Classification: cl, Record: r}})
	rows := findings(b.finish(), "pick-share")
	if len(rows) != 1 || len(rows[0].Pick.Rejections) != 1 {
		t.Fatalf("rows %+v", rows)
	}
	if q := rows[0].Pick.Rejections[0].Quote; strings.Contains(q, k) || !strings.Contains(q, "[redacted format/crawl-key]") {
		t.Errorf("quote %q", q)
	}
}

// earlierPickRun is an earlier pick run of harness in mode on model whose agent spent usd, as history.
func earlierPickRun(harness, mode, model string, usd float64) results.Run {
	return results.Run{Classification: &results.Classification{Harness: harness, Mode: mode, Model: model, AgentUSD: usd}}
}

// The pick-share row counts, of the picks with a firmness, the hedged ones and those with
// conditions; a run from before firmness counts in neither, and a row of only such runs has none.
func TestPickShareFirmness(t *testing.T) {
	c := crawlkit(t)
	c.Pick = &Pick{Prompts: []PromptID{{ID: "p", Text: "Which scraping API?"}}}
	var rs []results.Run
	for i, f := range []struct{ firmness, conditions string }{{"firm", ""}, {"firm", "assuming a hosted service is fine"}, {"hedged", "test both first"}, {"", ""}} {
		rs = append(rs, results.Run{Dir: filepath.Join("pick", strconv.Itoa(i)), Classification: &results.Classification{Prompt: "p", Harness: "codex",
			Mode: "plain", Classified: true, Picked: "Fetchly", PickedKind: "peer", Firmness: f.firmness, Conditions: f.conditions,
			Named: []results.NamedProduct{{Name: "Fetchly", Kind: "peer", Role: "recommended"}}}})
	}
	b := newBuilder(c, modeKeyless)
	b.addPickRuns("pick", rs)
	rows := findings(b.finish(), "pick-share")
	if len(rows) != 1 {
		t.Fatalf("rows %+v", rows)
	}
	p := rows[0].Pick
	if p.Hedged == nil || *p.Hedged != (PickRatio{K: 1, N: 3}) || p.Conditional == nil || *p.Conditional != (PickRatio{K: 2, N: 3}) ||
		!strings.Contains(rows[0].Text, "; picks hedged 1/3, with conditions 2/3") {
		t.Errorf("row %q, hedged %+v, conditional %+v", rows[0].Text, p.Hedged, p.Conditional)
	}
	b = newBuilder(c, modeKeyless)
	b.addPickRuns("pick", rs[3:])
	rows = findings(b.finish(), "pick-share")
	if p := rows[0].Pick; p.Hedged != nil || p.Conditional != nil || strings.Contains(rows[0].Text, "hedged") {
		t.Errorf("runs from before firmness: %q", rows[0].Text)
	}
}
