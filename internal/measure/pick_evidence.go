package measure

// A pick cell's evidence for the product (runfiles.PickEvidence): whether its runs' web searches
// showed it, whether they opened its site, which sites they read or linked to, and what answers
// that named it but didn't pick it said of it. Everything comes from the runs' saved
// record.json and classification.json: no run and no model call.

import (
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
)

type (
	pickEvidence   = runfiles.PickEvidence
	domainShare    = runfiles.DomainShare
	rejectionQuote = runfiles.RejectionQuote
)

// pickWeb is what a pick run's record shows of the web in its first turn (before it picked):
// its searches' results and the pages its fetch tool read.
type pickWeb struct {
	searched      bool
	results       []searchResult
	fetched       []rec.Fetch
	statusUnknown bool // the harness reports no status for a page it read (Codex's)
}

// searchResult is one search result: its URL (or a host alone, for a result whose URL was a
// redirect: agy's labels) and its title where the harness records one.
type searchResult struct {
	url, title string
}

// pickRecord is the part of record.json pick runs read: backfillFromRecord's fields and pickWeb's.
type pickRecord struct {
	Harness  rec.Harness  `json:"harness"`
	Skills   []rec.Skill  `json:"skills"`
	Started  time.Time    `json:"started"`
	SaxRev   string       `json:"sax_rev"`
	Searches []rec.Search `json:"searches"`
	Fetches  []rec.Fetch  `json:"fetches"`
}

// readPickRecord reads a pick run's record.json (b): nil when it doesn't read.
func readPickRecord(b []byte) *pickRecord {
	var r pickRecord
	if json.Unmarshal(b, &r) != nil {
		return nil
	}
	return &r
}

// webOf is what record r shows of the web in its first turn; harness names the harness when the
// record doesn't.
func webOf(harness string, searches []rec.Search, fetches []rec.Fetch) *pickWeb {
	w := &pickWeb{statusUnknown: harnessapi.Of(harness).FetchStatusUnknown}
	for _, s := range searches {
		if s.Turn == followupTurn {
			continue
		}
		w.searched = true
		hosts := map[string]bool{}
		add := func(u, title string) {
			if u == "" {
				return
			}
			w.results = append(w.results, searchResult{url: u, title: title})
			if h := hostOfURL(u); h != "" {
				hosts[strings.TrimPrefix(h, "www.")] = true
			}
		}
		for _, h := range s.Hits {
			add(h.URL, h.Title)
		}
		for _, u := range s.Results {
			add(u, "")
		}
		// A host alone only where no result URL has it: a URL's path can make its page a
		// sibling's, which the host alone would give the product.
		for _, d := range s.Domains {
			if d = strings.TrimPrefix(strings.ToLower(d), "www."); d != "" && !hosts[d] {
				w.results = append(w.results, searchResult{url: d})
				hosts[d] = true
			}
		}
	}
	for _, f := range fetches {
		if f.Turn != followupTurn && f.URL != "" {
			w.fetched = append(w.fetched, f)
		}
	}
	return w
}

// webOfRecord is webOf over a full record.
func webOfRecord(r *rec.Record, harness string) *pickWeb {
	if r == nil {
		return nil
	}
	if r.Harness.Name != "" {
		harness = r.Harness.Name
	}
	return webOf(harness, r.Searches, r.Fetches)
}

// hostOfURL is a URL's host, lowercased, without a trailing dot ("" when it has none); a bare
// host ("acme.example") is its own.
func hostOfURL(raw string) string {
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}

func pathOfURL(raw string) string {
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Path
}

// opened says whether fetch f read its page: a 2xx, or no status on a harness that reports none.
func opened(f rec.Fetch, statusUnknown bool) bool {
	return f.Status/100 == 2 || statusUnknown && f.Status == 0
}

// ProductPagesOpened are the pages on domains (hosts, or a host and a path prefix) a run's fetch
// tool opened, each once: a 2xx, or no status on a harness that reports none (Codex's), as
// checks.DocsRead counts it.
func ProductPagesOpened(r *rec.Record, domains []string) []string {
	if r == nil {
		return nil
	}
	statusUnknown := harnessapi.Of(r.Harness.Name).FetchStatusUnknown
	var out []string
	for _, f := range r.Fetches {
		if f.URL == "" || !opened(f, statusUnknown) || slices.Contains(out, f.URL) {
			continue
		}
		h, p := hostOfURL(f.URL), pathOfURL(f.URL)
		for _, d := range domains {
			if h != "" && domainMatch(h, p, d) > 0 {
				out = append(out, f.URL)
				break
			}
		}
	}
	return out
}

