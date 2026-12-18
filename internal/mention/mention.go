// Package mention matches a term in text as a reply mentions it: case-folded, on letter and digit
// word boundaries, with any run of spaces (any Unicode space), - and _ matching any other. It is
// the one rule for a config's literal reply terms (internal/configv2) and for terms read from the
// run (sax's mention matcher).
package mention

import (
	"regexp"
	"strings"
	"sync"
	"unicode"
)

// sepClass is a separator: any Unicode space (a no-break space, a narrow one, a line separator,
// NEL), - or _. A term and a reply read it alike.
const sepClass = `[\t\n\v\f\r \p{Z}\x{85}_-]`

var sepRun = regexp.MustCompile(sepClass + `+`)

// Pattern is term's regular expression, and false when term has nothing to match: empty, or only
// spaces, - and _ (which would match any separator in any text).
func Pattern(term string) (string, bool) {
	term = strings.TrimSpace(term)
	if strings.TrimFunc(term, func(r rune) bool { return unicode.IsSpace(r) || r == '-' || r == '_' }) == "" {
		return "", false
	}
	pieces := sepRun.Split(term, -1)
	for i, p := range pieces {
		pieces[i] = regexp.QuoteMeta(p)
	}
	body := strings.Join(pieces, sepClass+`+`)
	r := []rune(term)
	isWord := func(c rune) bool { return unicode.IsLetter(c) || unicode.IsDigit(c) }
	pre, post := "", ""
	if isWord(r[0]) {
		pre = `(?:^|[^\pL\pN])`
	}
	if isWord(r[len(r)-1]) {
		post = `(?:$|[^\pL\pN])`
	}
	return "(?i)" + pre + body + post, true
}

// Match reports whether text mentions term (Pattern); never for a term with nothing to match.
func Match(text, term string) bool {
	re := compiled(term)
	return re != nil && re.MatchString(text)
}

// cache holds the terms' compiled patterns (nil for a term with nothing to match), at most
// cacheMax of them (it starts over when full): a check matches the same terms in every reply of
// every run it grades.
var (
	cacheMu sync.Mutex
	cache   = map[string]*regexp.Regexp{}
)

const cacheMax = 4096

// compiled is term's compiled Pattern, nil when it has nothing to match.
func compiled(term string) *regexp.Regexp {
	cacheMu.Lock()
	re, ok := cache[term]
	cacheMu.Unlock()
	if ok {
		return re
	}
	if p, ok := Pattern(term); ok {
		re, _ = regexp.Compile(p)
	}
	cacheMu.Lock()
	if len(cache) >= cacheMax {
		clear(cache) // bounded: start over rather than stop caching
	}
	cache[term] = re
	cacheMu.Unlock()
	return re
}
