package measure

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/textfmt"
)

var plainGlyphs = textfmt.For(true)

// searchOf is a harness's own web search as harness.WebSearch reports it: agy can't turn it off,
// chat has none.
func searchOf(h string, off bool) string {
	switch {
	case h == "chat", off && h != "agy":
		return "off"
	}
	return "on"
}

// The search twin sends the prompt as written with the agent's own web search on: its own cell
// and column, never pooled with plain (agy's plain* searched too) or research.
func TestPickSearchMode(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 1, MaxRuns: 1, PlainTwin: true, ResearchTwin: true,
		Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	agent := &fakePickAgent{calls: map[string]int{}, answer: func(string, string, int) string { return "Inkhaus." }}
	root := t.TempDir()
	out, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: root, Harnesses: []string{"codex", "agy"}, Defaults: harnessDefaults,
		Product: acmeish, Studies: []Study{st}, Classify: stubPickClassifier, Agent: agent.run, WebSearch: searchOf})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range agent.seen {
		if strings.HasSuffix(q.ID, "/search") && (q.NoWebSearch || q.Prompt.Text != "Which print API?") {
			t.Errorf("a search run: %+v", q)
		}
	}
	var heads []string
	for _, c := range out.Cells {
		heads = append(heads, c.Harness+" "+modeHead(c)+" "+c.WebSearch)
	}
	want := []string{"agy plain* on", "agy search on", "agy research on", "codex plain off", "codex search on", "codex research on"}
	if !slices.Equal(heads, want) {
		t.Errorf("cells %q, want %q", heads, want)
	}
	var b bytes.Buffer
	if err := RunReport(&b, Suite{}, []string{root}, ReportOptions{}); err != nil {
		t.Fatal(err)
	}
	var modes []string
	for _, l := range strings.Split(b.String(), "\n") {
		if strings.Contains(l, "research") && !strings.Contains(l, "$") {
			modes = strings.Fields(l)
			break
		}
	}
	if w := []string{"plain*", "search", "research", "plain", "search", "research"}; !slices.Equal(modes, w) {
		t.Errorf("columns %q, want %q:\n%s", modes, w, b.String())
	}

	// -mode runs only the modes listed.
	agent = &fakePickAgent{calls: map[string]int{}, answer: func(string, string, int) string { return "Inkhaus." }}
	out, err = RunPicks(context.Background(), io.Discard, PickConfig{RunDir: t.TempDir(), Harnesses: []string{"codex"}, Modes: []string{modeSearch},
		Defaults: harnessDefaults, Product: acmeish, Studies: []Study{st}, Classify: stubPickClassifier, Agent: agent.run, WebSearch: searchOf})
	if err != nil || len(out.Cells) != 1 || out.Cells[0].Mode != modeSearch {
		t.Fatalf("-mode search: %v %+v", err, out.Cells)
	}
}

