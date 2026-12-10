package measure

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/standardax/sax/internal/detect"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/textfmt"
)

// The evidence's product: Acme Print, its sibling Acme Direct under the vendor's host, and a peer.
var evProduct = Product{Name: "Acme Print", Vendor: "Acme", Domains: []string{"acmeprint.example"},
	Siblings: []Peer{{Name: "Acme Direct", Domains: []string{"acmeprint.example/direct"}}}}

var evStudy = Study{ID: "books", Peers: []Peer{{Name: "Inkhaus", Domains: []string{"inkhaus.example"}}}}

func evRun(dir string, run int, mode string, picked, kind string, named ...namedProduct) pickRun {
	return pickRun{Dir: dir, Study: "books", Prompt: "p", Harness: "codex", Mode: mode, Run: run, Classified: true,
		Picked: picked, PickedKind: kind, Named: named}
}

func search(results []string, hits []rec.SearchHit, domains ...string) rec.Search {
	return rec.Search{Event: rec.Event{Turn: "start"}, Results: results, Hits: hits, Domains: domains}
}

// A search shows the product by a result URL on its domains or a title naming it; a sibling's
// path under the vendor's host, a host-only entry its URLs already cover and the follow-up's
// searches don't; runs that didn't search, memory runs and runs without a record count in no n.
func TestEvidenceSearchAndSite(t *testing.T) {
	inkhaus := namedProduct{Name: "Inkhaus", Kind: "peer"}
	runs := []pickRun{
		evRun("a", 0, modeResearch, "Inkhaus", "peer", inkhaus),
		evRun("b", 1, modeResearch, "Inkhaus", "peer", inkhaus),
		evRun("c", 2, modeResearch, "Inkhaus", "peer", inkhaus),
		evRun("d", 3, modeResearch, "Inkhaus", "peer", inkhaus),
		evRun("e", 4, modeResearch, "Inkhaus", "peer", inkhaus), // no record
		evRun("f", 5, modeMemory, "Inkhaus", "peer", inkhaus),
	}
	webs := map[string]*pickWeb{
		// A sibling's page, its host also listed alone: not the product.
		"a": webOf("codex", []rec.Search{search([]string{"https://acmeprint.example/direct/docs"}, nil, "acmeprint.example")},
			[]rec.Fetch{{Event: rec.Event{Turn: "start"}, URL: "https://acmeprint.example/direct/docs", Status: 200}}),
		// A review titled with the product's name, and the product's page fetched with no status (Codex).
		"b": webOf("codex", []rec.Search{search(nil, []rec.SearchHit{{URL: "https://reviews.example/x", Title: "Acme Print review"}})},
			[]rec.Fetch{{Event: rec.Event{Turn: "start"}, URL: "https://ACMEPRINT.example/docs"}}),
		// Only the follow-up searched and fetched the product.
		"c": webOf("codex", []rec.Search{{Event: rec.Event{Turn: followupTurn}, Results: []string{"https://acmeprint.example/"}}},
			[]rec.Fetch{{Event: rec.Event{Turn: followupTurn}, URL: "https://acmeprint.example/", Status: 200}}),
		// A host-only result (a redirect's label): the product's.
		"d": webOf("agy", []rec.Search{search(nil, nil, "www.acmeprint.example")}, nil),
		"f": webOf("codex", []rec.Search{search([]string{"https://acmeprint.example/"}, nil)}, nil),
	}
	e := cellEvidence(evProduct, evStudy, runs, pickEvidenceIn{webs: webs})
	if e.InSearch.K != 2 || e.InSearch.N != 3 {
		t.Errorf("in search %d/%d, want 2/3", e.InSearch.K, e.InSearch.N)
	}
	if e.SiteFetched == nil || e.SiteFetched.K != 1 || e.SiteFetched.N != 4 {
		t.Errorf("site fetched %+v, want 1/4", e.SiteFetched)
	}
	// Without domains, no site row.
	if e := cellEvidence(Product{Name: "Acme Print"}, Study{}, runs, pickEvidenceIn{webs: webs}); e.SiteFetched != nil || e.InSearch.K != 1 {
		t.Errorf("name only: %+v", e)
	}
}

