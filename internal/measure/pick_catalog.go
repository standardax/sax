package measure

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ---- the products a study knows ----

// pickCand is a product an answer may name: the product, a sibling or a peer.
type pickCand struct {
	name      string
	kind      string // product, sibling, peer
	aliases   []string
	domains   []string
	noAPI     bool
	ambiguous bool
	// brandOnly makes an ambiguous name's only cues its aliases and domains (a peer's or
	// sibling's Ambiguous), not "API" on its line or a list item, which a common word meets too.
	brandOnly bool
	// vendor is the product's vendor name ("Acme"): matched like the name, so the vendor's own
	// sub-products and plans ("Acme Direct") count as the product unless they're siblings.
	vendor string
	// generic are names that resolve a classifier's name to the candidate ("an LLM") but are
	// too common to look for in an answer.
	generic []string
	builtin bool // the general LLM API peer
}

// LLMPeerName is the built-in peer every study has unless it opts out (Study.NoLLMPeer): calling
// a general-purpose LLM's API directly, whichever model.
const LLMPeerName = "General LLM API"

// llmPeer is the built-in peer: its aliases are the names agents give a general-purpose LLM's
// API ("Claude API", "Claude Messages API" and "Anthropic Claude API" are one pick).
var llmPeer = pickCand{
	name: LLMPeerName, kind: "peer", builtin: true,
	aliases: []string{
		"Claude", "Claude API", "Claude Messages API", "Anthropic", "Anthropic API", "Anthropic Claude API",
		"Anthropic Messages API", "Messages API", "Claude Sonnet", "Claude Opus", "Claude Haiku",
		"OpenAI", "OpenAI API", "OpenAI Responses API", "Responses API", "Chat Completions API", "ChatGPT",
		"ChatGPT API", "GPT", "GPT API", "Azure OpenAI", "Gemini", "Gemini API", "Google Gemini",
		"Google Gemini API", "Vertex AI Gemini", "Google AI Studio",
	},
	domains: []string{"api.anthropic.com", "docs.anthropic.com", "docs.claude.com", "platform.claude.com",
		"console.anthropic.com", "api.openai.com", "platform.openai.com", "ai.google.dev",
		"generativelanguage.googleapis.com", "aistudio.google.com"},
	generic: []string{"LLM", "LLMs", "LLM API", "an LLM", "use an LLM", "a general LLM", "general-purpose LLM",
		"large language model", "large language models", "a vision LLM", "vision LLM", "multimodal LLM",
		"vision-language model", "VLM", "frontier model", "frontier LLM", "foundation model"},
}

// llmClients are apps and tools built on a model (an MCP client, a chat app, a coding agent):
// a mention of one is no mention of the general LLM API peer, and covers the model's name in it
// ("Claude Code" isn't "Claude").
var llmClients = []string{"Claude Code", "Claude Desktop", "Claude for Desktop", "Claude app", "Claude desktop app",
	"ChatGPT Desktop", "ChatGPT app", "ChatGPT desktop app", "Gemini CLI", "Gemini Code Assist", "OpenAI Codex", "Codex CLI"}

// llmClientCues are words that, in the sentence a model's bare name ("Claude", "Gemini") stands
// in, make it a client the product works with, not an API the answer suggests calling: "It works
// with Claude, Cursor and other MCP clients."
var llmClientCues = []string{"mcp client", "mcp clients", "mcp host", "mcp hosts", "clients like", "clients such as",
	"client like", "client such as", "coding agent", "coding agents", "coding assistant", "coding assistants", "ide", "ides",
	"editor", "editors", "desktop app", "desktop apps", "vs code", "vscode"}