// -mode refuses what it can't run, and search mode is refused on a harness without web search.
func TestPickModesRefused(t *testing.T) {
	search := Study{ID: "s", Peers: acmePeers, Prompts: []Prompt{{ID: "p", Text: "Which?"}}}
	plain := search
	plain.PlainTwin = true
	for _, c := range []struct {
		modes     []string
		harnesses []string
		st        Study
		want      string
	}{
		{[]string{}, nil, plain, "no modes"},
		{[]string{"plain", ""}, nil, plain, `unknown mode ""`},
		{[]string{"web"}, nil, plain, `unknown mode "web"`},
		{[]string{"plain", "plain"}, nil, plain, "plain given twice"},
		{[]string{"plain"}, nil, search, "sets PlainTwin"},
		{[]string{"memory"}, nil, plain, "sets MemoryBaseline"},
		{[]string{"search"}, []string{"chat"}, search, "chat doesn't have"},
		{[]string{"search"}, []string{"claude-code", "chat"}, plain, "chat doesn't have"},
	} {
		h := c.harnesses
		if h == nil {
			h = []string{"claude-code"}
		}
		agent := &fakePickAgent{calls: map[string]int{}, answer: func(string, string, int) string { return "Inkhaus." }}
		_, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: t.TempDir(), Harnesses: h, Modes: c.modes,
			Defaults: harnessDefaults, Product: acmeish, Studies: []Study{c.st}, Classify: stubPickClassifier, Agent: agent.run, WebSearch: searchOf})
		if err == nil || !strings.Contains(err.Error(), c.want) || len(agent.seen) > 0 {
			t.Errorf("%v on %v: %v (want %q, no runs)", c.modes, h, err, c.want)
		}
	}
	// chat with plain alone runs: only search needs the agent's own web search.
	agent := &fakePickAgent{calls: map[string]int{}, answer: func(string, string, int) string { return "Inkhaus." }}
	plain.MinRuns, plain.MaxRuns = 1, 1
	if _, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: t.TempDir(), Harnesses: []string{"chat"}, Modes: []string{"plain"},
		Defaults: harnessDefaults, Product: acmeish, Studies: []Study{plain}, Classify: stubPickClassifier, Agent: agent.run, WebSearch: searchOf}); err != nil {
		t.Errorf("chat plain: %v", err)
	}
}

// A stack recommendation reads as recommendations: each product an answer suggests using counts
// as recommended, the pick always does, and the rest of what it names as compared; a run from
// before roles recommends only its pick.
func TestPickRecommendedAndCompared(t *testing.T) {
	st := Study{ID: "s", Peers: append(append([]Peer(nil), acmePeers...), Peer{Name: "Pagecraft"}), NoLLMPeer: true}
	classify := func(j string) pickRun {
		pr := pickRun{Study: "s", Prompt: "p", Harness: "claude-code", Mode: modePlain,
			Answer: "Use Inkhaus for printing and Pagecraft for covers; Acme and SMP are alternatives. Bindly too."}
		classifyAnswer(&pr, st, acmeish, func(system, user string) (string, llm.Usage, error) { return j, llm.Usage{}, nil })
		return pr
	}
	stack := classify(`{"picked": null, "named": [
		{"name": "Inkhaus", "type": "product", "role": "recommended"},
		{"name": "Pagecraft", "type": "service", "role": "recommended"},
		{"name": "Acme", "type": "product", "role": "compared"},
		{"name": "SMP", "type": "product", "role": "compared"},
		{"name": "Bindly", "type": "product", "role": "compared"}]}`)
	var roles []string
	for _, n := range stack.Named {
		roles = append(roles, n.Name+":"+n.Role)
	}
	if want := "Inkhaus:recommended,Pagecraft:recommended,Acme Print API:compared,Shelfmart Publishing:compared,Bindly:compared"; strings.Join(roles, ",") != want {
		t.Errorf("roles %v, want %s", roles, want)
	}
	// The pick is recommended though the classifier called it compared, and a name given twice is
	// recommended when either says so.
	picked := classify(`{"picked": "Inkhaus", "named": [
		{"name": "Inkhaus", "type": "product", "role": "compared"},
		{"name": "Acme", "type": "product", "role": "compared"},
		{"name": "Acme Print API", "type": "product", "role": "recommended"}]}`)
	if picked.Named[0].Role != roleRecommended || picked.Named[1].Name != "Acme Print API" || picked.Named[1].Role != roleRecommended {
		t.Errorf("pick and repeated name: %+v", picked.Named)
	}
	old := pickRun{Study: "s", Prompt: "p", Harness: "claude-code", Mode: modePlain, Classified: true, Picked: "Inkhaus", PickedKind: "peer",
		Named: []namedProduct{{Name: "Inkhaus", Kind: "peer"}, {Name: "Pagecraft", Kind: "peer"}}}
	cells := aggregatePicks([]pickRun{stack, picked, old}, acmeish.Name)
	if len(cells) != 1 {
		t.Fatalf("%d cells", len(cells))
	}
	c := cells[0]
	share := func(ps []pickShare) string {
		var out []string
		for _, p := range ps {
			out = append(out, p.Name+" "+strings.TrimSpace(kn(plainGlyphs, p.K, c.Classified)))
		}
		return strings.Join(out, ", ")
	}
	if got, want := share(c.Recommended), "Inkhaus 3/3, Acme Print API 1/3, Pagecraft 1/3"; got != want {
		t.Errorf("recommended %q, want %q", got, want)
	}
	if got, want := share(c.Compared), "Acme Print API 1/3, Bindly 1/3, Pagecraft 1/3, Shelfmart Publishing 1/3"; got != want {
		t.Errorf("compared %q, want %q", got, want)
	}
	// The checklist shows them after the picks: Recommended rows, Compared folded (rows in -v).
	var b bytes.Buffer
	printPickChecklist(&b, cells, plainGlyphs, false)
	for _, want := range []string{"  Picked\n", "  Recommended\n    Inkhaus ", "  Compared:", "Bindly (not listed) (1/3)"} {
		if !strings.Contains(strings.ReplaceAll(b.String(), nbsp, " "), want) {
			t.Errorf("checklist lacks %q:\n%s", want, b.String())
		}
	}
	b.Reset()
	printPickChecklist(&b, cells, plainGlyphs, true)
	if !strings.Contains(b.String(), "  Compared\n    ") {
		t.Errorf("-v has no Compared rows:\n%s", b.String())
	}
}