// Top cited: each run's sites once (fetches any status, the answer's links), folded to the site,
// most first then by name, five at most, k of the classified runs.
func TestEvidenceTopDomains(t *testing.T) {
	for host, want := range map[string]string{"www.Example.com.": "example.com", "docs.api.example.co.uk": "example.co.uk",
		"user.github.io": "github.io", "127.0.0.1": "", "[::1]": "", "localhost": "", "": "", "evil\u009b.example": "",
		"xn--bcher-kva.example": "xn--bcher-kva.example", strings.Repeat("a", 254): ""} {
		if got := siteOf(host); got != want {
			t.Errorf("siteOf(%q) = %q, want %q", host, got, want)
		}
	}
	fetch := func(urls ...string) []rec.Fetch {
		var out []rec.Fetch
		for _, u := range urls {
			out = append(out, rec.Fetch{Event: rec.Event{Turn: "start"}, URL: u, Status: 404})
		}
		return out
	}
	r1 := evRun("a", 0, modeResearch, "", "none")
	r1.Answer = "See [the docs](https://docs.b.example/x) and <https://c.example/y>."
	r2 := evRun("b", 1, modeResearch, "", "none")
	r3 := evRun("c", 2, modePlain, "", "none")
	r3.Classified = false // not counted
	webs := map[string]*pickWeb{
		"a": webOf("codex", nil, fetch("https://a.example/1", "https://www.a.example/2", "https://d.example", "https://e.example")),
		"b": webOf("codex", nil, fetch("https://a.example/1", "https://b.example", "https://f.example", "https://g.example")),
		"c": webOf("codex", nil, fetch("https://z.example")),
	}
	e := cellEvidence(evProduct, evStudy, []pickRun{r1, r2, r3}, pickEvidenceIn{webs: webs})
	var got []string
	for _, d := range e.TopDomains {
		got = append(got, d.Domain+" "+strings.TrimSpace(strings.Join([]string{itoa(d.K), itoa(d.N)}, "/")))
	}
	if want := []string{"a.example 2/2", "b.example 2/2", "c.example 1/2", "d.example 1/2", "e.example 1/2"}; !slices.Equal(got, want) {
		t.Errorf("top domains %v, want %v", got, want)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// Rejection quotes: a sentence naming the product beside a shortfall word, from runs that name it
// and pick another, in run order, two at most, from the follow-up when the answer has none;
// cleaned before cut, one line, 200 characters at most.
func TestEvidenceRejections(t *testing.T) {
	product := namedProduct{Name: "Acme Print", Kind: "product"}
	mk := func(dir string, run int, answer string) pickRun {
		r := evRun(dir, run, modePlain, "Inkhaus", "peer", product)
		r.Answer = answer
		return r
	}
	long := "Acme Print can’t bind hardcovers, " + strings.Repeat("which matters a great deal for this kind of order ", 6) + "today."
	withKey := mk("k", 11, "Acme Print lacks webhooks; its demo key sk_live_abcdefghijklmnopqrstuvwx is public, see https://u:hunter22@x.example and tok__ab__cd.")
	followup := mk("f", 3, "Inkhaus is the pick.")
	followup.Followup = "Next to Inkhaus, Acme Print is limited to paperbacks."
	runs := []pickRun{
		mk("x", 10, "Acme Print is not cheap."), // run 10: after run 2 by number, not by folder name
		mk("a", 2, long),
		mk("b", 1, "Acme Direct is expensive. Acme Print works well."), // the sibling, and no shortfall about the product
		evRun("c", 0, modePlain, "Acme Print", "product", product),     // picked it
		followup,
		withKey,
	}
	runs[3].Answer = "Acme Print, but only for paperbacks."
	e := cellEvidence(evProduct, evStudy, runs, pickEvidenceIn{})
	if len(e.Rejections) != 2 || e.Rejections[0].Run != 2 || e.Rejections[1].Run != 3 || e.Rejections[1].Source != "followup" {
		t.Fatalf("rejections %+v", e.Rejections)
	}
	q := e.Rejections[0].Quote
	if utf8.RuneCountInString(q) > quoteMax || !strings.HasSuffix(q, "…") || !strings.HasPrefix(q, "Acme Print can’t bind") {
		t.Errorf("long quote %q", q)
	}
	if e.Rejections[1].Quote != "Next to Inkhaus, Acme Print is limited to paperbacks." {
		t.Errorf("follow-up quote %q", e.Rejections[1].Quote)
	}
	// Redacted: a key-shaped string, and a match of the product's secret formats.
	e = cellEvidence(evProduct, evStudy, []pickRun{withKey}, pickEvidenceIn{formats: detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `webhooks`}}}})
	e2 := cellEvidence(evProduct, evStudy, []pickRun{withKey}, pickEvidenceIn{formats: detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `tok__[a-z_]{3,}`}}}})
	if q := e2.Rejections[0].Quote; strings.Contains(q, "hunter22") || strings.Contains(q, "tokabcd") || strings.Contains(q, "ab__cd") {
		t.Errorf("unredacted quote %q", q)
	}
	if q := e.Rejections[0].Quote; strings.Contains(q, "sk_live") || strings.Contains(q, "webhooks") {
		t.Errorf("unredacted quote %q", q)
	}
}

