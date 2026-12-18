// Package appfile is the rule for the files an exercise's app_state reads: plain relative paths in the app's folder,
// never a pattern, never a file that holds credentials. The v2 expander, the v1 loader, a Go suite's validation and the
// runner all check it.
package appfile

import (
	"regexp"
	"strings"

	"github.com/standardax/sax/saxasset"
)

// MaxFiles is the most files one exercise reads.
const MaxFiles = 16

// credentialRE are names files holding credentials have: never read.
var credentialRE = regexp.MustCompile(`(?i)^(\.env.*|.*\.env|.*\.pem|.*\.key|id_.*|\.npmrc|credentials.*|secrets?\..*)$`)

// Check says why p can't be an app_state file ("" when it can): it must be a relative path inside the app's folder
// (saxasset.CheckPath: no "..", ".git", backslash or control character), hold no pattern character, and not name a
// credentials file (.env and *.env, *.pem, *.key, id_*, .npmrc, credentials*, secrets.*).
func Check(p string) string {
	if why := saxasset.CheckPath(p); why != "" {
		return why
	}
	if strings.ContainsAny(p, "*?[]{}") {
		return "a pattern: name one file"
	}
	if credentialRE.MatchString(p[strings.LastIndex(p, "/")+1:]) {
		return "a file that holds credentials: sax never reads one"
	}
	return ""
}