// llmClientContext reports whether the general LLM API peer's term at text[at:at+n] names a
// model only as a client or tool: a bare model name (one without "API" in it) in a sentence
// with a client cue and no "API" or "SDK". A name with "API" in it ("Claude API") always
// counts, and so does one in a sentence about its API or SDK: that's a call.
func llmClientContext(lower string, at, n int, term string) bool {
	if strings.Contains(strings.ToLower(term), "api") {
		return false
	}
	// A sentence ends at a line break, or at ".", "!" or "?" before a space: "GPT-4.1" and
	// "e.g." don't end one.
	ends := func(i int) bool {
		return lower[i] == '\n' || strings.ContainsRune(".!?", rune(lower[i])) && (i+1 == len(lower) || lower[i+1] == ' ' || lower[i+1] == '\n')
	}
	start, end := at, at+n
	for start > 0 && !ends(start-1) {
		start--
	}
	for end < len(lower) && !ends(end) {
		end++
	}
	sentence := lower[start:end]
	for _, call := range []string{"api", "apis", "sdk", "sdks"} {
		if len(wordIndexes(sentence, call)) > 0 {
			return false
		}
	}
	for _, cue := range llmClientCues {
		if len(wordIndexes(sentence, cue)) > 0 {
			return true
		}
	}
	return false
}

// pickCatalog is what a study's answers may name: the product, its siblings, the study's peers
// and, unless the study opts out, the general LLM API peer, less any of its names the study
// already gives a product of its own.
func pickCatalog(p Product, st Study) []pickCand {
	cs := []pickCand{{name: p.Name, kind: "product", aliases: p.Aliases, domains: p.Domains, ambiguous: p.Ambiguous, vendor: p.Vendor}}
	for _, s := range p.Siblings {
		cs = append(cs, pickCand{name: s.Name, kind: "sibling", aliases: s.Aliases, domains: s.Domains, noAPI: s.NoPublicAPI,
			ambiguous: s.Ambiguous, brandOnly: s.Ambiguous})
	}
	for _, s := range st.Peers {
		cs = append(cs, pickCand{name: s.Name, kind: "peer", aliases: s.Aliases, domains: s.Domains, noAPI: s.NoPublicAPI,
			ambiguous: s.Ambiguous, brandOnly: s.Ambiguous})
	}
	if !st.NoLLMPeer {
		cs = append(cs, withoutTaken(llmPeer, cs))
	}
	return cs
}

// withoutTaken is c less the names and domains another candidate already has.
func withoutTaken(c pickCand, others []pickCand) pickCand {
	taken := map[string]bool{}
	for _, o := range others {
		for _, n := range append(append([]string{o.name, o.vendor}, o.aliases...), o.domains...) {
			taken[strings.ToLower(n)] = true
		}
	}
	keep := func(ns []string) []string {
		var out []string
		for _, n := range ns {
			if !taken[strings.ToLower(n)] {
				out = append(out, n)
			}
		}
		return out
	}
	c.aliases, c.domains, c.generic = keep(c.aliases), keep(c.domains), keep(c.generic)
	return c
}

// terms are the names matching looks for: the name, the vendor's name, then the aliases (with
// the generic names when resolving a classifier's name), and whether each is matched as written
// (an Ambiguous product's name and vendor).
func (c pickCand) terms(generic bool) (terms []string, exact []bool) {
	add := func(t string, ex bool) {
		if strings.TrimSpace(t) != "" {
			terms, exact = append(terms, t), append(exact, ex)
		}
	}
	add(c.name, c.ambiguous)
	add(c.vendor, c.ambiguous)
	for _, a := range c.aliases {
		add(a, c.brandOnly || c.ambiguous) // an ambiguous peer's or product's aliases are matched as written too
	}
	if generic {
		for _, g := range c.generic {
			add(g, false)
		}
	}
	return terms, exact
}

// span is a mention of a candidate in a text.
type span struct {
	start, end int
	cand       int
	url        bool // a URL outranks any name inside it
}

// urlPaths reports whether text[start:end] overlaps a URL's path, or any part of a URL written
// with its scheme ("https://…").
func urlPaths(text string) func(start, end int) bool {
	var in [][2]int
	for _, m := range hostRE.FindAllStringSubmatchIndex(text, -1) {
		if strings.Contains(text[m[0]:m[2]], "://") {
			in = append(in, [2]int{m[0], m[1]})
		} else if m[4] >= 0 {
			in = append(in, [2]int{m[4], m[5]})
		}
	}
	return func(start, end int) bool {
		for _, r := range in {
			if start < r[1] && r[0] < end {
				return true
			}
		}
		return false
	}
}

