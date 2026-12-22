package secrets

import (
	"regexp"
	"strings"
)

// liveKeyRE is a key shaped like a live one: a live or prod segment in its first 32 characters
// (sk_live_…, live_…, …-prod-…), case-insensitive.
var liveKeyRE = regexp.MustCompile(`(?i)(^|[_.-])(live|prod|production)([_.-]|$)`)

// LiveShaped reports whether v, a key's value, looks like a live key: a live, prod or production
// segment in its first 32 characters, after edge spaces are trimmed (as a Resolver trims them); a
// URL (holding "://") never is.
// sax key upload refuses such a key; a local run asks whether a class: test key that looks live
// was meant to be live. It never says which part matched.
func LiveShaped(v string) bool {
	v = strings.TrimSpace(v)
	if strings.Contains(v, "://") {
		return false // a URL (a database's, a host's), not a key: db.prod.example is a name
	}
	if len(v) > 32 {
		v = v[:32]
	}
	return liveKeyRE.MatchString(v)
}