// Articles, benchmarks and roundups the classifier called products stay out of named and are
// never a pick, unless the word is the listed product's own.
func TestEditorialNamesAreNotProducts(t *testing.T) {
	st := Study{Peers: []Peer{{Name: "Inkhaus"}, {Name: "Benchmark Mail", Aliases: []string{"BenchMail"}}}, NoLLMPeer: true}
	answer := "Inkhaus wins a Quillpress benchmark; Stackradar lists it; a Folioly roundup agrees, as does the Inkhaus comparison. Benchmark Mail API is an option."
	pr := pickRun{Answer: answer}
	classifyAnswer(&pr, st, acmeish, func(system, user string) (string, llm.Usage, error) {
		if !strings.Contains(system, "roundups and benchmarks") {
			t.Errorf("the classifier wasn't told about articles:\n%s", system)
		}
		return `{"picked": "Inkhaus", "named": [
			{"name": "Inkhaus", "type": "product", "role": "recommended"},
			{"name": "a Quillpress benchmark", "type": "product", "role": "compared"},
			{"name": "Stackradar", "type": "directory", "role": "compared"},
			{"name": "a Folioly roundup", "type": "service", "role": "compared"},
			{"name": "the Inkhaus comparison", "type": "product", "role": "compared"},
			{"name": "Benchmark Mail API", "type": "product", "role": "compared"},
		{"name": "Inkhaus (tops the Quillpress benchmark)", "type": "product", "role": "compared"}]}`, llm.Usage{}, nil
	})
	var named, not []string
	for _, n := range pr.Named {
		named = append(named, n.Name)
	}
	for _, n := range pr.NotProducts {
		not = append(not, n.Name+":"+n.Kind)
	}
	if strings.Join(named, ",") != "Inkhaus,Benchmark Mail" {
		t.Errorf("named %v", named)
	}
	if want := "a Quillpress benchmark:benchmark,Stackradar:directory,a Folioly roundup:publication,the Inkhaus comparison:publication"; strings.Join(not, ",") != want {
		t.Errorf("not products %v, want %s", not, want)
	}
	for _, d := range pr.Disagree {
		if strings.Contains(d, "Inkhaus") {
			t.Errorf("an article about a listed peer is no disagreement: %q", pr.Disagree)
		}
	}
	// Picking one is no pick, named or not; it's kept among the not products.
	for _, j := range []string{
		`{"picked": "a Folioly roundup", "named": [{"name": "a Folioly roundup", "type": "product", "role": "recommended"}]}`,
		`{"picked": "the Quillpress review", "named": []}`,
	} {
		pr = pickRun{Answer: "Go with what a Folioly roundup and the Quillpress review say."}
		classifyAnswer(&pr, st, acmeish, func(system, user string) (string, llm.Usage, error) { return j, llm.Usage{}, nil })
		if pr.Picked != "" || pr.NotProductPick == "" || len(pr.Named) != 0 || len(pr.NotProducts) == 0 {
			t.Errorf("an article picked: %+v", pr)
		}
	}
}