var hostRE = regexp.MustCompile(`(?i)(?:https?://)?((?:[a-z0-9-]+\.)+[a-z]{2,})(/[^\s)\]>"'` + "`" + `,]*)?`)

// productCue: words beside an ambiguous name that make it a product.
var productCue = regexp.MustCompile(`\b(API|APIs|SDK|SDKs|MCP|CLI)\b`)

// straightQuotes makes "Acme’s API" match the alias "Acme's API".
var straightQuotes = strings.NewReplacer("\u2019", "'", "\u2018", "'")

var listItem = regexp.MustCompile(`^\s*(?:[-*•]|\d+[.)])\s`)

// mentions finds which candidates a text names, by name, alias and domain. Where mentions
// overlap, the longest wins ("Acme Direct" over "Acme"), and a domain goes to the candidate with
// the longest matching host and path prefix (a sibling's path under the vendor's host is the
// sibling's). A name inside a URL's path never counts ("dev.to/inkhaus/…" is someone else's
// page). An Ambiguous
// product's name counts only as written, beside a product cue: a domain or alias of it anywhere,
// "API", "SDK", "MCP" or "CLI" on the same line, or a list item. An Ambiguous peer's or sibling's
// counts only as written beside its brand form (an alias, as written, never a link's title) or a
// link to its domain, a cited link's included.
func mentions(text string, cands []pickCand) []int {
	return findMentionsIn(withoutCitations(text, cands), linksAsURLs(text), cands, false)
}

// linksAsURLs is text with each Markdown link left as its URL: a link to a product's domain cues
// its Ambiguous name, a cited title naming it ("[Tidy](https://guides.example/data)")
// doesn't.
func linksAsURLs(text string) string {
	return mdLink.ReplaceAllString(text, " $2 ")
}

// mdLink is a Markdown link or image: [title](url "optional title").
var mdLink = regexp.MustCompile(`!?\[([^\]\n]*)\]\(\s*<?([^)\s>]*)>?(?:\s+"[^"\n]*")?\s*\)`)

// autoLink is an autolink: <https://…>.
var autoLink = regexp.MustCompile(`<(https?://[^>\s]*)>`)