// siteOf is the site a host belongs to: without www., cut to its last two labels, or three when
// the last is a country's two letters under a generic second level (example.co.uk). No public
// suffix list, so user.github.io is github.io. "" for an address, localhost, or a host that isn't
// a DNS name.
func siteOf(host string) string {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	// Only a DNS name (letters, digits, hyphens; punycode for others), never an address or
	// localhost: a page's host is printed, and an answer can write anything there.
	if host == "" || len(host) > 253 || host == "localhost" || strings.Trim(host, "0123456789.:[]") == "" ||
		strings.Trim(host, "abcdefghijklmnopqrstuvwxyz0123456789.-") != "" {
		return ""
	}
	labels := strings.Split(strings.TrimPrefix(host, "www."), ".")
	keep := 2
	if n := len(labels); n >= 3 && len(labels[n-1]) == 2 && slices.Contains(secondLevels, labels[n-2]) {
		keep = 3
	}
	if len(labels) <= keep {
		return strings.Join(labels, ".")
	}
	return strings.Join(labels[len(labels)-keep:], ".")
}

var secondLevels = []string{"co", "com", "net", "org", "gov", "edu", "ac"}

// pickEvidenceIn is what aggregatePicks needs for the cells' evidence.
type pickEvidenceIn struct {
	product Product          // the product's names and domains ("" name: the runs' name for it)
	studies map[string]Study // the studies by ID, for their peers
	webs    map[string]*pickWeb
	keys    []*regexp.Regexp // the suite's KeyPatterns, redacted from quotes
	// fromSuite: product and studies are the suite's, which may not be the one the runs were
	// made with (report): a cell's product is the runs' name for it, and the suite's names and
	// domains count only for the same product.
	fromSuite bool
}

// evidenceIn is what report's pick evidence reads: the suite's product, studies and KeyPatterns,
// which count only for runs of the same product, and the runs' webs.
func (s Suite) evidenceIn(webs map[string]*pickWeb) pickEvidenceIn {
	studies := map[string]Study{}
	for _, st := range s.Studies {
		studies[st.ID] = st
	}
	return pickEvidenceIn{product: s.Product, studies: studies, webs: webs, keys: compileKeys(s.KeyPatterns), fromSuite: true}
}

// cellProduct is the product a cell's evidence is for, given the runs' name for it (""
// when no answer named it): its name and the names and domains known for it, with the study it
// was asked in (its peers own their domains); false when it isn't known.
func (ev pickEvidenceIn) cellProduct(study, runsName string) (Product, Study, bool) {
	st, known := ev.studies[study]
	switch {
	case !ev.fromSuite && ev.product.Name != "":
		return ev.product, st, true
	case runsName != "" && strings.EqualFold(runsName, ev.product.Name):
		p := ev.product
		p.Name = runsName
		return p, st, true
	case runsName != "":
		return Product{Name: runsName}, Study{}, true // another product's runs: its name alone
	case known && ev.product.Name != "":
		return ev.product, st, true // no answer named it: the suite's study and product
	}
	return Product{}, Study{}, false
}

