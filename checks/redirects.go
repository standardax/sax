package checks

import (
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/standardax/sax"
)

// Redirect is one redirect to another host the agent got on a GET or HEAD.
type Redirect struct {
	// URL is what was asked for and Location where the answer sent it (resolved against URL),
	// each without its query, fragment or user info, which may carry a token.
	URL, Location string
	Status        int
	// How is "fetch" (the harness's own fetch tool) or "shell" (a process the agent started).
	How  string
	Turn string
	At   time.Duration
}

// Redirects is the redirects to another host (301, 302, 303, 307 or 308, "www." and default
// ports aside) the agent got on GETs and HEADs from or to hosts (each with its subdomains), each
// URL once (query aside, its earliest), earliest first. It reads what the sandbox's proxy saw:
// the harness's own fetches where they run in the sandbox (Claude Code's WebFetch, which stops at
// a redirect to another host) and the agent's processes. A web tool that fetches from the model
// provider's side (Codex's) isn't seen. World.Prepare's, a grader's and a local MCP server's
// requests are left out, and so are an API host's (api.*, api-*) outside a docs path, robots.txt
// and sitemaps.
func Redirects(r *sax.Record, hosts ...string) []Redirect {
	var all []Redirect
	for _, q := range r.Requests().All() {
		if q.URL == nil || stopped(q) || q.Method != "GET" && q.Method != "HEAD" || !redirectStatus(q.Status) {
			continue
		}
		how := "shell"
		switch {
		case q.Source == sax.FromHarness:
			how = "fetch"
		case q.Source == sax.FromPrepare || q.Source == sax.FromGrade || strings.HasPrefix(string(q.Source), "mcp:"):
			continue
		}
		if apiHost(q.URL) && !docsPath(q.URL) || crawlerFile(q.URL) {
			continue
		}
		raw := ""
		for k, vs := range q.RespHeader {
			if strings.EqualFold(k, "Location") && len(vs) > 0 {
				raw = vs[0]
			}
		}
		loc, err := q.URL.Parse(strings.TrimSpace(raw))
		if raw == "" || err != nil || loc.Host == "" || loc.Scheme != "http" && loc.Scheme != "https" {
			continue
		}
		if normHost(hostPort(q.URL)) == normHost(hostPort(loc)) {
			continue
		}
		if !onHosts(q.URL.Hostname(), hosts) && !onHosts(loc.Hostname(), hosts) {
			continue
		}
		u := url.URL{Scheme: q.URL.Scheme, Host: q.URL.Host, Path: q.URL.Path}
		to := url.URL{Scheme: loc.Scheme, Host: loc.Host, Path: loc.Path}
		all = append(all, Redirect{URL: u.String(), Location: to.String(), Status: q.Status, How: how, Turn: q.Turn, At: q.At})
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].At < all[j].At })
	var out []Redirect
	seen := map[string]bool{}
	for _, d := range all {
		u, _ := url.Parse(d.URL)
		if k := missKey(u); !seen[k] {
			seen[k] = true
			out = append(out, d)
		}
	}
	return out
}

func redirectStatus(s int) bool {
	switch s {
	case 301, 302, 303, 307, 308:
		return true
	}
	return false
}