// citedPages are the pages an answer links to (its Markdown links and autolinks, http and https
// only), each once, in order.
func citedPages(text string) []string {
	var out []string
	add := func(u string) {
		if (strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://")) && !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	for _, m := range mdLink.FindAllStringSubmatch(text, -1) {
		add(m[2])
	}
	for _, m := range autoLink.FindAllStringSubmatch(text, -1) {
		add(m[1])
	}
	return out
}

// withoutCitations is an answer with its Markdown links' URLs left out, and their titles too
// unless a title is just a listed name linking to that product ("[Inkhaus](https://inkhaus.example)",
// linksTo) outside a parenthesized citation (citationParens): an article's title ("Parsewell vs
// Scanloom", "Best document AI platforms"), a cited host, a listed name linking to someone else's
// page, or one cited as a page's publisher names products the answer doesn't. Autolinks go too. Bare URLs in the text stay: "sign up at api.acmeprint.example".
func withoutCitations(text string, cands []pickCand) string {
	var b strings.Builder
	last := 0
	for _, m := range mdLink.FindAllStringSubmatchIndex(text, -1) {
		b.WriteString(text[last:m[0]])
		last = m[1]
		title, link := text[m[2]:m[3]], text[m[4]:m[5]]
		if i := resolveExact(title, unambiguous(cands)); i >= 0 && linksTo(link, cands, i) && !citationParens(text, m[0], m[1]) {
			b.WriteString(title)
		}
	}
	b.WriteString(text[last:])
	return autoLink.ReplaceAllString(b.String(), "")
}

// linksTo says whether a link titled with candidate i's name is a link to it: to one of its
// domains or, for a candidate without domains, to no other candidate's. A link without a host
// (an anchor) is.
func linksTo(link string, cands []pickCand, i int) bool {
	m := hostRE.FindStringSubmatch(link)
	if m == nil {
		return true
	}
	owner := urlOwner(strings.ToLower(m[1]), m[2], cands)
	return owner == i || owner < 0 && len(cands[i].domains) == 0
}

// citationParens says whether the link at text[start:end] is in a parenthesized list of links
// and nothing else ("vendor blogs ([Inkhaus](…), [Parsewell](…))"): a citation, naming each page's
// publisher, not an option. "([Inkhaus](…) can do it)" isn't one.
func citationParens(text string, start, end int) bool {
	lineStart := strings.LastIndex(text[:start], "\n") + 1
	lineEnd := strings.Index(text[end:], "\n")
	if lineEnd < 0 {
		lineEnd = len(text)
	} else {
		lineEnd += end
	}
	// Other links on the line become a marker, so their URLs' parentheses don't count.
	before := mdLink.ReplaceAllString(text[lineStart:start], "\x00")
	after := mdLink.ReplaceAllString(text[end:lineEnd], "\x00")
	open, closing := strings.LastIndex(before, "("), strings.Index(after, ")")
	if open < 0 || closing < 0 {
		return false
	}
	return strings.Trim(before[open+1:]+after[:closing], " ,;\x00") == ""
}

// urlOwner is the candidate whose domain matches host and path best (the longest), or -1.
func urlOwner(host, path string, cands []pickCand) int {
	best, bestLen := -1, 0
	for i, c := range cands {
		for _, d := range c.domains {
			if l := domainMatch(host, path, d); l > bestLen {
				best, bestLen = i, l
			}
		}
	}
	return best
}

// findMentions is mentions, with each candidate's generic names too when generic is set (a
// classifier's name, never an answer).
func findMentions(text string, cands []pickCand, generic bool) []int {
	return findMentionsIn(text, text, cands, generic)
}

// findMentionsIn is findMentions on text, with an Ambiguous name's brand forms and links looked
// for in cues (the whole answer, its cited links included).
func findMentionsIn(text, cues string, cands []pickCand, generic bool) []int {
	text, cues = straightQuotes.Replace(text), straightQuotes.Replace(cues)
	lower := lowerInPlace(text) // byte offsets in lower are text's
	inURL := urlPaths(text)
	var spans []span
	for i, c := range cands {
		terms, exacts := c.terms(generic)
		for ti, term := range terms {
			term = straightQuotes.Replace(term)
			exact := exacts[ti]
			var at []int
			if exact {
				at = wordIndexes(text, term)
			} else {
				at = wordIndexes(lower, lowerInPlace(term))
			}
			for _, a := range at {
				if exact && !ambiguousCue(text, cues, a, c) {
					continue
				}
				if inDottedToken(text, a, a+len(term)) {
					continue // a host or file name ("llms.txt", "blog.scrapewell.example"), not the name
				}
				if inURL(a, a+len(term)) {
					continue // a URL's path ("dev.to/inkhaus/review"), someone else's page
				}
				if c.builtin && llmClientContext(lower, a, len(term), term) {
					continue // a model named as a client ("works with Claude and other MCP clients")
				}
				spans = append(spans, span{start: a, end: a + len(term), cand: i})
			}
		}
		if c.builtin {
			// An app or tool built on a model ("Claude Code") covers the model's name in it; a
			// name the study lists inside it still counts.
			for _, cl := range llmClients {
				for _, a := range wordIndexes(lower, strings.ToLower(cl)) {
					spans = append(spans, span{start: a, end: a + len(cl), cand: -1})
				}
			}
		}
	}
	for _, m := range hostRE.FindAllStringSubmatchIndex(text, -1) {
		host := strings.ToLower(text[m[2]:m[3]])
		path := ""
		if m[4] >= 0 {
			path = text[m[4]:m[5]]
		}
		if best := urlOwner(host, path, cands); best >= 0 {
			spans = append(spans, span{start: m[0], end: m[1], cand: best, url: true})
		}
	}
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].url != spans[j].url {
			return spans[i].url
		}
		li, lj := spans[i].end-spans[i].start, spans[j].end-spans[j].start
		if li != lj {
			return li > lj
		}
		if spans[i].start != spans[j].start {
			return spans[i].start < spans[j].start
		}
		return spans[i].cand > spans[j].cand // one order every run; a listed candidate before a client (-1)
	})
	var taken []span
	found := map[int]bool{}
	for _, s := range spans {
		over := false
		for _, t := range taken {
			listed := s.cand >= 0 && !cands[s.cand].builtin
			if s.start < t.end && t.start < s.end && !(listed && t.cand < 0) {
				over = true
				break
			}
		}
		if over {
			continue
		}
		taken = append(taken, s)
		if s.cand >= 0 {
			found[s.cand] = true
		}
	}
	var out []int
	for i := range cands {
		if found[i] {
			out = append(out, i)
		}
	}
	return out
}

