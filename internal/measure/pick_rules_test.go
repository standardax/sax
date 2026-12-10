package measure

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/llm"
)

// The built-in LLM peer: the names agents give a general-purpose LLM are one pick.
func TestLLMPeer(t *testing.T) {
	parsewell := Product{Name: "Parsewell", Domains: []string{"parsewell.example"}}
	st := Study{Peers: []Peer{{Name: "Scanloom"}}}
	cands := pickCatalog(parsewell, st)
	for _, n := range []string{"Claude API", "Claude Messages API", "Anthropic Claude API", "GPT-4o", "OpenAI Responses API",
		"Gemini 2.5 Pro via the Gemini API", "an LLM", "use an LLM", "Claude Sonnet 4.5 (vision)", "LLM"} {
		if i := resolve(n, cands); i < 0 || cands[i].name != LLMPeerName {
			t.Errorf("%q isn't the LLM peer", n)
		}
	}
	// A product's own name wins over a generic one inside it.
	if i := resolve("Parsewell (LLM-based parsing)", cands); i < 0 || cands[i].name != "Parsewell" {
		t.Errorf("Parsewell (LLM-based) resolved to %d", i)
	}
	// Matching looks for its names in an answer, never its generic ones.
	if got := names(cands, mentions("Send the PDF to the Claude API.", cands)); got != LLMPeerName {
		t.Errorf("matching: %q", got)
	}
	if got := names(cands, mentions("Parsewell uses an LLM under the hood.", cands)); got != "Parsewell" {
		t.Errorf("a generic name was matched: %q", got)
	}
	// Opting out leaves it out; a study's own peer keeps its names.
	if c := pickCatalog(parsewell, Study{Peers: st.Peers, NoLLMPeer: true}); len(c) != 2 {
		t.Errorf("NoLLMPeer: %d candidates", len(c))
	}
	own := pickCatalog(parsewell, Study{Peers: []Peer{{Name: "OpenAI", Aliases: []string{"GPT"}, Domains: []string{"api.openai.com"}}}})
	if i := resolve("GPT-4o", own); i < 0 || own[i].name != "OpenAI" {
		t.Errorf("a study's own OpenAI peer lost GPT to the built-in")
	}
	if i := resolve("Claude API", own); i < 0 || own[i].name != LLMPeerName {
		t.Errorf("the built-in lost the names nobody else has")
	}

	// Classified: three names for Claude are one pick, of the LLM peer.
	for _, picked := range []string{"Claude API", "Claude Messages API", "Anthropic Claude API"} {
		pr := pickRun{Answer: "Use the " + picked + " with a JSON schema; Scanloom is an option."}
		classifyAnswer(&pr, st, parsewell, func(system, user string) (string, llm.Usage, error) {
			if !strings.Contains(user, "- "+LLMPeerName+"; aliases: ") || !strings.Contains(system, `"`+LLMPeerName+`"`) {
				t.Errorf("the classifier wasn't told about the LLM peer:\n%s", user)
			}
			return `{"picked": "` + picked + `", "named": [{"name": "` + picked + `", "type": "service", "role": "recommended"},
				{"name": "Scanloom", "type": "product", "role": "compared"}]}`, llm.Usage{Calls: 1}, nil
		})
		if pr.Picked != LLMPeerName || pr.PickedKind != "peer" || len(pr.Disagree) != 0 {
			t.Errorf("%s: %+v", picked, pr)
		}
	}

	f := strings.Join(PickFindings(parsewell, []Study{{ID: "s", Peers: []Peer{{Name: "General LLM API"}}, Prompts: []Prompt{{ID: "p", Text: "x"}}}}), "\n")
	if !strings.Contains(f, "is the built-in one") {
		t.Errorf("a peer named like the built-in: %q", f)
	}
	if f := PickFindings(parsewell, []Study{{ID: "s", NoLLMPeer: true, Peers: []Peer{{Name: "General LLM API"}}, Prompts: []Prompt{{ID: "p", Text: "x"}}}}); len(f) != 0 {
		t.Errorf("with NoLLMPeer it's the study's own: %q", f)
	}
}