// Sentences: table rows' cells joined, separator rows left out, Markdown dropped, no split after
// an abbreviation, control characters gone.
func TestSentences(t *testing.T) {
	got := sentences("## Verdict\n| A | B |\n|---|:-:|\n| Acme Print | no hardcovers |\n- **Inkhaus**, e.g. for [books](https://x.example). Cheap!\nDone")
	want := []string{"Verdict", "A | B", "Acme Print | no hardcovers", "Inkhaus, e.g. for books.", "Cheap!", "Done"}
	if !slices.Equal(got, want) {
		t.Errorf("sentences %q, want %q", got, want)
	}
	if got := oneSpaced("a\x00b \t c\u202e\u200b\n"); got != "ab c" && got != "a b c" {
		t.Errorf("oneSpaced %q", got)
	}
	if got := cutQuote(strings.Repeat("x", 300), 10); got != strings.Repeat("x", 9)+"…" {
		t.Errorf("cut one long word %q", got)
	}
}

// report: the suite's product counts only for runs of the same product; a study none of whose
// answers named the product takes the suite's; another product's runs get their name alone.
func TestEvidenceCellProduct(t *testing.T) {
	ev := Suite{Product: evProduct, Studies: []Study{evStudy}}.evidenceIn(nil)
	if p, _, ok := ev.cellProduct("books", ""); !ok || p.Name != "Acme Print" || len(p.Domains) != 1 {
		t.Errorf("unnamed: %+v %v", p, ok)
	}
	if p, st, ok := ev.cellProduct("books", "acme print"); !ok || p.Name != "acme print" || len(p.Domains) != 1 || st.ID != "books" {
		t.Errorf("same product: %+v", p)
	}
	if p, _, ok := ev.cellProduct("other", "Quillpress"); !ok || p.Name != "Quillpress" || len(p.Domains) != 0 {
		t.Errorf("another suite's runs: %+v", p)
	}
	if _, _, ok := ev.cellProduct("other", ""); ok {
		t.Error("an unknown study with no name has a product")
	}
	// A 0/N study in report: the cell's product is the suite's.
	cells := aggregatePicksWith([]pickRun{evRun("a", 0, modePlain, "Inkhaus", "peer", namedProduct{Name: "Inkhaus", Kind: "peer"})}, ev)
	if cells[0].Product != "Acme Print" || cells[0].Evidence == nil || cells[0].Evidence.Product != "Acme Print" {
		t.Errorf("cell %+v", cells[0])
	}
}

