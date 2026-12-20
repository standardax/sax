package redact

import (
	"regexp"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/detect"
)

// builtinSet is the built-in formats' detector, built once.
var builtinSet = sync.OnceValue(func() *detect.Set { return &detect.Set{Builtin: detect.Builtin()} })

// schemeRE is a URL's scheme at the start of a text, with its "//" when it has one.
var schemeRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:(?://)?`)

// ShownURL is raw as a message may show it: a URL's user and password (which may hold a
// credential) as "…@", its query as "?…" and its fragment as "#…", and any value of a built-in
// secret format (a key pasted where a URL belongs) as "…". It reads raw as text, so a URL that
// doesn't parse (a bad port beside a password, a "/" or "#" in a password, no scheme) is shown the
// same way; a secret reference (op://…, gcpsm://…, file:///…) has none of those parts and is shown
// as it is.
func ShownURL(raw string) string {
	head := schemeRE.FindString(raw)
	if head == "" && strings.HasPrefix(raw, "//") {
		head = "//"
	}
	rest := raw[len(head):]
	// The user and password: up to the last "@" in the authority (to the first "/": a "?" or "#"
	// in a password stays in it), or, when a "/" in a password ended it early, up to the last "@"
	// with a ":" before it.
	end := strings.Index(rest, "/")
	if end < 0 {
		end = len(rest)
	}
	at := strings.LastIndex(rest[:end], "@")
	if at < 0 {
		// Over-masks a query's own "@" after a ":", which a message can spare.
		if a := strings.LastIndex(rest, "@"); a >= 0 && strings.Contains(rest[:a], ":") {
			at = a
		}
	}
	if at >= 0 {
		head += "…@"
		rest = rest[at+1:]
	}
	return ShownText(head + cutQuery(rest))
}

// cutQuery is s up to its first "?" or "#": "?…" for a query (with or without a fragment), "#…"
// for a fragment alone.
func cutQuery(s string) string {
	i := strings.IndexAny(s, "?#")
	if i < 0 {
		return s
	}
	if strings.Contains(s[i:], "?") {
		return s[:i] + "?…"
	}
	return s[:i] + "#…"
}

// ShownText is s with each value of a built-in secret format as "…", also where one is joined to
// other text by "-", "=", ":", ",", "/" or "." (a key pasted into a name or a flag's value).
func ShownText(s string) string {
	s = hideSpans(s, s)
	sep := strings.Map(func(r rune) rune {
		if strings.ContainsRune("-=:,/.", r) {
			return ' '
		}
		return r
	}, s)
	return hideSpans(s, sep)
}

// hideSpans is s with each built-in secret format's match in find (s, or s with some bytes
// changed, the same length) as "…".
func hideSpans(s, find string) string {
	spans, _ := builtinSet().Spans(find, detect.Position{Where: detect.Text})
	for i := len(spans) - 1; i >= 0; i-- {
		if sp := spans[i]; sp.Start >= 0 && sp.End <= len(s) && sp.Start < sp.End {
			s = s[:sp.Start] + "…" + s[sp.End:]
		}
	}
	return s
}
