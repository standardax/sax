package crawl

import (
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/probe"
)

// pathKinds are the URL-path rules for a page's kind, first match wins: a path segment (a page
// suffix such as .html aside) naming the kind.
var pathKinds = []struct {
	kind string
	segs []string
}{
	{"quickstart", []string{"quickstart", "quick-start", "getting-started", "get-started"}},
	{"api_reference", []string{"api-reference", "reference", "api", "api-docs"}},
	{"case_study", []string{"customers", "customer-stories", "case-studies", "case-study", "success-stories"}},
	{"solution", []string{"solutions", "use-cases", "industries"}},
	{"pricing", []string{"pricing", "plans"}},
	{"comparison", []string{"vs", "compare", "comparison", "comparisons", "alternatives"}},
	{"changelog", []string{"changelog", "release-notes", "releases", "whats-new"}},
	{"blog", []string{"blog", "news", "articles"}},
	{"integration", []string{"integrations", "integration"}},
	{"legal", []string{"legal", "terms", "privacy", "tos", "dpa", "cookies", "cookie-policy", "privacy-policy", "terms-of-service"}},
	{"docs", []string{"docs", "documentation", "guides", "guide", "learn", "tutorials", "tutorial"}},
}

// docsHosts are the first labels of a docs host.
var docsHosts = []string{"docs", "developers", "developer", "dev", "doc"}

// jsonLDKinds are the JSON-LD types that decide a kind, by priority.
var jsonLDKinds = []struct{ typ, kind string }{
	{"APIReference", "api_reference"}, {"TechArticle", "docs"}, {"BlogPosting", "blog"}, {"NewsArticle", "blog"},
}

// titleKinds are the title words that decide a kind, first match wins.
var titleKinds = []struct {
	kind  string
	words []string
}{
	{"pricing", []string{"pricing"}},
	{"changelog", []string{"changelog", "release notes"}},
	{"case_study", []string{"case study", "customer story"}},
	{"comparison", []string{" vs ", " vs. ", "alternative to", "alternatives to"}},
	{"quickstart", []string{"quickstart", "quick start", "getting started"}},
	{"api_reference", []string{"api reference"}},
	{"legal", []string{"privacy policy", "terms of service", "terms of use"}},
	{"integration", []string{"integration"}},
	{"docs", []string{"documentation"}},
}

// kindOf is a kept page's kind and the rule that decided it: the seed it is (a leading www. aside),
// the path rules, a docs host, its JSON-LD types, its title's words; else other.
func kindOf(k Kept, f Facts, title string) (string, string) {
	if kind, ok := f.Seeds[k.URL]; ok {
		return kind, "seed"
	}
	for u, kind := range f.Seeds {
		if wwwAside(u) == wwwAside(k.URL) {
			return kind, "seed"
		}
	}
	u, _ := url.Parse(k.URL)
	segs := strings.Split(strings.ToLower(u.EscapedPath()), "/")
	for i, s := range segs {
		segs[i] = pageSuffixRE.ReplaceAllString(s, "")
	}
	for _, r := range pathKinds {
		for _, s := range segs {
			if slices.Contains(r.segs, s) || r.kind == "comparison" && (strings.HasPrefix(s, "vs-") || strings.Contains(s, "-vs-")) {
				return r.kind, "path"
			}
		}
	}
	if label, _, _ := strings.Cut(strings.TrimPrefix(u.Hostname(), "www."), "."); slices.Contains(docsHosts, label) {
		return "docs", "host"
	}
	if k.HTML {
		types := probe.JSONLDTypes(string(k.Body))
		for _, j := range jsonLDKinds {
			if slices.Contains(types, j.typ) {
				return j.kind, "json_ld"
			}
		}
	}
	t := " " + strings.ToLower(title) + " "
	for _, r := range titleKinds {
		for _, w := range r.words {
			if strings.Contains(t, w) {
				return r.kind, "title"
			}
		}
	}
	return "other", ""
}

// wwwAside is a URL without a leading www. on its host.
func wwwAside(u string) string { return strings.Replace(u, "://www.", "://", 1) }

var (
	cliPathRE    = regexp.MustCompile(`(^|/)cli(/|$)`)
	cliTitleRE   = regexp.MustCompile(`(?i)\bcli\b|command[ -]line`)
	cliInstallRE = regexp.MustCompile(`\b(brew install|npm (?:i|install) (?:-g|--global)|npx |pipx install|go install)\b`)
	sdkPathRE    = regexp.MustCompile(`(^|/)(sdks?|libraries|client-libraries)(/|$)`)
	sdkInstallRE = regexp.MustCompile(`\b(npm (?:i|install)|yarn add|pnpm add|pip install|go get|gem install|composer require|cargo add|dotnet add package)\b`)
	mcpPathRE    = regexp.MustCompile(`(^|/)mcp(/|$)`)
	mcpTextRE    = regexp.MustCompile(`(?i)\bmcp server\b|"mcpServers"`)
	apiPathRE    = regexp.MustCompile(`(^|/)(api|reference|api-reference)(/|$)`)
)

// surfacesOf are the surfaces a page documents (cli, sdk, mcp, api), by rules over its path, title
// and text (the visible text, and the raw page for a configuration block); vendor.json's facts
// match only when set.
func surfacesOf(rawURL, title, text, page, kind string, f Facts) []string {
	u, _ := url.Parse(rawURL)
	p := strings.ToLower(u.EscapedPath())
	has := map[string]bool{
		"cli": cliPathRE.MatchString(p) || cliTitleRE.MatchString(title) || cliInstallRE.MatchString(text),
		"sdk": sdkPathRE.MatchString(p) || sdkInstallRE.MatchString(text) && !cliInstallRE.MatchString(text),
		"mcp": mcpPathRE.MatchString(p) || mcpTextRE.MatchString(text) || mcpTextRE.MatchString(page) ||
			f.MCPHost != "" && (u.Hostname() == f.MCPHost || strings.Contains(text, "://"+f.MCPHost)),
		"api": kind == "api_reference" || apiPathRE.MatchString(p) ||
			f.APIBase != "" && strings.Contains(text, "curl") && strings.Contains(text, f.APIBase) ||
			f.OpenAPI != "" && strings.Contains(text, f.OpenAPI),
	}
	out := []string{}
	for _, s := range surfaceNames {
		if has[s] {
			out = append(out, s)
		}
	}
	return out
}