// cellEvidence is a cell's evidence for product p, over its classified runs.
func cellEvidence(p Product, st Study, runs []pickRun, ev pickEvidenceIn) *pickEvidence {
	cands := pickCatalog(p, st)
	out := &pickEvidence{Product: p.Name}
	var site *runfiles.Proportion
	if len(p.Domains) > 0 {
		site = &runfiles.Proportion{}
	}
	sites := map[string]int{}
	classified := 0
	// The product's own sites: each domain's (a host, or a host and a path prefix).
	own := map[string]bool{}
	for _, d := range p.Domains {
		if site := siteOf(hostOfURL(d)); site != "" {
			own[site] = true
		}
	}
	ownCited := 0
	ordered := slices.Clone(runs)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Run != ordered[j].Run {
			return ordered[i].Run < ordered[j].Run
		}
		return ordered[i].Dir < ordered[j].Dir
	})
	for _, r := range ordered {
		if !r.Classified {
			continue
		}
		classified++
		seen := map[string]bool{}
		for _, u := range citedPages(r.Answer) {
			if s := siteOf(hostOfURL(u)); s != "" {
				seen[s] = true
			}
		}
		if w := ev.webs[r.Dir]; w != nil && r.Mode != modeMemory {
			if w.searched {
				out.InSearch.N++
				if slices.ContainsFunc(w.results, func(sr searchResult) bool { return showsProduct(sr, cands) }) {
					out.InSearch.K++
				}
			}
			if site != nil {
				site.N++
				if slices.ContainsFunc(w.fetched, func(f rec.Fetch) bool {
					return opened(f, w.statusUnknown) && urlOwner(hostOfURL(f.URL), pathOfURL(f.URL), cands) == 0
				}) {
					site.K++
				}
			}
			for _, f := range w.fetched {
				if s := siteOf(hostOfURL(f.URL)); s != "" {
					seen[s] = true
				}
			}
		}
		cited := false
		for s := range seen {
			sites[s]++
			cited = cited || own[s]
		}
		if cited {
			ownCited++
		}
		if len(out.Rejections) < 2 && r.PickedKind != "product" && namesProduct(r) {
			if q, src := rejectionIn(r, cands, ev.keys); q != "" {
				out.Rejections = append(out.Rejections, rejectionQuote{Run: r.Run, Source: src, Quote: q, Dir: r.Dir})
			}
		}
	}
	out.InSearch = rateOf(out.InSearch.K, out.InSearch.N)
	if site != nil {
		s := rateOf(site.K, site.N)
		out.SiteFetched = &s
	}
	if len(own) > 0 && classified > 0 {
		o := rateOf(ownCited, classified)
		out.OwnCited = &o
	}
	for _, s := range byCount(sites)[:min(5, len(sites))] {
		out.TopDomains = append(out.TopDomains, domainShare{Domain: s, Proportion: rateOf(sites[s], classified)})
	}
	return out
}

// showsProduct says whether a search result is the product's: its URL on the product's domains
// (not a sibling's or a peer's path under them), or its title naming it.
func showsProduct(sr searchResult, cands []pickCand) bool {
	if h := hostOfURL(sr.url); h != "" && urlOwner(h, pathOfURL(sr.url), cands) == 0 {
		return true
	}
	return sr.title != "" && slices.Contains(findMentions(sr.title, cands, false), 0)
}

// namesProduct says whether a classified run names the product (its kind, product).
func namesProduct(r pickRun) bool {
	return slices.ContainsFunc(r.Named, func(n namedProduct) bool { return n.Kind == "product" })
}

// rejectionIn is the first sentence of r's answer, else of its follow-up reply, that names the
// product (cands[0]) beside a word of contrast or shortfall, cleaned and cut; and which text it
// came from.
func rejectionIn(r pickRun, cands []pickCand, keys []*regexp.Regexp) (string, string) {
	cl := newCleaner(keys, nil)
	for _, src := range []struct{ name, text string }{{"answer", r.Answer}, {"followup", r.Followup}} {
		if strings.TrimSpace(src.text) == "" {
			continue
		}
		cues := linksAsURLs(src.text)
		// Redacted before Markdown is dropped: a key with "__" in it still looks like one.
		for _, s := range sentences(cl.clean(src.text)) {
			if hasShortfall(s) && slices.Contains(findMentionsIn(s, cues, cands, false), 0) {
				return cutQuote(oneSpaced(s), quoteMax), src.name
			}
		}
	}
	return "", ""
}

// quoteMax is the most characters a rejection quote holds, its ellipsis included.
const quoteMax = 200

// shortfall are the words that make a sentence naming the product say why it wasn't picked.
var shortfall = []string{"but", "however", "although", "though", "not", "no", "lacks", "lack", "lacking", "missing",
	"without", "only", "limited", "unclear", "expensive", "costly", "overkill", "instead", "cannot", "can't",
	"doesn't", "don't", "isn't", "aren't", "weaker", "fewer", "less", "unless", "drawback", "downside"}

