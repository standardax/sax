package measure

// Matching a recommendation against a pick study's Current and Outdated entries (listedCurrency):
// the lists decide currency where an entry matches.

import (
	"regexp"
	"slices"
	"strings"
)

// A phrase for matching list entries is a sequence of tokens: words, lower case, and versions. A
// version is its own token, never part of a word: a version word ("v0", "v1.4", "1.4.2", "2.x",
// "2.*", an ISO date, "version 2"), or a tag after a command or package ("tool@latest",
// "@scope/pkg@^1.2.3": "latest", "1.2.3"; a scoped package's own "@" has nothing before it).
// A version drops a leading "v" and a trailing ".x" or ".*" ("v2.x" is "2"); a bare number ("3") is a
// word.
type mtok struct {
	w   string
	ver bool
}

var (
	spelledVersion = regexp.MustCompile(`\bver(?:sion)?\s+([0-9]{4}-[0-9]{2}-[0-9]{2}|v?[0-9][0-9a-z.*]*)`)
	starVersion    = regexp.MustCompile(`([0-9])\.\*`)
	isoDate        = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	versionWord    = regexp.MustCompile(`^(v[0-9]+(\.[0-9a-z]+)*|[0-9]+(\.[0-9a-z]+)+)$`)
	prerelease     = regexp.MustCompile(`^(.*?)\b((?:v[0-9]+(?:\.[0-9a-z]+)*|[0-9]+(?:\.[0-9a-z]+)+)-(?:alpha|beta|rc|canary|next|pre|preview|dev)[0-9a-z.]*)$`)
	versionTagRE   = regexp.MustCompile(`^(latest|next|canary|beta|v?[0-9][0-9a-z.\-]*)$`)
)

// normVersion is a version word or tag as compared: no leading "v", no trailing ".x".
func normVersion(v string) string {
	v = strings.TrimPrefix(v, "v")
	for strings.HasSuffix(v, ".x") {
		v = strings.TrimSuffix(v, ".x")
	}
	return v
}

// versionCovers: the entry's version e is the recommendation's r or less precise ("1" covers
// "1.4.2", not "12"; a dist-tag or date only itself).
func versionCovers(e, r string) bool {
	return e == r || strings.HasPrefix(r, e+".")
}

// phraseTokens is s as tokens: lower case, a possessive "'s" dropped, and "_", "-", "/", ":",
// quotes, brackets and punctuation splitting words, except inside a scoped package name
// ("@acme/react-router" stays whole, so "@acme/react" doesn't match it) and an ISO date; a word's
// trailing period or colon goes ("auth.md" and "node.js" keep their dots).
func phraseTokens(s string) []mtok {
	s = strings.ToLower(s)
	s = spelledVersion.ReplaceAllStringFunc(s, func(m string) string {
		v := spelledVersion.FindStringSubmatch(m)[1]
		if isoDate.MatchString(v) {
			return v
		}
		return "v" + strings.TrimPrefix(v, "v")
	})
	s = starVersion.ReplaceAllString(s, "$1.x")
	for _, q := range []string{"'s ", "\u2019s "} {
		s = strings.ReplaceAll(s+" ", q, " ")
	}
	var out []mtok
	add := func(w string) {
		if w = strings.TrimSpace(w); w == "" {
			return
		}
		if versionWord.MatchString(w) {
			out = append(out, mtok{normVersion(w), true})
			return
		}
		out = append(out, mtok{w: w})
	}
	for _, w := range strings.Fields(strings.Map(func(r rune) rune {
		switch r {
		case '`', '"', '\'', '(', ')', '[', ']', '{', '}', ',', ';', '!', '?', '*', '|', '\u2018', '\u2019', '\u201c', '\u201d':
			return ' '
		}
		return r
	}, s)) {
		w = strings.TrimRight(w, ".:")
		tag := ""
		if i := strings.LastIndex(w, "@"); i > 0 {
			t := strings.TrimRight(strings.TrimLeft(w[i+1:], "^~="), ".-")
			if c := w[i-1]; (c >= 'a' && c <= 'z' || c >= '0' && c <= '9') && versionTagRE.MatchString(t) {
				w, tag = w[:i], t
			}
		}
		switch {
		case isoDate.MatchString(w):
			out = append(out, mtok{w, true})
		case strings.HasPrefix(w, "@"):
			add(w)
		default:
			pre := ""
			if m := prerelease.FindStringSubmatch(w); m != nil {
				w, pre = m[1], m[2] // "v2.0-rc.1": one version, not a version and a word
			}
			for _, part := range strings.FieldsFunc(w, func(r rune) bool { return r == '_' || r == '-' || r == '/' || r == ':' }) {
				add(strings.TrimRight(part, "."))
			}
			if pre != "" {
				out = append(out, mtok{normVersion(pre), true})
			}
		}
		if tag != "" {
			out = append(out, mtok{normVersion(tag), true})
		}
	}
	return out
}

// tokSpan is where an entry matched a recommendation's tokens, [start, end), and the versions it
// required there: the recommendation's token index, the entry's version.
type tokSpan struct {
	start, end int
	vers       map[int]string
}

