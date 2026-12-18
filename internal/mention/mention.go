// Package mention matches a term in text as a reply mentions it: case-folded, on letter and digit
// word boundaries, with any run of spaces, - and _ matching any other. It is the one rule for a
// config's literal reply terms (internal/configv2) and for terms read from the run (sax's mention
// matcher).
package mention

import (
	"regexp"
	"strings"
	"unicode"
)

var sepRun = regexp.MustCompile(`[\s_-]+`)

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
	body := strings.Join(pieces, `[\s_-]+`)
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
	p, ok := Pattern(term)
	if !ok {
		return false
	}
	re, err := regexp.Compile(p)
	return err == nil && re.MatchString(text)
}
