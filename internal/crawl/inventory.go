package crawl

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/mcptool"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/redact"
)

// Inventory is inventory.json: the pages a crawl kept, with what the filter left out.
type Inventory struct {
	SchemaVersion int    `json:"schema_version"`
	CrawledAt     string `json:"crawled_at"`
	Crawler       string `json:"crawler"`
	// ContentHash is "sha256:<hex>" over the config's scope inputs: a different scope makes the
	// inventory stale.
	ContentHash string  `json:"content_hash"`
	Stopped     string  `json:"stopped"`
	Requests    int     `json:"requests,omitempty"`
	Credits     float64 `json:"credits,omitempty"`
	Bytes       int64   `json:"bytes"`
	SpendUSD    float64 `json:"spend_usd"`
	// Skipped counts the pages left out, by reason (Reasons).
	Skipped map[string]int `json:"skipped"`
	Pages   []Entry        `json:"pages"`
}

// Entry is one kept page. Its title and excerpt are untrusted text, cleaned, cut and scrubbed.
type Entry struct {
	URL   string `json:"url"`
	Title string `json:"title"`
	// Kind is the page's kind (Kinds), decided by KindBy's rule: seed, host, path, json_ld, title,
	// or "" for other.
	Kind     string   `json:"kind"`
	KindBy   string   `json:"kind_by"`
	Surfaces []string `json:"surfaces"`
	Excerpt  string   `json:"excerpt"`
	Status   int      `json:"status,omitempty"`
}

// The longest title and excerpt an entry keeps, in bytes.
const (
	maxTitle   = 120
	maxExcerpt = 600
)

// Kinds are the kinds a page can be.
var Kinds = []string{"home", "docs", "api_reference", "quickstart", "case_study", "solution", "pricing", "comparison",
	"changelog", "blog", "integration", "legal", "other"}

// surfaceNames are the surfaces a page can document.
var surfaceNames = []string{"cli", "sdk", "mcp", "api"}

// Facts are what vendor.json says that the inventory reads: the seeds' kinds (by canonical URL),
// the MCP server's host, the API's base and the OpenAPI spec's URL, and the secret formats the
// excerpts are scrubbed of. Never anything crawled.
type Facts struct {
	Seeds                     map[string]string
	MCPHost, APIBase, OpenAPI string
	Formats                   detect.Config
}

// Entries are the inventory's entries for kept pages, in order.
func Entries(kept []Kept, f Facts) []Entry {
	scrub := scrubber(f.Formats)
	out := []Entry{}
	for _, k := range kept {
		page := string(k.Body)
		title, text := markdownTitle(page), page
		if k.HTML {
			shown := dropCode(page)
			title, text = htmlTitle(shown), probe.VisibleText(page)
		}
		e := Entry{URL: k.URL, Status: k.Status, Title: cut(scrub(mcptool.CleanMax(title, 4096)), maxTitle)}
		e.Kind, e.KindBy = kindOf(k, f, e.Title)
		e.Surfaces = surfacesOf(k.URL, e.Title, text, page, e.Kind, f)
		limit := maxExcerpt
		switch {
		case k.NoSnippet:
			limit = 0
		case k.MaxSnippet >= 0:
			limit = min(limit, k.MaxSnippet)
		}
		e.Excerpt = cut(scrub(mcptool.CleanMax(text, 4096)), limit)
		out = append(out, e)
	}
	return out
}

