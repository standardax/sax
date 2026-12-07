package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/results"
)

// pick.modes picks the modes (search among them), refusing an empty or repeated list, memory and
// a research flag it contradicts; without it, research adds the research twin as before.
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
		{"research left out", "pick.research is true", func(m map[string]any) {
			pick(m)["research"] = true
			pick(m)["modes"] = []string{"search"}
		}},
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
	if !ps.SearchTwin || ps.ResearchTwin || !slices.Equal(c.Pick.pickModes(), []string{"plain", "search"}) {
		t.Errorf("study %+v", ps)
	}
	if est := c.estimate([]string{"claude-code"}, 1, nil, true, history{}, 0); est.pickRuns != len(c.Pick.Prompts)*5*2 {
		t.Errorf("estimate %+v: two modes' runs", est)
	}
	c.Pick.Modes, c.Pick.Research = nil, true
	if !slices.Equal(c.Pick.pickModes(), []string{"plain", "research"}) {
		t.Errorf("research alone: %v", c.Pick.pickModes())
	}
	// Search with a harness that has no web search of its own is refused before the probe.
	c.Pick.Modes = []string{"search"}
	var errb bytes.Buffer
	if code := refuseBeforeProbe(c, options{harness: "claude-code,chat"}, &errb); code != 2 || !strings.Contains(errb.String(), "chat has none") {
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
	if want := "p · agy (plain, search on): picked Crawlkit in 0/3; top pick Fetchly (3/3); recommended Fetchly 3/3"; rows[0].Text != want {
		t.Errorf("plain row %q, want %q", rows[0].Text, want)
	}
	if want := "p · agy (search): picked Crawlkit in 0/3; top pick none (3/3); recommended Fetchly 3/3, Parsewell 3/3; compared Crawlkit 3/3"; rows[1].Text != want {
		t.Errorf("search row %q, want %q", rows[1].Text, want)
	}
	p := rows[1].Pick
	if p == nil || p.Mode != "search" || p.WebSearch != "on" || p.Classified != 3 || p.Picked[0] != (PickCount{"none", 3}) ||
		len(p.Recommended) != 2 || p.Compared[0] != (PickCount{"Crawlkit", 3}) {
		t.Errorf("pick facts %+v", p)
	}
}

// pick.followup asks the follow-up turn, and the estimate counts a run twice for it.
func TestPickFollowupConfig(t *testing.T) {
	c, err := LoadConfig(writeConfig(t, func(m map[string]any) { m["pick"].(map[string]any)["followup"] = true }))
	if err != nil {
		t.Fatal(err)
	}
	if !c.pickStudy(".", ".").Followup {
		t.Error("the study has no follow-up")
	}
	with := c.estimate([]string{"claude-code"}, 1, nil, true, history{}, 0.01).total()
	c.Pick.Followup = false
	if without := c.estimate([]string{"claude-code"}, 1, nil, true, history{}, 0.01).total(); with != 2*without {
		t.Errorf("estimate %v with the follow-up, %v without", with, without)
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
	want := "; in search results 1/3; own site fetched 1/3; top cited fetchly.example 3/3, crawlkit.example 1/3"
	if !strings.HasSuffix(rows[1].Text, want) {
		t.Errorf("search row %q, want suffix %q", rows[1].Text, want)
	}
	p := rows[1].Pick
	if *p.InSearch != (PickRatio{1, 3}) || *p.SiteFetched != (PickRatio{1, 3}) || len(p.TopDomains) != 2 || len(p.Rejections) != 2 ||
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
	if len(rows) != 1 || rows[0].Pick.Picked[0] != (PickCount{"Northwind", 2}) || rows[0].Pick.Recommended[0] != (PickCount{"Northwind", 2}) {
		t.Errorf("rows %+v", rows)
	}
}