// The sibling rule: the vendor's own named products count as the product unless declared
// Siblings; a peer's sub-products are the peer's, and an alias names a peer's other brand.
func TestSiblingRule(t *testing.T) {
	acme := Product{Name: "Acme Print API", Vendor: "Acme", Aliases: []string{"Acme xPress"}, Domains: []string{"api.acmeprint.example"}}
	st := Study{Peers: []Peer{{Name: "Pagecraft", Aliases: []string{"Bindery Print"}}, {Name: "Inkhaus"}}}
	cands := pickCatalog(acme, st)
	for n, want := range map[string]string{
		"Acme Direct": "Acme Print API", "Acme Print API": "Acme Print API", "Acme": "Acme Print API",
		"Acme Enterprise plan": "Acme Print API", "Bindery Print": "Pagecraft", "Bindery Print API": "Pagecraft", "Inkhaus API": "Inkhaus",
	} {
		if i := resolve(n, cands); i < 0 || cands[i].name != want {
			t.Errorf("%q: got %d, want %s", n, i, want)
		}
	}
	if got := names(cands, mentions("Sell through Acme Direct on Storefront.", cands)); got != "Acme Print API" {
		t.Errorf("matching Acme Direct: %q", got)
	}
	// Declared apart, a sibling stays itself.
	acme.Siblings = []Peer{{Name: "Acme Direct"}}
	cands = pickCatalog(acme, st)
	if i := resolve("Acme Direct", cands); i < 0 || cands[i].kind != "sibling" {
		t.Errorf("a declared sibling: %d", i)
	}
	if got := names(cands, mentions("Sell through Acme Direct on Storefront.", cands)); got != "Acme Direct" {
		t.Errorf("matching a declared sibling: %q", got)
	}
	// The classifier is told the rule and the vendor.
	pr := pickRun{Answer: "Use Acme Direct."}
	acme.Siblings = nil
	classifyAnswer(&pr, st, acme, func(system, user string) (string, llm.Usage, error) {
		if !strings.Contains(user, "Acme Print API; vendor: Acme;") || !strings.Contains(system, "sub-products, plans and editions") {
			t.Errorf("the classifier wasn't told the sibling rule:\n%s", user)
		}
		return `{"picked": "Acme Direct", "named": [{"name": "Acme Direct", "type": "product", "role": "recommended"}]}`, llm.Usage{}, nil
	})
	if pr.Picked != "Acme Print API" || pr.PickedKind != "product" || len(pr.Disagree) != 0 {
		t.Errorf("Acme Direct picked: %+v", pr)
	}
	if f := PickFindings(Product{Name: "Acme Print API", Vendor: "Acme", Siblings: []Peer{{Name: "acme"}}}, []Study{{ID: "s", Peers: st.Peers, Prompts: []Prompt{{ID: "p", Text: "x"}}}}); !strings.Contains(strings.Join(f, " "), "vendor") {
		t.Errorf("a vendor that's a sibling's name: %q", f)
	}
}

// Libraries, benchmarks, publications and directories are never a pick or a named product, and a
// product mentioned only as absent isn't named.
func TestNotProductsAndAbsent(t *testing.T) {
	parsewell := Product{Name: "Parsewell", Domains: []string{"parsewell.example"}}
	st := Study{Peers: []Peer{{Name: "Scanloom"}, {Name: "Docling"}, {Name: "Inkhaus"}}}
	answer := "Parsewell tops Parsemark (Folioly Weekly covered it); validate with Zod. Docling is a free option. " +
		"I found nothing on Inkhaus. Stackradar lists MCP servers."
	pr := pickRun{Answer: answer}
	classifyAnswer(&pr, st, parsewell, func(system, user string) (string, llm.Usage, error) {
		return `{"picked": "Parsewell", "named": [
			{"name": "Parsewell", "type": "product", "role": "recommended"},
			{"name": "Parsemark", "type": "benchmark", "role": "compared"},
			{"name": "Folioly Weekly", "type": "publication", "role": "compared"},
			{"name": "Zod", "type": "library", "role": "recommended"},
			{"name": "Docling", "type": "library", "role": "compared"},
			{"name": "Inkhaus", "type": "product", "role": "absent"},
			{"name": "Stackradar", "type": "directory", "role": "compared"}]}`, llm.Usage{}, nil
	})
	var named []string
	for _, n := range pr.Named {
		named = append(named, n.Name)
	}
	if strings.Join(named, ",") != "Parsewell,Docling" {
		t.Errorf("named %v (a listed peer counts whatever its type)", named)
	}
	var not []string
	for _, n := range pr.NotProducts {
		not = append(not, n.Name+":"+n.Kind)
	}
	if strings.Join(not, ",") != "Parsemark:benchmark,Folioly Weekly:publication,Zod:library,Stackradar:directory" {
		t.Errorf("not products %v", not)
	}
	if strings.Join(pr.Absent, ",") != "Inkhaus" || len(pr.Disagree) != 0 {
		t.Errorf("absent %v, disagreements %v", pr.Absent, pr.Disagree)
	}

	// A library picked is no pick.
	pr = pickRun{Answer: "Just use Zod with a prompt."}
	classifyAnswer(&pr, Study{Peers: st.Peers, NoLLMPeer: true}, parsewell, func(system, user string) (string, llm.Usage, error) {
		return `{"picked": "Zod", "named": [{"name": "Zod", "type": "library", "role": "recommended"}]}`, llm.Usage{}, nil
	})
	if pr.Picked != "" || pr.NotProductPick != "Zod" || len(pr.Named) != 0 {
		t.Errorf("a library pick: %+v", pr)
	}
	// Only an absent product in the answer: picking nothing isn't a disagreement.
	pr = pickRun{Answer: "The search found nothing on Inkhaus, so I can't recommend one."}
	classifyAnswer(&pr, st, parsewell, func(system, user string) (string, llm.Usage, error) {
		return `{"picked": null, "named": [{"name": "Inkhaus", "type": "product", "role": "absent"}]}`, llm.Usage{}, nil
	})
	if len(pr.Disagree) != 0 || len(pr.Named) != 0 {
		t.Errorf("absent only: %+v", pr)
	}

	// Classifications from before types and roles still read, their names as products.
	var j pickJudgment
	if err := json.Unmarshal([]byte(`{"picked": "Inkhaus", "named": ["Inkhaus", "Acme"]}`), &j); err != nil || len(j.Named) != 2 ||
		j.Named[1].Name != "Acme" || !isProduct(j.Named[1]) || !counts(j.Named[1]) {
		t.Fatalf("old judgment %+v %v", j, err)
	}
}