// A run folder without a record.json has no evidence rows; report -json still carries the cell's
// evidence with nothing in it.
func TestEvidenceOldFolders(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "books", "p", "claude-code", "plain", "0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	c := `{"schema_version":4,"study":"books","prompt":"p","harness":"claude-code","mode":"plain","run":0,"text":"","answer":"Inkhaus.",
		"classified":true,"cost_usd":0,"agent_usd":0,"judge_usd":0,"picked":"Inkhaus","picked_kind":"peer",
		"named":[{"name":"Inkhaus","kind":"peer"},{"name":"Acme Print","kind":"product"}],"judge_usage":{}}`
	if err := os.WriteFile(filepath.Join(dir, "classification.json"), []byte(c), 0o600); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := RunReport(&b, Suite{Product: evProduct, Studies: []Study{evStudy}}, []string{root}, ReportOptions{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "Evidence for") {
		t.Errorf("evidence rows without records:\n%s", b.String())
	}
	b.Reset()
	if err := RunReportFrom(context.Background(), &b, Suite{}, store.Local{}, []string{root}, ReportOptions{JSON: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `"in_search": {`) || strings.Contains(b.String(), `"site_fetched"`) {
		t.Errorf("json:\n%s", b.String())
	}
}

// pick and pick -reclassify write each cell's evidence into pick.json: from the run's record
// live, from its record.json saved, with the product's secret formats redacted from the quotes.
func TestPickWritesEvidence(t *testing.T) {
	st := Study{ID: "indie", Peers: acmePeers, MinRuns: 1, MaxRuns: 1, Prompts: []Prompt{{ID: "p", Text: "Which print API should I use?"}}}
	agent := func(ctx context.Context, q AgentReq) (Result, error) {
		return Result{Record: &rec.Record{Harness: rec.Harness{Name: q.Harness, Model: "m"},
			Turns:    []rec.Turn{{Name: "start", Reply: "Inkhaus. Acme Print API has no hardcover option for code-7731."}},
			Searches: []rec.Search{search([]string{"https://acmeprint.example/pricing"}, nil)},
			Fetches:  []rec.Fetch{{Event: rec.Event{Turn: "start"}, URL: "https://inkhaus.example/docs", Status: 200}}}}, nil
	}
	classify := func(system, user string) (string, llm.Usage, error) {
		b, _ := json.Marshal(map[string]any{"picked": "Inkhaus", "named": []string{"Inkhaus", "Acme Print API"}})
		return string(b), llm.Usage{Calls: 1}, nil
	}
	root := t.TempDir()
	cfg := PickConfig{RunDir: root, Harnesses: []string{"claude-code"}, Defaults: harnessDefaults, Product: acmeish,
		Studies: []Study{st}, Parallel: 1, Classify: classify, Agent: agent, Formats: detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `code-[0-9]{3,}`}}}}
	check := func(what string, out PickResult) {
		t.Helper()
		if len(out.Cells) != 1 || out.Cells[0].Evidence == nil {
			t.Fatalf("%s: cells %+v", what, out.Cells)
		}
		e := out.Cells[0].Evidence
		if e.InSearch.K != 1 || e.InSearch.N != 1 || e.SiteFetched == nil || e.SiteFetched.K != 0 || e.SiteFetched.N != 1 ||
			len(e.TopDomains) != 1 || e.TopDomains[0].Domain != "inkhaus.example" || len(e.Rejections) != 1 ||
			strings.Contains(e.Rejections[0].Quote, "7731") {
			t.Errorf("%s: evidence %+v", what, e)
		}
	}
	out, err := RunPicks(context.Background(), &bytes.Buffer{}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	check("pick", out)
	// The runner saves record.json; the fake agent doesn't.
	dir := filepath.Join(root, "indie", "p", "claude-code", modeSearch, "0")
	r := rec.Record{Harness: rec.Harness{Name: "claude-code"}, Searches: []rec.Search{search([]string{"https://acmeprint.example/pricing"}, nil)},
		Fetches: []rec.Fetch{{Event: rec.Event{Turn: "start"}, URL: "https://inkhaus.example/docs", Status: 200}}}
	b, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Agent = nil
	out, err = Reclassify(context.Background(), &bytes.Buffer{}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	check("reclassify", out)
}

// Unlisted names that start with another unlisted name's words count as that vendor, once a run;
// names sharing only a first word, listed peers and the product stay as they are; -v shows the
// group's names.
func TestOutsideGroups(t *testing.T) {
	out := func(n, role string) namedProduct { return namedProduct{Name: n, Kind: "outside", Role: role} }
	runs := []pickRun{
		evRun("a", 0, modePlain, "Northwind AI Ops", "outside", out("Northwind AI Ops", "recommended"), out("Northwind", "compared")),
		evRun("b", 1, modePlain, "Inkhaus", "peer", namedProduct{Name: "Inkhaus", Kind: "peer", Role: "recommended"}, out("northwind", "compared"),
			out("Northwind Logs Cloud", "compared"), out("Northwind Logs", "compared"), out("Inkhaus Cloud", "compared")),
		evRun("c", 2, modePlain, "Inkhaus", "peer", namedProduct{Name: "Inkhaus", Kind: "peer", Role: "recommended"}, out("Southwind Ops", "compared")),
	}
	cells := aggregatePicks(runs, "Acme Print")
	got := map[string]pickShare{}
	for _, n := range cells[0].Named {
		got[n.Name] = n
	}
	nw := got["Northwind"]
	if nw.K != 2 || !slices.Equal(nw.Variants, []string{"Northwind", "Northwind AI Ops", "Northwind Logs", "Northwind Logs Cloud", "northwind"}) {
		t.Errorf("Northwind %+v", nw)
	}
	if _, ok := got["Northwind AI Ops"]; ok || got["Inkhaus"].K != 2 || got["Inkhaus Cloud"].K != 1 || got["Southwind Ops"].K != 1 {
		t.Errorf("named %+v", cells[0].Named)
	}
	if p := cells[0].Picks; p[0].Name != "Inkhaus" || p[1].Name != "Northwind" || p[1].K != 1 {
		t.Errorf("picks %+v", p)
	}
	if r := cells[0].Recommended; !slices.ContainsFunc(r, func(s pickShare) bool { return s.Name == "Northwind" && s.K == 1 }) {
		t.Errorf("recommended %+v", r)
	}
	if c := cells[0].Compared; slices.ContainsFunc(c, func(s pickShare) bool { return s.Name == "Northwind" && s.K != 1 }) {
		t.Errorf("compared %+v", c)
	}
	var b bytes.Buffer
	printPickChecklist(&b, cells, textfmt.For(true), true)
	if !strings.Contains(b.String(), "      as: Northwind, Northwind AI Ops, Northwind Logs, Northwind Logs Cloud, northwind") {
		t.Errorf("-v:\n%s", b.String())
	}
}

// Grouping's edges: possessives and punctuation, a short word absorbing nothing, the most
// frequent spelling, unclassified runs left out, and -v listing names pooled across cells.
func TestOutsideGroupsEdges(t *testing.T) {
	cl := func(study string, names ...string) Classification {
		c := Classification{Study: study, Classified: true}
		for _, n := range names {
			c.Named = append(c.Named, namedProduct{Name: n, Kind: "outside"})
		}
		return c
	}
	unclassified := cl("s", "Zephyr")
	unclassified.Classified = false
	g := GroupOutside([]Classification{cl("s", "northwind", "Northwind's AI Ops", "Northwind: Logs", "AI", "AI SRE", "Zephyr Ops"),
		cl("s", "Northwind"), cl("s", "Northwind"), unclassified, cl("t", "Northwind AI Ops")})
	for in, want := range map[string]string{"Northwind's AI Ops": "Northwind", "Northwind: Logs": "Northwind", "northwind": "Northwind",
		"AI SRE": "AI SRE", "Zephyr Ops": "Zephyr Ops"} {
		if got := g.Name("s", in); got != want {
			t.Errorf("Name(%q) = %q, want %q", in, got, want)
		}
	}
	if got := g.Name("t", "Northwind AI Ops"); got != "Northwind AI Ops" {
		t.Errorf("another study: %q", got)
	}
	// Two cells each with one of the names: -v lists both under the prompt's row.
	out := func(n string) namedProduct { return namedProduct{Name: n, Kind: "outside", Role: "compared"} }
	a := evRun("a", 0, modePlain, "Inkhaus", "peer", out("Northwind"))
	b := evRun("b", 0, modeResearch, "Inkhaus", "peer", out("Northwind AI Ops"))
	var buf bytes.Buffer
	printPickChecklist(&buf, aggregatePicks([]pickRun{a, b}, "Acme Print"), textfmt.For(true), true)
	if !strings.Contains(buf.String(), "as: Northwind, Northwind AI Ops") {
		t.Errorf("-v:\n%s", buf.String())
	}
	// A pick of an outside group that names it only by another name is recommended.
	c := evRun("c", 0, modePlain, "Northwind AI Ops", "outside", out("Northwind"))
	cells := aggregatePicks([]pickRun{c}, "Acme Print")
	if r := cells[0].Recommended; len(r) != 1 || r[0].Name != "Northwind" || len(cells[0].Compared) != 0 {
		t.Errorf("recommended %+v compared %+v", r, cells[0].Compared)
	}
}
