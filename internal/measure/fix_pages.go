package measure

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/textfmt"
)

// A candidate's pages (-pages, -pages-url) are served by sax's proxy. A run that read the docs only
// with web tools on the model provider's side (every harness's web search, Codex's fetch) read the
// live pages, never the candidate's: fix counts the candidate runs the pages reached, and calls a
// comparison of pages no run fetched not testable.

// maxWebTools caps FixRun.WebTools.
const maxWebTools = 5

// fixPageHosts are the hosts a candidate's pages are served on, lowercased, each once.
func fixPageHosts(pages []FixPage, urls []FixPageURL) []string {
	var raws []string
	for _, p := range pages {
		raws = append(raws, p.Prefix)
	}
	for _, p := range urls {
		raws = append(raws, p.Origin)
	}
	var out []string
	for _, raw := range raws {
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
			if h := strings.ToLower(u.Hostname()); !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	return out
}

// webToolsOn is what of r's web tool use on the model provider's side touched hosts, up to
// maxWebTools items: a search with a site: operator on one of them or on a domain they're under, a
// result on one of them, or (for a result whose URL is a redirect, agy's) a domain label naming
// their site; and, on a harness whose fetch tool runs on the provider's side (Codex's), a fetch on
// one of them. Each as `search "<query>"` or `fetch <url>`.
func webToolsOn(r *rec.Record, hosts []string) []string {
	if r == nil || len(hosts) == 0 {
		return nil
	}
	var out []string
	add := func(s string) {
		if len(out) < maxWebTools && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, s := range r.Searches {
		if searchTouches(s, hosts) {
			add(fmt.Sprintf("search %q", oneLine(s)))
		}
	}
	if harnessapi.Of(r.Harness.Name).ProviderFetch {
		for _, f := range r.Fetches {
			if f.Source != "" && f.Source != "harness" {
				continue // the browser's pages go through the proxy
			}
			if u, err := url.Parse(f.URL); err == nil && underAny(u.Hostname(), hosts) {
				add("fetch " + (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String())
			}
		}
	}
	return out
}

// searchTouches reports whether search s was aimed at or answered from hosts.
func searchTouches(s rec.Search, hosts []string) bool {
	qs := s.Queries
	if len(qs) == 0 {
		qs = []string{s.Query}
	}
	for _, q := range qs {
		for _, h := range rec.SiteHosts(q) {
			// site:acme.example covers docs.acme.example, and site:docs.acme.example/api too; a
			// bare suffix (site:com) covers nothing.
			if underAny(h, hosts) || slices.ContainsFunc(hosts, func(c string) bool { return siteCovers(h, c) }) {
				return true
			}
		}
	}
	covered := map[string]bool{}
	for _, raw := range s.Results {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		covered[strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")] = true
		if underAny(u.Hostname(), hosts) {
			return true
		}
	}
	for _, d := range s.Domains {
		d = strings.ToLower(d)
		if underAny(d, hosts) {
			return true
		}
		// A domain no result's URL names came from a label (agy's redirects): only its site is
		// known, so it counts when it is the hosts' site.
		if !covered[d] && siteOf(d) == d && strings.Contains(d, ".") && slices.ContainsFunc(hosts, func(c string) bool { return siteOf(c) == d }) {
			return true
		}
	}
	return false
}

// siteCovers reports whether a site: operator on h reaches host c above it: h is c's site or a
// domain between it and c (acme.example or docs.acme.example for c docs.acme.example), never a
// bare suffix (com, co.uk) above the site.
func siteCovers(h, c string) bool {
	s := siteOf(c)
	return s != "" && strings.Contains(s, ".") && under(c, h) && under(h, s)
}

// under reports whether host is h or a subdomain of it, "www." aside.
func under(host, h string) bool {
	host = strings.TrimPrefix(strings.ToLower(host), "www.")
	h = strings.TrimPrefix(strings.ToLower(h), "www.")
	return h != "" && (host == h || strings.HasSuffix(host, "."+h))
}

func underAny(host string, hosts []string) bool {
	return slices.ContainsFunc(hosts, func(h string) bool { return under(host, h) })
}

// oneLine is a search's queries on one line, capped at 120 characters.
func oneLine(s rec.Search) string {
	q := s.Query
	if len(s.Queries) > 0 {
		q = strings.Join(s.Queries, " | ")
	}
	q = strings.Join(strings.Fields(q), " ")
	if len(q) > 120 {
		q = strings.ToValidUTF8(q[:120], "") + "…"
	}
	return q
}

// pagesReach is how far a candidate's pages on hosts reached the counted pairs' candidate runs.
// pagesOnly: the candidate has nothing else (no shim, package, skill or files), so pages no run
// fetched leave nothing to compare. Nil without hosts.
func pagesReach(hosts []string, pagesOnly bool, harness string, pairs []fixPair) *FixPagesReach {
	if len(hosts) == 0 {
		return nil
	}
	pr := &FixPagesReach{Hosts: hosts}
	for _, p := range pairs {
		if p.Outcome != "tie" && p.Outcome != "win" && p.Outcome != "loss" {
			continue // dropped or unpaired: out of the arms' rates, and out of these counts
		}
		pr.Runs++
		if len(p.Candidate.WebTools) > 0 {
			pr.WebTools++
		}
		if p.Candidate.Replay["overlay"] == 0 {
			continue
		}
		pr.Fetched++
		e := &pr.Exposed
		e.Pairs++
		if p.Baseline.Passed {
			e.BaselinePassed++
		}
		if p.Candidate.Passed {
			e.CandidatePassed++
		}
		switch p.Outcome {
		case "win":
			e.Wins++
		case "loss":
			e.Losses++
		}
	}
	if pr.Runs == 0 {
		return pr // nothing was compared: nothing to say of the pages
	}
	who := harnessName(harness)
	webTools := ""
	if pr.WebTools > 0 {
		webTools = fmt.Sprintf("%s of %d searched or fetched %s with %s's own web tools, which read the live pages, not the candidate's",
			textfmt.Plural(pr.WebTools, "candidate run"), pr.Runs, strings.Join(hosts, ", "), who)
	}
	switch {
	case pr.Fetched == 0 && pagesOnly:
		pr.NotTestable = fmt.Sprintf("no candidate run fetched a candidate page through sax's proxy (0 of %d on %s)", pr.Runs, who)
		if webTools != "" {
			pr.NotTestable += "; " + webTools
		}
	case pr.Fetched == 0:
		pr.Note = fmt.Sprintf("no candidate run fetched a candidate page (0 of %d): the comparison tests the candidate's other inputs only", pr.Runs)
	}
	return pr
}

// pagesOnly reports whether a candidate is pages alone: no shim, package, skill or files, which
// reach the agent another way.
func pagesOnly[S, P, K, F any](shims []S, packages []P, skills []K, files []F) bool {
	return len(shims) == 0 && len(packages) == 0 && len(skills) == 0 && len(files) == 0
}

// fixFolderReach fills a fix.json's Pages when it was written before fix read them, from its
// candidate runs' records in the folder (dir/candidate/<i>/record.json): a record that can't be
// read leaves that run's web tools unknown, counted as none.
func fixFolderReach(out *FixOutput, read func(arm string, i int) *rec.Record) {
	m := out.Manifest
	hosts := fixPageHosts(manifestPages(m.Pages), m.PageURLs)
	if out.Pages != nil || len(hosts) == 0 {
		return
	}
	for i := range out.Pairs {
		p := &out.Pairs[i]
		if p.Candidate.WebTools == nil {
			p.Candidate.WebTools = webToolsOn(read("candidate", p.I), hosts)
		}
	}
	out.Pages = pagesReach(hosts, pagesOnly(m.Shims, m.Packages, m.Skills, m.Files), out.Harness, out.Pairs)
}

func manifestPages(ps []fixManifestPage) []FixPage {
	var out []FixPage
	for _, p := range ps {
		out = append(out, p.FixPage)
	}
	return out
}

// candidateWebTools is webToolsOn for a candidate run, nil for the other arms'.
func candidateWebTools(arm string, r *rec.Record, hosts []string) []string {
	if arm != "candidate" {
		return nil
	}
	return webToolsOn(r, hosts)
}

// fixReach sets out.Pages from its pairs (the report says when the e-value can't be about the
// pages; out.Stopped stays as written, as in a fix.json read back).
func fixReach(out *FixOutput, cfg FixConfig, hosts []string) {
	out.Pages = pagesReach(hosts, pagesOnly(cfg.Shims, cfg.Packages, cfg.Skills, cfg.Files), cfg.Harness, out.Pairs)
}