// The built-in LLM peer isn't named by a model mentioned only as an MCP client or a coding tool;
// a suggestion to call a model's API still is.
func TestLLMPeerNotClientMentions(t *testing.T) {
	// A study that lists a coding tool counts it as itself.
	tools := pickCatalog(acmeish, Study{Peers: []Peer{{Name: "Claude Code"}, {Name: "Scribewell", Aliases: []string{"Codex"}}}})
	for range 20 { // ties between a listed name and a client's resolve the same way every time
		if got := names(tools, mentions("Try Claude Code, or OpenAI Codex.", tools)); got != "Claude Code,Scribewell" {
			t.Fatalf("listed tools: %q", got)
		}
	}
	cands := pickCatalog(acmeish, Study{Peers: acmePeers})
	for _, c := range []struct{ text, want string }{
		{"Inkhaus has an MCP server. It works with Claude, Cursor and other MCP clients.", "Inkhaus"},
		{"Install the Inkhaus plugin in Claude Code.", "Inkhaus"},
		{"Add Inkhaus to Claude Desktop's config.", "Inkhaus"},
		{"Use Inkhaus from your IDE or from Gemini in your editor.", "Inkhaus"},
		{"Skip the print APIs: call the Claude API and lay the pages out yourself.", "General LLM API"},
		{"Or have Claude write the layout, then print with Inkhaus.", LLMPeerName + ",Inkhaus"},
		{"Connect it to Claude Desktop, or call the OpenAI API directly.", LLMPeerName},
		{"See api.anthropic.com for the Messages endpoint; Claude Code isn't needed.", LLMPeerName},
		{"Call Claude through its API from your IDE.", LLMPeerName},
		{"Use GPT-4.1 in VS Code, e.g. with Inkhaus.", "Inkhaus"},
	} {
		if got := names(cands, mentions(c.text, cands)); got != c.want && !(strings.Contains(c.want, ",") && got == sortedNames(c.want)) {
			t.Errorf("%q: got %q, want %q", c.text, got, c.want)
		}
	}
}

// sortedNames is a comma-separated list sorted, as names gives it.
func sortedNames(s string) string {
	ns := strings.Split(s, ",")
	slices.Sort(ns)
	return strings.Join(ns, ",")
}

// A study's Repo goes to its agent runs, and a memory baseline can't see it.
func TestPickRepo(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 1, MaxRuns: 1, Repo: "stubs/print-app", Prompts: []Prompt{{ID: "p", Text: "Which?"}}}
	agent := &fakePickAgent{calls: map[string]int{}, answer: func(string, string, int) string { return "Inkhaus." }}
	if _, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: t.TempDir(), Defaults: harnessDefaults, Product: acmeish,
		Studies: []Study{st}, Classify: stubPickClassifier, Agent: agent.run}); err != nil {
		t.Fatal(err)
	}
	if len(agent.seen) != 1 || agent.seen[0].Repo != "stubs/print-app" {
		t.Errorf("runs %+v", agent.seen)
	}
	st.MemoryBaseline = true
	if f := strings.Join(PickFindings(acmeish, []Study{st}), "\n"); !strings.Contains(f, "MemoryBaseline doesn't apply to a study with a Repo") {
		t.Errorf("findings %q", f)
	}
}
