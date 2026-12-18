package saxcmd

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/checkcatalog"
)

// acmedocs is crawlkit's config moved to the product the web tool records name.
func acmedocs(t *testing.T) *Config {
	t.Helper()
	c := crawlkit(t)
	c.Product, c.Domains, c.Home, c.Docs = "Acmedocs", []string{"acmedocs.example"}, "https://acmedocs.example/", []string{"https://docs.acmedocs.example/"}
	c.API.Base = "https://api.acmedocs.example"
	return c
}

// The pack counts what the proxy saw (docs_read_n) and what the agent's own web tools found on
// the model provider's side (docs_found_n, docs_searches_n) apart, each harness as its runs record
// it.
func TestPackDocsFoundPerHarness(t *testing.T) {
	c := acmedocs(t)
	for _, tc := range []struct {
		golden                string
		read, found, searches int
		query                 string
	}{
		{"webtools-claude-code", 5, 4, 1, "acmedocs MCP server docs tools create_flow run flow"},
		{"webtools-codex", 0, 5, 2, "site:docs.acmedocs.example bulk enrich company micro webhook charge_credits"},
		{"webtools-agy", 0, 1, 4, "site:developer.acmedocs.example \"evaluation_completed\" webhook payload JSON"},
	} {
		p := packOf(t, c, modeKeyed, tc.golden)
		if p.DocsReadN != tc.read || p.DocsFoundN == nil || *p.DocsFoundN != tc.found || p.DocsSearchesN == nil || *p.DocsSearchesN != tc.searches {
			t.Errorf("%s: read %d, found %v, searches %v", tc.golden, p.DocsReadN, p.DocsFoundN, p.DocsSearchesN)
		}
		if !strings.Contains(strings.Join(p.DocsQueries, "\n"), tc.query) || len(p.DocsQueries) > 5 {
			t.Errorf("%s: queries %q", tc.golden, p.DocsQueries)
		}
	}
}

// used-docs says what the proxy saw and what the agent's own web tools found in two rows, never
// one sum; a pack judged before the second was counted says so rather than "found none".
func TestUsedDocsRows(t *testing.T) {
	n := func(i int) *int { return &i }
	rep := keyedReport(t,
		Pack{DocsReadN: 2, DocsFoundN: n(0), DocsSearchesN: n(0)},
		Pack{DocsFoundN: n(3), DocsSearchesN: n(5), Searched: true},
		Pack{DocsFoundN: n(0), DocsSearchesN: n(1), Searched: true},
		Pack{})
	var texts []string
	for _, f := range findings(rep, checkcatalog.UsedDocs) {
		texts = append(texts, f.Text)
	}
	all := strings.Join(texts, "\n")
	for _, want := range []string{
		"opened the vendor's docs before or while working (through sax's proxy): Claude Code: read docs 1/4, read none 3/4",
		"found the vendor's docs with its own web tools, unseen by sax's proxy: Claude Code: found docs 1/4, found none 1/4, not counted (judged before it was) 1/4, searched the docs, found none 1/4",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("no row %q in\n%s", want, all)
		}
	}
	// Packs from before the count, or runs that never searched or found anything: no second row.
	rep = keyedReport(t, Pack{DocsReadN: 1}, Pack{})
	for _, f := range findings(rep, checkcatalog.UsedDocs) {
		if strings.Contains(f.Text, "own web tools") {
			t.Errorf("a row without any count: %q", f.Text)
		}
	}
}