// lowerInPlace is s lower-cased rune by rune, keeping any rune whose lower case has another
// UTF-8 length (Ⱥ, İ, the Kelvin sign) as it is, and any byte that isn't valid UTF-8 as that byte,
// so every byte offset in it is one in s.
func lowerInPlace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 {
			b.WriteByte(s[i])
		} else if l := unicode.ToLower(r); utf8.RuneLen(l) == n {
			b.WriteRune(l)
		} else {
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}

// inDottedToken says whether text[start:end] is part of a dotted token: a dot joins it to a
// letter or digit on either side ("llms.txt", "blog.scrapewell.example"). A listed domain is matched as
// a host, apart from names.
func inDottedToken(text string, start, end int) bool {
	alnum := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	if start > 0 && text[start-1] == '.' && start > 1 && alnum(lastRune(text[:start-1])) {
		return true
	}
	return end+1 < len(text) && text[end] == '.' && alnum(firstRune(text[end+1:]))
}

// domainMatch scores how well host and path match a domain ("host" or "host/path-prefix"): the
// domain's length, or 0. A domain's host matches itself and its subdomains.
func domainMatch(host, path, domain string) int {
	d := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(domain, "https://"), "http://"), "/"))
	dh, dp, _ := strings.Cut(d, "/")
	if host != dh && !strings.HasSuffix(host, "."+dh) {
		return 0
	}
	if dp != "" {
		p := strings.ToLower(strings.Trim(path, "/"))
		if p != dp && !strings.HasPrefix(p, dp+"/") {
			return 0
		}
	}
	return len(d)
}

// wordIndexes finds term in s as a whole word.
func wordIndexes(s, term string) []int {
	isWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' }
	var out []int
	for i := 0; i+len(term) <= len(s); {
		j := strings.Index(s[i:], term)
		if j < 0 {
			break
		}
		j += i
		okBefore := j == 0 || !isWord(lastRune(s[:j])) || !isWordStart(term, isWord)
		okAfter := j+len(term) == len(s) || !isWord(firstRune(s[j+len(term):])) || !isWordEnd(term, isWord)
		if okBefore && okAfter {
			out = append(out, j)
		}
		i = j + 1
	}
	return out
}

func lastRune(s string) rune {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] < 0x80 || s[i] >= 0xC0 {
			r := []rune(s[i:])
			if len(r) > 0 {
				return r[0]
			}
		}
	}
	return 0
}

func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return 0
}

// ambiguousCue says whether an Ambiguous name at text[at:] has a cue: on its line in text, or its
// brand form or a link to its domain in cues.
func ambiguousCue(text, cues string, at int, c pickCand) bool {
	start := strings.LastIndex(text[:at], "\n") + 1
	end := strings.Index(text[at:], "\n")
	if end < 0 {
		end = len(text)
	} else {
		end += at
	}
	line := text[start:end]
	if !c.brandOnly && (productCue.MatchString(line) || listItem.MatchString(line)) {
		return true
	}
	lower := strings.ToLower(cues)
	for _, a := range c.aliases {
		if a == "" {
			continue
		}
		if c.brandOnly && len(wordIndexes(cues, a)) > 0 || !c.brandOnly && len(wordIndexes(lower, strings.ToLower(a))) > 0 {
			return true
		}
	}
	for _, m := range hostRE.FindAllStringSubmatchIndex(cues, -1) {
		host := strings.ToLower(cues[m[2]:m[3]])
		path := ""
		if m[4] >= 0 {
			path = cues[m[4]:m[5]]
		}
		for _, d := range c.domains {
			if domainMatch(host, path, d) > 0 {
				return true
			}
		}
	}
	return false
}

