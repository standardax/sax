package manifest

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/standardax/sax/internal/redact"
)

// secretShaped matches values that look like keys: a snapshot must never hold one.
var secretShaped = redact.KeyShapedRE

// clip cuts s to at most max bytes, on a rune boundary, saying how much was cut.
func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("\n[… %d more bytes cut]\n", len(s)-cut)
}

// joinOr joins parts as a list read aloud: "a, b or c" with conj "or".
func joinOr(parts []string, conj string) string {
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " " + conj + " " + parts[len(parts)-1]
}
