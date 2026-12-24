package probe

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"strings"
	"unicode"
)

// A 403 may refuse the credential (no key, a key without the scope) or the action, whatever the
// key (a plan's limit, an object that can't be deleted). These read which from what its body says:
// its text values, never a JSON property's or an XML element's name. When it isn't plain, a 403 is
// taken to give a reason: a false finding is worse than a vague answer missed.

// AboutCredential reports whether a refusal is an answer about the credential, which
// auth-error-clarity judges: any 401 or 402, and a 403 that names the credential or a scope or
// permission it needs (RefusalClear), or gives no reason at all (no body, a page, "Forbidden"), so
// an agent can't tell. A 403 that names another reason (a plan's limit, a rule of the product's)
// isn't one.
func AboutCredential(a Refusal) bool {
	if a.Status != 403 || looksHTML(a.Body, a.ContentType) || RefusalClear(a) {
		return true
	}
	for _, s := range bodyTexts(a.Body) {
		if givesReason(s) {
			return false
		}
	}
	return true
}

// forbiddenNames reports whether a 403 that isn't a page names the credential, or a scope or
// permission it needs.
func forbiddenNames(a Refusal) bool {
	for _, s := range append(bodyTexts(a.Body), a.WWWAuthenticate) {
		s = spellCodes(s)
		if credentialRE.MatchString(usageTokenRE.ReplaceAllString(s, " ")) {
			return true
		}
		if rest := noPermissionRE.ReplaceAllString(s, " "); permissionRE.MatchString(rest) && givesReason(rest) {
			return true
		}
	}
	return false
}

var (
	credentialRE = regexp.MustCompile(`(?i)\b(?:(?:api|access|secret|client|restricted|this|your) ?keys?|token|bearer|credentials?|headers?|scopes?|` +
		`(?:o ?)?auth|authenticat(?:e|ed|ion)|unauthenticated|sign(?:ed)? ?in|log(?:ged)? ?in)\b`)
	// usageTokenRE is a token that is counted, not sent ("token limit", "monthly token").
	usageTokenRE = regexp.MustCompile(`(?i)\btoken (?:limit|quota|usage|budget|count|allowance|balance)s?\b|\b(?:monthly|daily|max|maximum) token\b`)
	permissionRE = regexp.MustCompile(`(?i)\b(?:permission|privilege)s?\b`)
	// noPermissionRE is a permission refused without naming it: "permission denied", "the caller does
	// not have permission".
	noPermissionRE = regexp.MustCompile(`(?i)\bpermissions? (?:(?:is|was|has been) )?denied\b|(?:\b(?:caller|user) does )?(?:\bnot|n['’]t) have (?:any )?permissions?\b`)
	// pointerRE is where something is, not why: a URL, an email address, a path.
	pointerRE = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://\S+|\babout:blank\b|\S+@\S+\.\S+|(?:^|\s)/\S+`)
	clockRE   = regexp.MustCompile(`\d:\d\d`)
)

// bareWords are the words of a refusal that gives no reason: the status said again, or where to
// read more.
var bareWords = func() map[string]bool {
	m := map[string]bool{}
	for w := range strings.FieldsSeq(`forbidden unauthorized unauthorised authorized authorised authorization access accessing denied
		permission permissions permitted refused rejected restricted blocked allowed invalid not no cannot
		you your do don does doesn have has been are is was were to the this that an of for from on by it be can perform
		request requests resource resources action operation endpoint page url server client api http https
		error errors err exception code status message fail failed failure success true false null
		sorry please contact support see docs documentation more info information learn details rfc section`) {
		m[w] = true
	}
	return m
}()

// givesReason reports whether s says anything the status doesn't: a word that isn't one of
// bareWords. Digits and single letters (an error's number, the t of "don't") say nothing.
func givesReason(s string) bool {
	s = noPermissionRE.ReplaceAllString(spellCodes(pointerRE.ReplaceAllString(s, " ")), " ")
	for _, w := range strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) }) {
		if len([]rune(w)) > 1 && !bareWords[strings.ToLower(w)] {
			return true
		}
	}
	return false
}

// spellCodes is s with codes spelled as words: "insufficientScope", "INSUFFICIENT_SCOPE" and
// "insufficient-scope" read as "insufficient scope", in some case.
func spellCodes(s string) string {
	return strings.NewReplacer("_", " ", "-", " ").Replace(camelRE.ReplaceAllString(s, "$1 $2"))
}