func hasShortfall(s string) bool {
	lower := strings.ToLower(straightQuotes.Replace(s))
	for _, w := range shortfall {
		if len(wordIndexes(lower, w)) > 0 {
			return true
		}
	}
	return false
}

// sentences splits a Markdown answer into sentences: each line apart, list markers, headings and
// emphasis dropped, links left as their titles, a table row's cells joined by " | " (its
// separator row left out), and a line split after ". ", "! " and "? ", not after a common
// abbreviation.
func sentences(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "|") {
			var cells []string
			for _, c := range strings.Split(strings.Trim(line, "|"), "|") {
				if c = strings.TrimSpace(c); c != "" {
					cells = append(cells, c)
				}
			}
			if len(cells) == 0 || strings.Trim(strings.Join(cells, ""), "-: ") == "" {
				continue
			}
			line = strings.Join(cells, " | ")
		}
		line = mdLink.ReplaceAllString(line, "$1")
		line = headingOrItem.ReplaceAllString(line, "")
		line = strings.NewReplacer("**", "", "__", "", "`", "").Replace(line)
		start := 0
		for i := 0; i < len(line); i++ {
			c := line[i]
			if (c == '.' || c == '!' || c == '?') && i+1 < len(line) && line[i+1] == ' ' && !abbreviation(line[:i+1]) {
				out = appendSentence(out, line[start:i+1])
				start = i + 2
			}
		}
		out = appendSentence(out, line[start:])
	}
	return out
}

var headingOrItem = regexp.MustCompile(`^(?:#{1,6}\s+|>\s*|(?:[-*+•]|\d+[.)])\s+)+`)

func appendSentence(out []string, s string) []string {
	if s = strings.TrimSpace(s); s != "" {
		out = append(out, s)
	}
	return out
}

// abbreviation says whether s ends in one ("e.g.", "vs."): no sentence ends there.
func abbreviation(s string) bool {
	lower := strings.ToLower(s)
	for _, a := range []string{"e.g.", "i.e.", "vs.", "etc.", "approx.", "incl."} {
		if strings.HasSuffix(lower, a) && (len(lower) == len(a) || !isLetter(lower[len(lower)-len(a)-1])) {
			return true
		}
	}
	return false
}

func isLetter(b byte) bool { return b >= 'a' && b <= 'z' }

// oneSpaced is s with control and format characters (bidi overrides, zero widths) gone and
// every run of space one space.
func oneSpaced(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
}

// cutQuote cuts s to at most n characters, its ellipsis included: at a word's end, or inside a
// word longer than the space left.
func cutQuote(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	rs := []rune(s)[:n-1]
	cut := string(rs)
	if i := strings.LastIndexByte(cut, ' '); i > 0 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:") + "…"
}

// EvidenceRun is one pick run as PickEvidenceOf reads it: its classification and record (nil
// when it has none), and its folder.
type EvidenceRun struct {
	Classification *runfiles.Classification
	Record         *rec.Record
	Dir            string
}

// PickEvidenceOf is the evidence for product p in a cell of runs asked in study st (its peers own
// their domains), with the suite's KeyPatterns redacted from the quotes; Rejections' Dir is each
// run's Dir.
func PickEvidenceOf(p Product, st Study, runs []EvidenceRun, keyPatterns []string) runfiles.PickEvidence {
	ev := pickEvidenceIn{product: p, webs: map[string]*pickWeb{}, keys: compileKeys(keyPatterns)}
	var prs []pickRun
	for i, r := range runs {
		if r.Classification == nil {
			continue
		}
		pr := *r.Classification
		pr.Dir = r.Dir
		if pr.Dir == "" {
			pr.Dir = "#" + strconv.Itoa(i) // a key of its own
		}
		if r.Record != nil {
			ev.webs[pr.Dir] = webOfRecord(r.Record, pr.Harness)
		}
		prs = append(prs, pr)
	}
	return *cellEvidence(p, st, prs, ev)
}

// compileKeys are the suite's KeyPatterns that compile.
func compileKeys(pats []string) []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, p := range pats {
		if re, err := regexp.Compile(p); err == nil {
			out = append(out, re)
		}
	}
	return out
}
