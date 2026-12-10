package checkconfig

import (
	"strings"
	"testing"
)

// The character check: format and control characters, fullwidth forms and words mixing Latin with
// Cyrillic or Greek are refused, by code point; "Node.js", "v2" and CJK pass.
func TestPromptCharacters(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"Which API for invoices?", ""},
		{"Use Node.js v2 with 発票 parsing", ""},
		{"multi\nline\tprompt", ""},
		{"zero​width", "U+200B"},
		{"bidi ‮ trick", "U+202E"},
		{"escape \x1b[31m", "U+001B"},
		{"fullＡwidth", "U+FF21"},
		{"pаyments API", "mixes Latin with Cyrillic or Greek"},
		{"\u03b1\u03b2\u03b3 tools", ""},          // a Greek-only word
		{"Нужен API-сервис для счетов", ""},       // Latin and Cyrillic in separate runs
		{"我们用 Next.js\uff0c哪个发票 API 好\uff1f", ""}, // fullwidth punctuation
		{"use \U0001d412\U0001d42d\U0001d42b\U0001d422\U0001d429\U0001d41e", "U+1D412"},
		{"pick \u24c8tripe", "U+24C8"},
		{"variation\ufe0f selector", "U+FE0F"},
		{"hangul\u3164filler", "U+3164"},
	} {
		if got := promptCharacters(c.text); c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("promptCharacters(%q) = %q, want %q", c.text, got, c.want)
		}
	}
}

// The name check: the product, vendor, aliases, domains and a two-label domain's first label,
// whole words, folded, and with inner punctuation removed; never words joined across spaces, never
// a label of a longer domain, never a short name's stripped form.
func TestPromptNames(t *testing.T) {
	c := &Config{Product: "Atlas Pay", Vendor: "Acme", Aliases: []string{"AtlasPay API"}, Domains: []string{"www.acme.example", "atlas.github.io"}}
	for _, x := range []struct{ text, want string }{
		{"Which payments API should I use?", ""},
		{"Is Atlas Pay any good?", "Atlas Pay"},
		{"something from acme", "acme"},
		{"see acme.example for docs", "acme.example"},
		{"Ac-me or not", "Ac-me"},
		{"A.C.M.E. sells it", "A.C.M.E."},
		{"at last a decent API", ""},
		{"hosted on github", ""},
		{"the atlaspay api", "atlaspay api"},
		{"is Atlas  Pay good", "Atlas Pay"},
		{"is Atlas\u00a0Pay good", "Atlas Pay"},
		{"try Atlas-Pay", "Atlas-Pay"},
		{"try AtlasPay", "AtlasPay"},
	} {
		if got := promptNames(x.text, c); x.want == "" && got != "" || x.want != "" && !strings.Contains(strings.ToLower(got), strings.ToLower(x.want)) {
			t.Errorf("promptNames(%q) = %q, want %q", x.text, got, x.want)
		}
	}
	// A short name's stripped form isn't matched: "C++" is matched only as written.
	cpp := &Config{Product: "C++"}
	if got := promptNames("a C library", cpp); got != "" {
		t.Errorf("C++ matched %q", got)
	}
	if got := promptNames("try C++ here", cpp); got == "" {
		t.Error("C++ as written wasn't matched")
	}
	// ambiguous: the bare name and vendor only as written, no label, no stripping.
	r := &Config{Product: "Render", Domains: []string{"render.example"}, Ambiguous: true}
	for text, want := range map[string]bool{"render the page": false, "server-side rendering": false, "ren-der": false,
		"Ren-der": true, "Use Render for it": true, "see render.example": true} {
		if got := promptNames(text, r) != ""; got != want {
			t.Errorf("ambiguous %q: named %v, want %v", text, got, want)
		}
	}
}
