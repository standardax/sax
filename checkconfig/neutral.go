package checkconfig

// The pick prompts' character and name checks (docs/check/config.md#the-pick-study-and-peers),
// run by Validate: a prompt must not hide characters or name the product. sax-check's echo check,
// which records the wording a prompt shares with a crawled inventory and refuses nothing, runs once
// the inventory is known.

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/standardax/sax/internal/mcptool"
	"github.com/standardax/sax/internal/srcscan"
)

// promptCharacters is why text holds a character a prompt may not, "" when it holds none: a
// control or format character (zero-width, bidi; tab, newline and carriage return aside), a
// fullwidth or halfwidth form, or a word mixing Latin letters with Cyrillic or Greek ones. sax
// has no NFKC without a dependency, so it refuses these rather than normalizing them.
func promptCharacters(text string) string {
	for _, r := range text {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
		case unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) || invisible(r):
			return fmt.Sprintf("a control, format or invisible character (U+%04X)", r)
		case lookalike(r):
			return fmt.Sprintf("a styled look-alike of a letter or digit (U+%04X)", r)
		}
	}
	for _, w := range letterRuns(text) {
		latin, other := false, false
		for _, r := range w {
			latin = latin || unicode.Is(unicode.Latin, r)
			other = other || unicode.Is(unicode.Cyrillic, r) || unicode.Is(unicode.Greek, r)
		}
		if latin && other {
			return fmt.Sprintf("a word that mixes Latin with Cyrillic or Greek letters (%q)", mcptool.CleanMax(w, 80))
		}
	}
	return ""
}

// invisible reports whether r draws nothing though it isn't a format character: variation
// selectors, the combining grapheme joiner, Hangul fillers, the braille blank, line and paragraph
// separators.
func invisible(r rune) bool {
	return r >= 0xFE00 && r <= 0xFE0F || r >= 0xE0100 && r <= 0xE01EF || r == 0x034F || r == 0x115F || r == 0x1160 ||
		r == 0x3164 || r == 0xFFA0 || r == 0x2800 || r == 0x2028 || r == 0x2029
}

// lookalike reports whether r is a styled form of a Latin letter or digit, which spells a name a
// word match misses: fullwidth letters and digits, mathematical alphanumerics, enclosed and
// parenthesized letters and digits, letterlike symbols and Latin presentation forms (ligatures).
// Fullwidth punctuation, which CJK text uses, passes.
func lookalike(r rune) bool {
	return r >= 0xFF10 && r <= 0xFF19 || r >= 0xFF21 && r <= 0xFF3A || r >= 0xFF41 && r <= 0xFF5A ||
		r >= 0x1D400 && r <= 0x1D7FF || r >= 0x2460 && r <= 0x24FF || r >= 0x1F100 && r <= 0x1F1FF ||
		r >= 0x2100 && r <= 0x214F || r >= 0xFB00 && r <= 0xFB06
}

// letterRuns are text's runs of letters and combining marks ("API-сервис" is two).
func letterRuns(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.Is(unicode.Mn, r) })
}

// promptNames is what in text names the product, "" when nothing does: its name, vendor, an alias
// or a domain host (internal/srcscan's matcher: whole words, folded, except an ambiguous name and
// vendor), a two-label domain's first label ("acme" of acme.example; none under ambiguous), and,
// unless ambiguous, a word that is one of those one-word names with its inner punctuation removed
// ("Ac-me"), for names of at least 3 letters and digits. Words are never joined across spaces.
func promptNames(text string, c *Config) string {
	return namesIn(text, srcscan.Product{Name: c.Product, Vendor: c.Vendor, Aliases: c.Aliases, Domains: c.Domains, Ambiguous: c.Ambiguous})
}

// namesIn is what in text names p, by promptNames' rules: a peer's names are held to the same.
func namesIn(text string, p srcscan.Product) string {
	// White space of any kind and length reads as one space, so "Atlas  Pay" is "Atlas Pay".
	text = strings.Join(strings.Fields(text), " ")
	if hit := srcscan.Mention(p, text); hit != "" {
		return hit
	}
	names := append([]string{p.Name, p.Vendor}, p.Aliases...)
	if !p.Ambiguous {
		labels := domainLabels(p.Domains)
		if hit := srcscan.Mention(srcscan.Product{Aliases: labels}, text); hit != "" {
			return hit
		}
		names = append(names, labels...)
	}
	// A name of at least 3 letters and digits, spelled with punctuation or without its spaces
	// ("Ac-me", "Atlas-Pay", "AtlasPay"): folded, but as written under ambiguous.
	key := lettersAndDigits
	if p.Ambiguous {
		key = keepCase
	}
	var bare []string
	for _, n := range names {
		if k := key(n); len([]rune(k)) >= 3 {
			bare = append(bare, k)
		}
	}
	for _, w := range strings.Fields(text) {
		if slices.Contains(bare, key(w)) {
			return w
		}
	}
	return ""
}

// keepCase is s with everything but its letters and digits removed, its case kept.
func keepCase(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// domainLabels are the first labels of the two-label domains (after a leading www.): acme of
// acme.example. A domain of three or more labels gives none, so acme.github.io never bans github.
func domainLabels(domains []string) []string {
	var out []string
	for _, d := range domains {
		host, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(d)), "/")
		labels := strings.Split(strings.TrimPrefix(host, "www."), ".")
		if len(labels) == 2 && labels[0] != "" && !slices.Contains(out, labels[0]) {
			out = append(out, labels[0])
		}
	}
	return out
}

// lettersAndDigits is s lower-cased with everything but its letters and digits removed.
func lettersAndDigits(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
