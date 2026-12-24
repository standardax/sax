package probe

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
)

// A 403 may refuse the credential (no key, a key without the scope) or the action, whatever the
// key (a plan's limit, an object that can't be deleted). These read which, from its words alone.

var (
	forbiddenRE        = regexp.MustCompile(`(?i)forbidden`)
	permissionDeniedRE = regexp.MustCompile(`(?i)\bpermissions? (?:(?:is|was) )?denied\b`)
	// grantWordsRE names the key or what it may do, read on a spelled-out text (spellCodes) with
	// permissionDeniedRE removed: "permission denied" alone says no more than "access denied".
	grantWordsRE = regexp.MustCompile(`(?i)\b(keys?|scopes?|permissions?|privileges?)\b`)
	// labelKeyRE is a JSON key, spelled out, whose value labels the answer rather than explains it.
	labelKeyRE = regexp.MustCompile(`(?i)(?:^| )(?:id|uuid|ref|reference)$|^(?:timestamp|time|date|path|instance|method|url|uri|href|links?|host|docs?|documentation.*|help|more info|version)$`)
	xmlIDRE    = regexp.MustCompile(`(?i)<(\w*id)>[^<]*</\w*id>`)
	uriRE      = regexp.MustCompile(`^(?:[a-zA-Z][a-zA-Z0-9+.-]*:\S+|/\S*)$`)
)

// bareWords are the words of a refusal that gives no reason: the status said again.
var bareWords = func() map[string]bool {
	m := map[string]bool{}
	for w := range strings.FieldsSeq(`forbidden access denied permission permissions refused rejected blocked allowed not no
		you your do don does doesn have has are is was were to the this that an of for on by it be can cannot
		request requests resource resources action operation endpoint page url server client api http https
		error errors err exception code status message fail failed failure success true false null
		sorry please contact support`) {
		m[w] = true
	}
	return m
}()

// spellCodes is s with codes spelled as words: "insufficientScope", "INSUFFICIENT_SCOPE" and
// "insufficient-scope" read as "insufficient scope", in some case.
func spellCodes(s string) string {
	return strings.NewReplacer("_", " ", "-", " ").Replace(camelRE.ReplaceAllString(s, "$1 $2"))
}

// namesGrant reports whether s names the key, or a scope or permission it needs.
func namesGrant(s string) bool {
	return grantWordsRE.MatchString(permissionDeniedRE.ReplaceAllString(spellCodes(s), ""))
}

// AboutCredential reports whether a refusal is an answer about the credential, which
// auth-error-clarity judges: any 401 or 402, and a 403 that names the credential or what it may do
// (RefusalClear), or gives no reason at all (no body, a page, "Forbidden"), so an agent can't tell. A
// 403 that names another reason (a plan's limit, a rule of the product's) isn't one.
func AboutCredential(a Refusal) bool {
	return a.Status != 403 || looksHTML(a.Body, a.ContentType) || RefusalClear(a) || !givesReason(a.Body)
}

// givesReason reports whether a 403's body says anything its status doesn't: a word that isn't
// one of bareWords, in its text or, for JSON, in a value that isn't a label (labelKeyRE).
func givesReason(body []byte) bool {
	var v any
	if json.Unmarshal(body, &v) == nil {
		return valueGivesReason(v)
	}
	return textGivesReason(tagRE.ReplaceAllString(xmlIDRE.ReplaceAllString(string(body), " "), " "))
}

func valueGivesReason(v any) bool {
	switch v := v.(type) {
	case string:
		return textGivesReason(v)
	case []any:
		for _, e := range v {
			if valueGivesReason(e) {
				return true
			}
		}
	case map[string]any:
		for k, e := range v {
			if !labelKeyRE.MatchString(spellCodes(k)) && valueGivesReason(e) {
				return true
			}
		}
	}
	return false
}

func textGivesReason(s string) bool {
	s = strings.TrimSpace(s)
	if uriRE.MatchString(s) {
		return false
	}
	for _, w := range strings.FieldsFunc(spellCodes(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		// A single letter ("a", the t of "don't") or a word with a digit (an ID, a numbered code) says nothing.
		if len([]rune(w)) > 1 && !strings.ContainsFunc(w, unicode.IsDigit) && !bareWords[strings.ToLower(w)] {
			return true
		}
	}
	return false
}