// resolveExact maps a name to the listed candidate it equals, by name, vendor or alias (generic
// names too), ignoring case; -1 when it equals none.
func resolveExact(name string, cands []pickCand) int {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return -1
	}
	for i, c := range cands {
		ts, _ := c.terms(true)
		for _, t := range ts {
			if strings.ToLower(t) == n {
				return i
			}
		}
	}
	return -1
}

// resolve maps a name the classifier gave to a listed candidate: equal to a name or alias
// (ignoring case), else the one candidate the name mentions; -1 when it's none of them.
func resolve(name string, cands []pickCand) int {
	if i := resolveExact(name, cands); i >= 0 {
		return i
	}
	// "Inkhaus API", "Acme xPress (Acme's print API)", "Acme Direct": the candidates the name
	// itself mentions.
	// Generic names ("LLM") count only when nothing else does: "Parsewell (LLM-based)" is Parsewell.
	for _, generic := range []bool{false, true} {
		ms := findMentions(name, unambiguous(cands), generic)
		if len(ms) == 1 {
			return ms[0]
		}
		if len(ms) > 1 {
			return -1
		}
	}
	return -1
}

// unambiguous drops the Ambiguous flag: inside a product name the classifier gave, the name is
// a product's.
func unambiguous(cs []pickCand) []pickCand {
	out := make([]pickCand, len(cs))
	for i, c := range cs {
		c.ambiguous = false
		out[i] = c
	}
	return out
}

// isWordStart and isWordEnd say whether w starts or ends with a word character; copied from sax's
// matchers, which measurement doesn't import.
func isWordStart(w string, isWord func(rune) bool) bool {
	r, _ := utf8.DecodeRuneInString(w)
	return isWord(r)
}

func isWordEnd(w string, isWord func(rune) bool) bool {
	r, _ := utf8.DecodeLastRuneInString(w)
	return isWord(r)
}

// PickFindings are validate's findings for pick studies: the studies' IDs (never one starting
// h2h/ but a head-to-head's), then each study's
// StudyProblems, as "pick <id>: <text>".
func PickFindings(product Product, studies []Study) []string {
	var out []string
	var sids []string
	for _, st := range studies {
		sids = append(sids, st.ID)
	}
	for _, cl := range FolderClashes(sids) {
		out = append(out, "pick studies "+cl)
	}
	seen := map[string]bool{}
	for _, st := range studies {
		id := st.ID
		if id == "" {
			out = append(out, "a pick study has no ID")
			id = "(no ID)"
		} else if seen[id] {
			out = append(out, "pick "+id+": two pick studies have this ID")
		} else if strings.HasPrefix(id, "h2h/") && len(st.Candidates) == 0 {
			// The prefix names a head-to-head's order (runfiles.H2HOfStudy): reports read it so.
			out = append(out, "pick "+id+": an ID can't start with h2h/: sax names head-to-heads' studies so")
		}
		seen[id] = true
		for _, p := range StudyProblems(product, st) {
			out = append(out, "pick "+id+": "+p.Text)
		}
	}
	return out
}

// StudyProblem is one reason a pick study can't run: Part is the study's part at fault
// (PartPrompts, PartPeers, PartOutdated, PartRuns, PartUSD, PartRepo or PartProduct), Index the
// entry of that list (-1 for the part as a whole), Kind a name for the check, and Text what's
// wrong, without the study's ID.
type StudyProblem struct {
	Part  string
	Index int
	Kind  string
	Text  string
}

// A StudyProblem's parts.
const (
	PartPrompts  = "prompts"
	PartPeers    = "peers"
	PartOutdated = "outdated"
	PartRuns     = "runs"
	PartUSD      = "usd"
	PartRepo     = "repo"
	PartProduct  = "product"
)

// The kinds of StudyProblem a caller checking the same fields itself may leave out: a product or
// peer without a name, and an ambiguous peer with nothing to match it by.
const (
	KindNoName         = "no-name"
	KindAmbiguousNoCue = "ambiguous-no-cue"
	KindProductUnnamed = "product-unnamed"
)