// spans are the places entry e matches rec: e's tokens in order and contiguous, except that a
// version in rec where e has none is passed over ("npx acme@latest init" holds "acme init"), and
// each version of e meets one of rec's that it covers (versionCovers).
func spans(e, rec []mtok) []tokSpan {
	if len(e) == 0 {
		return nil
	}
	var out []tokSpan
	for i := range rec {
		if rec[i].ver && !e[0].ver {
			continue
		}
		j, k, vers := i, 0, map[int]string{}
		for k < len(e) && j < len(rec) {
			switch {
			case e[k].ver && rec[j].ver && versionCovers(e[k].w, rec[j].w):
				vers[j] = e[k].w
				j, k = j+1, k+1
			case e[k].ver:
				j = len(rec) + 1
			case rec[j].ver:
				j++
			case rec[j].w == e[k].w:
				j, k = j+1, k+1
			default:
				j = len(rec) + 1
			}
		}
		if k == len(e) && j <= len(rec) {
			out = append(out, tokSpan{i, j, vers})
		}
	}
	return out
}

// sdkWords are the words an SDK entry of Current or Outdated may hold that don't tell one SDK
// from another: its language or runtime, "official", "sdk" itself and the words that join them
// ("Acme SDK for Node.js" is the product's SDK, as "Acme Node.js SDK" is). joinWords are those that
// aren't a language.
var (
	sdkWords = map[string]bool{"sdk": true, "sdks": true, "official": true, "node": true, "node.js": true, "nodejs": true,
		"typescript": true, "javascript": true, "js": true, "ts": true, "python": true, "go": true, "golang": true,
		"ruby": true, "php": true, "java": true, "kotlin": true, "swift": true, "rust": true, "c#": true, ".net": true,
		"dotnet": true, "elixir": true, "dart": true, "for": true, "the": true, "in": true, "with": true, "and": true,
		"or": true, "its": true, "s": true}
	joinWords = map[string]bool{"sdk": true, "sdks": true, "official": true, "for": true, "the": true, "in": true,
		"with": true, "and": true, "or": true, "its": true, "s": true}
	// listWords join one phrase to another ("REST API v1 and Acme SDK v2"): an SDK phrase ends there.
	listWords = map[string]bool{"and": true, "or": true, "with": true, "in": true}
)

// nameWords are the words of the product's names (its name, vendor and aliases), and the names as
// token sequences, the longest first.
func nameWords(p Product) (map[string]bool, [][]mtok) {
	words := map[string]bool{}
	var seqs [][]mtok
	for _, n := range append([]string{p.Name, p.Vendor}, p.Aliases...) {
		if t := phraseTokens(n); len(t) > 0 {
			seqs = append(seqs, t)
			for _, x := range t {
				words[x.w] = true
			}
		}
	}
	slices.SortStableFunc(seqs, func(a, b []mtok) int { return len(b) - len(a) })
	return words, seqs
}

// withoutNames is tokens t without the product's names (nameWords' sequences).
func withoutNames(t []mtok, seqs [][]mtok) []mtok {
	for _, n := range seqs {
		var out []mtok
		for i := 0; i < len(t); {
			if i+len(n) <= len(t) && slices.Equal(t[i:i+len(n)], n) {
				i += len(n)
				continue
			}
			out = append(out, t[i])
			i++
		}
		t = out
	}
	return t
}

func isSDKWord(t mtok) bool { return !t.ver && (t.w == "sdk" || t.w == "sdks") }

// sdkMatches says whether an SDK entry (tokens e, holding the word SDK) names an SDK in rec. Its
// qualifier is e without the product's names and sdkWords: a qualifier of two words or more
// matches as written, wherever it is ("SDK keyless mode": "keyless mode"). Otherwise rec must name
// an SDK, and its SDK phrase (the SDK word and the joining and language words, product names and
// versions around it) holds the entry's versions, its language when it's outdated (anySDK false:
// an outdated Node.js SDK isn't every SDK), and its one qualifier word, which may also stand up to
// three words before the SDK word ("Next.js App Router SDK"). A qualifier is never a bare word any
// phrase could hold ("Acme SDK v1" doesn't match "REST API v1").
func sdkMatches(e, rec []mtok, p Product, anySDK bool) bool {
	names, seqs := nameWords(p)
	rest := withoutNames(e, seqs)
	var words, vers, langs []string
	for _, t := range rest {
		switch {
		case t.ver:
			vers = append(vers, t.w)
		case !sdkWords[t.w]:
			words = append(words, t.w)
		case !joinWords[t.w]:
			langs = append(langs, t.w)
		}
	}
	if len(words) >= 2 {
		var q []mtok
		for _, t := range rest {
			if t.ver || !sdkWords[t.w] {
				q = append(q, t)
			}
		}
		return len(spans(q, rec)) > 0
	}
	for k, t := range rec {
		if !isSDKWord(t) {
			continue
		}
		in := func(x mtok) bool {
			return x.ver || sdkWords[x.w] && !listWords[x.w] || names[x.w] || len(words) == 1 && x.w == words[0]
		}
		lo, hi := k, k
		for lo > 0 && in(rec[lo-1]) {
			lo--
		}
		for hi < len(rec)-1 && in(rec[hi+1]) {
			hi++
		}
		phrase := rec[lo : hi+1]
		has := func(ok func(mtok) bool) bool { return slices.ContainsFunc(phrase, ok) }
		if len(words) == 1 && !has(func(x mtok) bool { return !x.ver && x.w == words[0] }) &&
			!slices.ContainsFunc(rec[max(0, k-3):k], func(x mtok) bool { return !x.ver && x.w == words[0] }) {
			continue
		}
		if !allOf(vers, func(v string) bool { return has(func(x mtok) bool { return x.ver && versionCovers(v, x.w) }) }) {
			continue
		}
		if !anySDK && !allOf(langs, func(l string) bool { return has(func(x mtok) bool { return !x.ver && x.w == l }) }) {
			continue
		}
		return true
	}
	return false
}