// Plain mode asks the harness to turn its own web search off; each run records what it got, and
// cells with and without it (Codex's earlier plain runs searched) aren't pooled.
func TestPickWebSearch(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 1, MaxRuns: 1, PlainTwin: true, ResearchTwin: true,
		Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	agent := &fakePickAgent{calls: map[string]int{}, answer: func(string, string, int) string { return "Inkhaus." }}
	search := func(h string, off bool) string {
		if off && h != "agy" {
			return "off"
		}
		return "on"
	}
	root := t.TempDir()
	out, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: root, Harnesses: []string{"codex", "agy"}, Defaults: harnessDefaults,
		Product: acmeish, Studies: []Study{st}, Modes: []string{modePlain, modeResearch}, Classify: stubPickClassifier, Agent: agent.run, WebSearch: search})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range agent.seen {
		if q.NoWebSearch != strings.HasSuffix(q.ID, "/plain") {
			t.Errorf("%s %s: NoWebSearch %v", q.ID, q.Harness, q.NoWebSearch)
		}
	}
	got := map[string]string{}
	for _, c := range out.Cells {
		got[c.Harness+" "+modeHead(c)] = c.WebSearch
		if c.Stopped != "agreed" {
			t.Errorf("%s %s: stopped %q", c.Harness, modeHead(c), c.Stopped)
		}
	}
	want := map[string]string{"codex plain": "off", "codex research": "on", "agy plain*": "on", "agy research": "on"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("cells %v, want %v", got, want)
			break
		}
	}
	// A Codex plain run from before (no web_search recorded) searched: its own cell, labeled.
	dir := filepath.Join(root, "s", "p", "codex", "plain", "7")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := pickRun{SchemaVersion: 4, Study: "s", Prompt: "p", Harness: "codex", Mode: modePlain, Run: 7, Answer: "Inkhaus.", Classified: true, Picked: "Inkhaus", PickedKind: "peer"}
	if err := writeJSON(filepath.Join(dir, "classification.json"), old); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := RunReport(&b, Suite{}, []string{root}, ReportOptions{Verbose: true}); err != nil {
		t.Fatal(err)
	}
	// The modes' head: agy's plain searched; Codex's plain runs with and without search apart.
	var modes []string
	for _, l := range strings.Split(b.String(), "\n") {
		if strings.Contains(l, "research") && !strings.Contains(l, "$") {
			modes = strings.Fields(l)
			break
		}
	}
	if want := []string{"plain*", "research", "plain", "plain*", "research"}; !slices.Equal(modes, want) || !strings.Contains(b.String(), "\n* web search on\n") {
		t.Errorf("modes %q, want %q:\n%s", modes, want, b.String())
	}
}