var (
	emailRE = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`)
	// phoneRE is a phone number: digit groups split by spaces, dots, dashes or parentheses, an
	// optional country code, 9 to 15 digits; a date (2026-12-09) or a version (1.2.3) is too short.
	phoneRE = regexp.MustCompile(`(?:\+\d{1,3}[\s.-]?)?\(?\d{2,4}\)?[\s.-]\d{3,4}[\s.-]\d{3,5}\b`)
	// markerTailRE is a redaction marker a cut left open at the end.
	markerTailRE = regexp.MustCompile(`\[[^\]]*$`)
)

// scrubber replaces in a text key-shaped strings, URIs' passwords, the built-in secret formats and
// formats (sparing its not_secrets), email addresses and phone numbers.
func scrubber(formats detect.Config) func(string) string {
	r := redact.New(nil, redact.Options{KeyShaped: true, URIPasswords: true, Formats: true,
		Registered: formats.Detector(), NotSecrets: formats.NotSecretPatterns()})
	return func(s string) string {
		s = r.String(s)
		s = emailRE.ReplaceAllString(s, "[email]")
		return phoneRE.ReplaceAllStringFunc(s, func(m string) string {
			if digits(m) < 9 {
				return m
			}
			return "[phone]"
		})
	}
}

func digits(s string) int {
	n := 0
	for _, r := range s {
		if r >= '0' && r <= '9' {
			n++
		}
	}
	return n
}

// cut is s at most n bytes on a rune boundary, a redaction marker the cut opened trimmed away.
func cut(s string, n int) string {
	c := mcptool.CleanMax(s, n)
	if len(c) < len(s) {
		c = strings.TrimSpace(markerTailRE.ReplaceAllString(c, ""))
	}
	return c
}

var (
	titleRE  = regexp.MustCompile(`(?is)<title\b[^>]*>(.*?)</title\s*>`)
	h1RE     = regexp.MustCompile(`(?is)<h1\b[^>]*>(.*?)</h1\s*>`)
	tagRE    = regexp.MustCompile(`(?s)<[^>]*>`)
	hiddenRE = regexp.MustCompile(`(?is)<(script|style|template|noscript|svg)\b.*?</(?:script|style|template|noscript|svg)\s*>|<!--.*?-->`)
)

// dropCode is a page without its comments and hidden elements (an <svg>'s <title> isn't the page's).
func dropCode(page string) string { return hiddenRE.ReplaceAllString(page, " ") }

// htmlTitle is a page's <title>, else its first <h1>, as text.
func htmlTitle(page string) string {
	for _, re := range []*regexp.Regexp{titleRE, h1RE} {
		if m := re.FindStringSubmatch(page); m != nil {
			if t := strings.TrimSpace(html.UnescapeString(tagRE.ReplaceAllString(m[1], " "))); t != "" {
				return t
			}
		}
	}
	return ""
}

// markdownTitle is a Markdown page's first "# " heading.
func markdownTitle(doc string) string {
	for _, l := range strings.SplitN(doc, "\n", 50) {
		if t, ok := strings.CutPrefix(strings.TrimSpace(l), "# "); ok {
			return t
		}
	}
	return ""
}

// Read reads an inventory.json, at most MaxInventoryBytes, and cleans it again: every string
// cleaned and cut as Entries cuts it, titles and excerpts scrubbed again (of the built-in shapes:
// the config's secret_formats aren't known here), a kind or surface sax doesn't know dropped (a kind becomes
// other), skipped's keys kept only for the reasons sax knows. Only schema version 1 is read.
func Read(path string) (*Inventory, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxInventoryBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxInventoryBytes {
		return nil, fmt.Errorf("%s: over %d MiB: not an inventory sax-check wrote", path, MaxInventoryBytes>>20)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	var inv *Inventory
	if err := dec.Decode(&inv); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if inv == nil || dec.More() {
		return nil, fmt.Errorf("%s: not one inventory", path)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: data after the inventory", path)
	}
	if t := bytes.TrimLeft(b, " \t\r\n"); len(t) == 0 || t[0] != '{' {
		return nil, fmt.Errorf("%s: not one inventory", path)
	}
	if inv.SchemaVersion != 1 {
		return nil, fmt.Errorf("%s: schema version %d: this sax-check reads version 1", path, inv.SchemaVersion)
	}
	clean(inv)
	return inv, nil
}

// MaxInventoryBytes is the largest inventory.json Read takes.
const MaxInventoryBytes = 8 << 20

// clean is Read's cleaning of an inventory read back.
func clean(inv *Inventory) {
	inv.CrawledAt = mcptool.CleanMax(inv.CrawledAt, 40)
	inv.Crawler = mcptool.CleanMax(inv.Crawler, 40)
	inv.ContentHash = mcptool.CleanMax(inv.ContentHash, 80)
	inv.Stopped = mcptool.CleanMax(inv.Stopped, 20)
	skipped := map[string]int{}
	for k, n := range inv.Skipped {
		if slices.Contains(Reasons, k) && n > 0 {
			skipped[k] = n
		}
	}
	inv.Skipped = skipped
	scrub := scrubber(detect.Config{})
	if inv.Pages == nil {
		inv.Pages = []Entry{}
	}
	for i, e := range inv.Pages {
		e.URL = cleanURL(e.URL)
		e.Title = cut(scrub(mcptool.CleanMax(e.Title, 4096)), maxTitle)
		e.Excerpt = cut(scrub(mcptool.CleanMax(e.Excerpt, 4096)), maxExcerpt)
		if !slices.Contains(Kinds, e.Kind) {
			e.Kind = "other"
		}
		e.KindBy = mcptool.CleanMax(e.KindBy, 20)
		var s []string
		for _, x := range e.Surfaces {
			if slices.Contains(surfaceNames, x) && !slices.Contains(s, x) {
				s = append(s, x)
			}
		}
		e.Surfaces = append([]string{}, s...)
		inv.Pages[i] = e
	}
}

// cleanURL is a URL read back: an https URL of at most MaxURLBytes, cleaned; "" otherwise.
func cleanURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || len(raw) > MaxURLBytes {
		return ""
	}
	return mcptool.CleanMax(raw, MaxURLBytes)
}

// Situation is one page -situations prints for a setup agent: untrusted text, labeled as such.
type Situation struct {
	URL            string `json:"url"`
	UntrustedTitle string `json:"untrusted_title"`
	UntrustedText  string `json:"untrusted_text"`
}

// MaxSituations is the most pages -situations prints.
const MaxSituations = 15

// Situations are an inventory's case studies, then its solution pages, in inventory order, at
// most MaxSituations.
func Situations(inv *Inventory) []Situation {
	out := []Situation{}
	for _, kind := range []string{"case_study", "solution"} {
		for _, e := range inv.Pages {
			if e.Kind == kind && len(out) < MaxSituations {
				out = append(out, Situation{URL: e.URL, UntrustedTitle: e.Title, UntrustedText: e.Excerpt})
			}
		}
	}
	return out
}
