package detect

import (
	"regexp"
	"strings"
	"unicode"
)

// Normalize is a slot's name as it's compared: lower case, "-" becoming "_", and camelCase becoming snake_case
// ("myAPIKey" to "my_api_key", "X-CSRF-Token" to "x_csrf_token").
func Normalize(name string) string {
	rs := []rune(strings.ReplaceAll(name, "-", "_"))
	var b strings.Builder
	for i, r := range rs {
		if i > 0 && unicode.IsUpper(r) {
			prev := rs[i-1]
			next := i+1 < len(rs) && unicode.IsLower(rs[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || unicode.IsUpper(prev) && next {
				b.WriteByte('_')
			}
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// StandIn reports whether a value is a template's stand-in or one already redacted, by its whole shape: "${NAME}",
// "$NAME" (upper case), "{name}" or "{{name}}", "<name>", "[redacted…]" or another bracketed marker, a printf verb
// ("%s", "%(name)s"), or masking ("****", "xxxx", "•••"). internal/redact's StandIn is the same.
func StandIn(v string) bool {
	if v == "" || strings.Trim(v, "*xX•.") == "" {
		return true
	}
	return standInRE.MatchString(v)
}

var standInRE = regexp.MustCompile(`^(?:\$\{[^{}]*\}|\$[A-Z_][A-Z0-9_]*|\{\{[^{}]*\}\}|\{[^{}]*\}|<[^<>]*>|\[[^\[\]]*\]|%[a-zA-Z]|%\([^()]*\)[a-zA-Z])$`)