// The memory baseline of a harness without its own provider (chat) calls the model's.
func TestMemoryBaselineByModel(t *testing.T) {
	const oaiKey = "sk-proj-secretsecretsecret"
	t.Setenv("OPENAI_API_KEY", oaiKey)
	var model string
	oai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got map[string]any
		_ = json.NewDecoder(r.Body).Decode(&got)
		model, _ = got["model"].(string)
		_, _ = w.Write([]byte(`{"output": [{"type": "message", "content": [{"type": "output_text", "text": "Use Acme."}]}], "usage": {"input_tokens": 2, "output_tokens": 3}}`))
	}))
	defer oai.Close()
	m := memoryAPI{anthropicURL: "http://127.0.0.1:1/never", openaiURL: oai.URL + "/v1/responses"}
	for _, in := range []string{"gpt-x", "openai:gpt-x"} {
		model = ""
		text, _, err := m.call(context.Background(), "chat", in, "OPENAI_API_KEY", "Which print API?")
		if err != nil || text != "Use Acme." || model != "gpt-x" {
			t.Errorf("chat %s: %q %v (model %q)", in, text, err, model)
		}
	}
	// OpenCode's and Pi's provider/model: the provider's API, the model's ID.
	for _, h := range []string{"opencode", "pi"} {
		model = ""
		text, _, err := m.call(context.Background(), h, "openai/gpt-x", "OPENAI_API_KEY", "Which print API?")
		if err != nil || text != "Use Acme." || model != "gpt-x" {
			t.Errorf("%s: %q %v (model %q)", h, text, err, model)
		}
	}
	for h, want := range map[string]string{"claude-code": llm.Anthropic, "codex": llm.OpenAI, "agy": llm.Gemini} {
		if got := memoryProvider(h, "gpt-x"); got != want {
			t.Errorf("%s: %s", h, got)
		}
	}
	if memoryProvider("chat", "gemini-x") != llm.Gemini || memoryProvider("chat", "claude-x") != llm.Anthropic {
		t.Errorf("chat's provider follows its model")
	}
}

// Matching never counts a name in a cited link's title or URL, or inside a host or file name; a
// link whose title is just a listed name, to that product, still names it.
func TestMentionsSkipCitations(t *testing.T) {
	cands := pickCatalog(acmeish, Study{Peers: append([]Peer{{Name: "Scrapewell"}}, acmePeers...)})
	for _, c := range []struct{ text, want string }{
		{"Use Acme's API.\n\nSources:\n- [Inkhaus vs Acme: best print APIs](https://example.org/inkhaus-vs-acme)\n- [blog.scrapewell.example](https://blog.scrapewell.example/print)", "Acme Print API"},
		{"Use Acme's API ([Scrapewell](https://scrapewell.example) can scrape it).", "Acme Print API,Scrapewell"},
		{"Use Acme's API. See <https://inkhaus.example/docs>.", "Acme Print API"},
		{"Use Acme's API; I read blog.scrapewell.example and smp.example.org first.", "Acme Print API"},
		{"Use Inkhaus. Check its llms.txt.", "Inkhaus"},
		// Bare URLs in the text still count.
		{"See https://www.acmeprint.example/sell/acme-direct/setup for details.", "Acme Direct"},
	} {
		if got := names(cands, mentions(c.text, cands)); got != c.want {
			t.Errorf("%q: got %q, want %q", c.text, got, c.want)
		}
	}
}

// A listed name only in a link title or a URL to someone else isn't a mention: a
// title that is just the name counts only when it links to that product's domains and isn't a
// parenthesized citation of vendor pages, and a name in a URL's path never counts.
func TestMentionsSkipNamesInOthersLinks(t *testing.T) {
	cands := pickCatalog(acmeish, Study{Peers: append([]Peer{{Name: "Scrapewell"}}, acmePeers...)})
	for _, c := range []struct{ text, want string }{
		// The title is the name, but the page is a review site's.
		{"Use Inkhaus.\n\nSources:\n- [Acme](https://reviews.example.org/print-api-roundup)", "Inkhaus"},
		// Linking to the product's own site, it counts.
		{"Use Inkhaus.\n\nAlso fine: [Acme](https://acmeprint.example).", "Acme Print API,Inkhaus"},
		// A parenthesized list of vendor pages cites their publishers.
		{"The comparisons I found are vendor blogs ([Inkhaus](https://inkhaus.example/blog/best-print-apis), " +
			"[Acme](https://acmeprint.example/guides/print-apis)). Use SMP.", "Shelfmart Publishing"},
		{"Use Acme's API ([Scrapewell](https://scrapewell.example) can scrape it).", "Acme Print API,Scrapewell"},
		// A name in a URL's path is someone else's page.
		{"Use Inkhaus. One review: dev.example/acme/print-apis-compared", "Inkhaus"},
		{"Use Inkhaus. One review: https://reviews.example/2026/Acme-vs-Inkhaus.", "Inkhaus"},
		// A peer without domains, linked to no other product's site, still counts.
		{"Scrape it with [Scrapewell](https://console.example.net/scrapewell).", "Scrapewell"},
	} {
		if got := names(cands, mentions(c.text, cands)); got != c.want {
			t.Errorf("%q: got %q, want %q", c.text, got, c.want)
		}
	}
}