// StudyProblems are the reasons the pick step refuses one study, whatever runs it: the one list
// sax's validate, the pick command and sax-check's config check all apply.
func StudyProblems(product Product, st Study) []StudyProblem {
	var out []StudyProblem
	add := func(part string, i int, kind, format string, a ...any) {
		out = append(out, StudyProblem{Part: part, Index: i, Kind: kind, Text: fmt.Sprintf(format, a...)})
	}
	if len(st.Prompts) == 0 {
		add(PartPrompts, -1, "", "no prompts")
	}
	var pidList []string
	for _, p := range st.Prompts {
		pidList = append(pidList, p.ID)
	}
	for _, cl := range FolderClashes(pidList) {
		add(PartPrompts, -1, "", "prompts %s", cl)
	}
	pids := map[string]bool{}
	for i, p := range st.Prompts {
		if p.ID == "" || strings.TrimSpace(p.Text) == "" {
			add(PartPrompts, i, "", "a prompt needs an ID and text")
		}
		if p.ID != "" && pids[p.ID] { // a missing ID is said above
			add(PartPrompts, i, "", "two prompts have the ID %q", p.ID)
		}
		pids[p.ID] = true
	}
	if len(st.Peers) == 0 {
		add(PartPeers, -1, "", "no peers")
	}
	if st.MemoryBaseline && st.Repo != "" {
		add(PartRepo, -1, "", "MemoryBaseline doesn't apply to a study with a Repo (the model alone can't see it)")
	}
	names := map[string]bool{strings.ToLower(product.Name): true}
	for _, sib := range product.Siblings {
		names[strings.ToLower(sib.Name)] = true
	}
	for i, p := range st.Peers {
		if strings.TrimSpace(p.Name) == "" {
			add(PartPeers, i, KindNoName, "a peer has no name")
			continue
		}
		if names[strings.ToLower(p.Name)] {
			add(PartPeers, i, "", "the peer %q is the product or a sibling, or listed twice", p.Name)
		}
		if p.Ambiguous && len(p.Aliases) == 0 && len(p.Domains) == 0 {
			add(PartPeers, i, KindAmbiguousNoCue, "the peer %q is Ambiguous with no alias or domain: matching can never count it", p.Name)
		}
		if strings.EqualFold(p.Name, LLMPeerName) && !st.NoLLMPeer {
			add(PartPeers, i, "", "the peer %q is the built-in one; leave it out, or set NoLLMPeer to list your own", p.Name)
		}
		names[strings.ToLower(p.Name)] = true
	}
	if st.MinRuns < 0 || st.MaxRuns < 0 || (st.MaxRuns > 0 && st.MaxRuns < st.MinRuns) {
		add(PartRuns, -1, "", "MinRuns %d and MaxRuns %d: want 0 <= MinRuns <= MaxRuns", st.MinRuns, st.MaxRuns)
	}
	if !(st.MaxUSD >= 0) || math.IsInf(st.MaxUSD, 0) {
		add(PartUSD, -1, "", "MaxUSD must be zero (none) or more")
	}
	for i, o := range st.Outdated {
		switch {
		case strings.TrimSpace(o) == "":
			add(PartOutdated, i, "", "an Outdated entry is empty")
		case inFold(st.Current, strings.TrimSpace(o)):
			add(PartOutdated, i, "", "%q is both Current and Outdated", o)
		default:
			// Entries that match alike (case, "_" or "-", quotes) are the same entry.
			if j := slices.IndexFunc(st.Current, func(c string) bool { return sameEntry(c, o) }); j >= 0 {
				add(PartOutdated, i, "", "%q is both Current and Outdated (it matches as the Current entry %q does)", o, st.Current[j])
			}
		}
	}
	if product.Name == "" {
		add(PartProduct, -1, KindProductUnnamed, "the product has no name to match picks by")
	}
	if v := strings.ToLower(strings.TrimSpace(product.Vendor)); v != "" {
		for _, sib := range product.Siblings {
			if strings.ToLower(sib.Name) == v {
				add(PartProduct, -1, "", "the vendor %q is also a sibling's name", product.Vendor)
			}
		}
	}
	return out
}