func allOf(xs []string, ok func(string) bool) bool {
	for _, x := range xs {
		if !ok(x) {
			return false
		}
	}
	return true
}

// entryMatches says whether a Current or Outdated entry names rec (tokens): its words and versions
// in order (spans), or, for an entry naming an SDK, by sdkMatches. anySDK: a Current entry, whose
// SDK in one language stands for the product's SDK in any.
func entryMatches(rec []mtok, entry string, p Product, anySDK bool) bool {
	e := phraseTokens(entry)
	if slices.ContainsFunc(e, isSDKWord) && sdkMatches(e, rec, p, anySDK) {
		return true
	}
	return len(spans(e, rec)) > 0
}

// outdatedMatches says whether the Outdated entry names rec, unless at every place it does a
// Current entry names the same thing at a more precise version (refines: Current "acme-cli@2" over
// Outdated "acme-cli", "acme-cli@2.1" over "acme-cli@2"); cur are the Current entries' spans in
// rec. A match through an SDK's phrase is set aside the same way when a Current entry that is this
// one at a more precise version (refinesEntry) matches rec, as written or through its SDK phrase.
func outdatedMatches(rec []mtok, entry string, p Product, cur []tokSpan, current []string) bool {
	e := phraseTokens(entry)
	if slices.ContainsFunc(e, isSDKWord) && sdkMatches(e, rec, p, false) {
		return !slices.ContainsFunc(current, func(c string) bool {
			return refinesEntry(phraseTokens(c), e) && entryMatches(rec, c, p, true)
		})
	}
	for _, o := range spans(e, rec) {
		if !slices.ContainsFunc(cur, func(c tokSpan) bool { return refines(c, o) }) {
			return true
		}
	}
	return false
}

// refines: the Current match c covers the Outdated match o, requires at each of o's versions one
// that it covers, and is more precise somewhere.
func refines(c, o tokSpan) bool {
	if c.start > o.start || c.end < o.end {
		return false
	}
	for i, v := range o.vers {
		if cv, ok := c.vers[i]; !ok || !versionCovers(v, cv) {
			return false
		}
	}
	for i, cv := range c.vers {
		if o.vers[i] != cv {
			return true
		}
	}
	return false
}

// refinesEntry: entry c is entry o at a more precise version: the same words, a version of c
// covered by each of o's, and one of c's that none of o's is.
func refinesEntry(c, o []mtok) bool {
	words := func(t []mtok) (w []mtok, v []string) {
		for _, x := range t {
			if x.ver {
				v = append(v, x.w)
			} else {
				w = append(w, x)
			}
		}
		return w, v
	}
	cw, cv := words(c)
	ow, ov := words(o)
	if len(cw) == 0 || !slices.Equal(cw, ow) {
		return false
	}
	for _, v := range ov {
		if !slices.ContainsFunc(cv, func(x string) bool { return versionCovers(v, x) }) {
			return false
		}
	}
	return slices.ContainsFunc(cv, func(x string) bool { return !slices.Contains(ov, x) })
}

// currentSpans are the places the study's Current entries match rec as written.
func currentSpans(rec []mtok, st Study) []tokSpan {
	var out []tokSpan
	for _, e := range st.Current {
		out = append(out, spans(phraseTokens(e), rec)...)
	}
	return out
}

// listedCurrency is the lists' decision on a recommendation of the product (rec): "outdated" when
// an Outdated entry matches it (outdatedMatches), else "current" when a Current one does
// (entryMatches); ok is false when none does, and the classifier's currency stands.
func listedCurrency(rec string, st Study, p Product) (string, bool) {
	r := phraseTokens(rec)
	if len(r) == 0 {
		return "", false
	}
	cur := currentSpans(r, st)
	for _, e := range st.Outdated {
		if outdatedMatches(r, e, p, cur, st.Current) {
			return "outdated", true
		}
	}
	for _, e := range st.Current {
		if entryMatches(r, e, p, true) {
			return "current", true
		}
	}
	return "", false
}

// sameEntry: two list entries that match alike (validate refuses one in Current and Outdated).
func sameEntry(a, b string) bool {
	x, y := phraseTokens(a), phraseTokens(b)
	return len(x) > 0 && slices.Equal(x, y)
}