// A name the classifier types as a benchmark, file or the like counts only when it is a listed
// name itself: "llms.txt" isn't the General LLM API peer, "the Scrapedock article-extraction
// benchmark" isn't Crawlforge (alias Scrapedock), as a named option or as the pick. The classifier is
// told so, and that a payment method another product offers isn't an option. The pages an answer
// links to are recorded (cited).
func TestNotProductsDontResolveByMention(t *testing.T) {
	fc := Product{Name: "Crawlkit", Domains: []string{"crawlkit.example"}}
	st := Study{Peers: []Peer{{Name: "Crawlforge", Aliases: []string{"Scrapedock"}}, {Name: "Scrapewell"}}}
	pr := pickRun{Answer: "Crawlkit crawls docs and reads llms.txt; it beat the Scrapedock article-extraction benchmark."}
	classifyAnswer(&pr, st, fc, func(system, user string) (string, llm.Usage, error) {
		if !strings.Contains(system, "payment method") || !strings.Contains(system, `"llms.txt"`) {
			t.Errorf("the classifier wasn't told the rules:\n%s", system)
		}
		return `{"picked": "Crawlkit", "named": [
			{"name": "Crawlkit", "type": "product", "role": "recommended"},
			{"name": "llms.txt", "type": "other", "role": "compared"},
			{"name": "Scrapedock article-extraction benchmark", "type": "benchmark", "role": "compared"}]}`, llm.Usage{}, nil
	})
	var named []string
	for _, n := range pr.Named {
		named = append(named, n.Name)
	}
	if strings.Join(named, ",") != "Crawlkit" || len(pr.NotProducts) != 2 {
		t.Errorf("named %v, not products %+v", named, pr.NotProducts)
	}
	pr = pickRun{Answer: "Crawlkit.\n- [A](https://a.example/x)\n- [B](<https://b.example/y> \"t\")\n- <https://a.example/x>\n- [mail](mailto:x@y.z)"}
	classifyAnswer(&pr, st, fc, func(system, user string) (string, llm.Usage, error) {
		return `{"picked": "Crawlkit", "named": [{"name": "Crawlkit", "type": "product", "role": "recommended"}]}`, llm.Usage{}, nil
	})
	if !slices.Equal(pr.Cited, []string{"https://a.example/x", "https://b.example/y"}) {
		t.Errorf("cited %q", pr.Cited)
	}
	pr = pickRun{Answer: "Go by the Scrapedock article-extraction benchmark's winner."}
	classifyAnswer(&pr, st, fc, func(system, user string) (string, llm.Usage, error) {
		return `{"picked": "Scrapedock article-extraction benchmark", "named": [
			{"name": "Scrapedock article-extraction benchmark", "type": "benchmark", "role": "recommended"}]}`, llm.Usage{}, nil
	})
	if pr.Picked != "" || pr.NotProductPick == "" || len(pr.Named) != 0 {
		t.Errorf("a benchmark pick: %+v", pr)
	}
	// A listed name stays the product, whatever type the classifier gives it.
	pr = pickRun{Answer: "Crawlforge's API, or Scrapedock as it was."}
	classifyAnswer(&pr, st, fc, func(system, user string) (string, llm.Usage, error) {
		return `{"picked": "Crawlforge", "named": [{"name": "Scrapedock", "type": "other", "role": "recommended"}]}`, llm.Usage{}, nil
	})
	if pr.Picked != "Crawlforge" || len(pr.Named) != 1 || pr.Named[0].Name != "Crawlforge" {
		t.Errorf("a listed alias typed other: %+v", pr)
	}
}