// bodyTexts are what a body says: a plain body whole, else the values of JSON or XML that may
// explain it (explains).
func bodyTexts(body []byte) []string {
	body = bytes.TrimSpace(body)
	var out []string
	add := func(field, s string) {
		if s = strings.TrimSpace(s); strings.EqualFold(field, "type") {
			s = typeName(s)
		}
		if s != "" && explains(field, s) {
			out = append(out, s)
		}
	}
	switch {
	case len(body) == 0:
		return nil
	case strings.ContainsRune(`{["`, rune(body[0])) && jsonTexts(body, add):
		return out
	case body[0] == '<' && xmlTexts(body, add):
		return out
	}
	return []string{tagRE.ReplaceAllString(string(body), " ")}
}

// reasonFieldRE is the fields, by the last word of their name ("error_description"), read whatever
// they hold.
var reasonFieldRE = regexp.MustCompile(`(?i)^(?:[^@].* )?(?:message|msg|error|code|detail|title|reason|description|type|name|status|cause|` +
	`explanation|summary|text|hint|help|info|scope|permission)s?$`)

// explains reports whether a field's value may say why: a reason field's, a value with no name,
// or, in any other field (an ID, a region, a time), prose of three words or more.
func explains(field, s string) bool {
	if field = spellCodes(field); field == "" || reasonFieldRE.MatchString(field) {
		return true
	}
	words := 0
	for _, w := range strings.Fields(pointerRE.ReplaceAllString(s, " ")) {
		if strings.ContainsFunc(w, unicode.IsLetter) {
			words++
		}
	}
	return words >= 3 && !clockRE.MatchString(s)
}

// typeName is a type field's value as a name: a problem type URI's last part ("plan-limit" of
// https://api.example.com/problems/plan-limit), and nothing for one that names no problem.
func typeName(s string) string {
	switch strings.ToLower(s) {
	case "about:blank", "sender", "receiver": // the last two: whose fault an XML error says it is
		return ""
	}
	if strings.ContainsFunc(s, unicode.IsSpace) || !strings.Contains(s, "://") && !strings.HasPrefix(s, "urn:") {
		return s
	}
	s = strings.TrimRight(s, "/#")
	return s[strings.LastIndexAny(s, "/#:")+1:]
}

// jsonTexts gives add each string value of a JSON body with its field's name ("" for none; an
// array's values have the array's), reading one cut short as far as it goes. False: not JSON.
func jsonTexts(body []byte, add func(field, s string)) bool {
	type level struct {
		object, value bool // in an object: its next token is a value
		field         string
	}
	type text struct{ field, s string }
	var texts []text
	stack := []level{{}}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	for {
		top := &stack[len(stack)-1]
		tok, err := dec.Token()
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
				return false
			}
			rest := bytes.TrimLeft(body[dec.InputOffset():], " \t\r\n:,")
			if (!top.object || top.value) && len(rest) > 1 && rest[0] == '"' {
				texts = append(texts, text{top.field, string(rest[1:])}) // a value cut short
			}
			break
		}
		if s, ok := tok.(string); ok && top.object && !top.value {
			top.field, top.value = s, true
			continue
		}
		top.value = false
		switch v := tok.(type) {
		case json.Delim:
			if v == '{' || v == '[' {
				stack = append(stack, level{object: v == '{', field: top.field})
			} else {
				stack = stack[:len(stack)-1]
			}
		case string:
			texts = append(texts, text{top.field, v})
		}
	}
	for _, t := range texts {
		add(t.field, t.s)
	}
	return true
}

// xmlTexts gives add each element's text with the element's name, attributes left out. False: not
// XML read to its end.
func xmlTexts(body []byte, add func(field, s string)) bool {
	type text struct{ field, s string }
	var texts []text
	var stack []string
	dec := xml.NewDecoder(bytes.NewReader(body))
	dec.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			stack = append(stack, t.Name.Local)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			field := ""
			if len(stack) > 0 {
				field = stack[len(stack)-1]
			}
			texts = append(texts, text{field, string(t)})
		}
	}
	for _, t := range texts {
		add(t.field, t.s)
	}
	return true
}
