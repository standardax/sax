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
// URL once per way it was read (query aside, its earliest), earliest first. It reads what the sandbox's proxy saw:
// the harness's own fetches where they run in the sandbox (Claude Code's WebFetch, which stops at
// a redirect to another host) and the agent's processes. A web tool that fetches from the model
// provider's side (Codex's) isn't seen. World.Prepare's, a grader's and a local MCP server's
// requests are left out, and so are an API host's (api.*, api-*) outside a docs path, robots.txt
// and sitemaps.
func Redirects(r *sax.Record, hosts ...string) []Redirect {
	var all []Redirect
	for _, q := range r.Requests().All() {
		how, ok := docsRead(q)
		if !ok || !redirectStatus(q.Status) {
			continue
		}
		loc := crossHostLocation(q)
		if loc == nil || !onHosts(q.URL.Hostname(), hosts) && !onHosts(loc.Hostname(), hosts) {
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
		// Each URL once per way it was read: a shell's redirect never hides the fetch tool's.
		u, _ := url.Parse(d.URL)
		if k := d.How + " " + missKey(u); !seen[k] {
			seen[k] = true
			out = append(out, d)
		}
	}
	return out
}

// FetchRead is one docs read by the harness's own fetch tool: its URL, and where the answer
// redirected it when that's another host ("" otherwise), each without query, fragment or user
// info.
type FetchRead struct {
	URL, Location string
}

// FetchToolReads is the harness's own fetch-tool requests (GET or HEAD, answered 2xx or with a
// redirect, not stopped)
// that read the docs: on hosts (each with its subdomains), or redirected to another host there.
// The same requests Redirects reads (API hosts outside a docs path, robots.txt and sitemaps left
// out). A harness whose web tool fetches from the model provider's side has none.
func FetchToolReads(r *sax.Record, hosts ...string) []FetchRead {
	var out []FetchRead
	for _, q := range r.Requests().All() {
		how, ok := docsRead(q)
		if !ok || how != "fetch" || !ok2xx(q.Status) && !redirectStatus(q.Status) {
			continue
		}
		u := url.URL{Scheme: q.URL.Scheme, Host: q.URL.Host, Path: q.URL.Path}
		var loc *url.URL
		if redirectStatus(q.Status) {
			loc = crossHostLocation(q)
		}
		switch {
		case loc != nil && (onHosts(q.URL.Hostname(), hosts) || onHosts(loc.Hostname(), hosts)):
			to := url.URL{Scheme: loc.Scheme, Host: loc.Host, Path: loc.Path}
			out = append(out, FetchRead{URL: u.String(), Location: to.String()})
		case onHosts(q.URL.Hostname(), hosts):
			out = append(out, FetchRead{URL: u.String()})
		}
	}
	return out
}

// docsRead reports whether q is a docs read Redirects and FetchToolReads look at, and how it was
// made: "fetch" (the harness's own fetch tool) or "shell" (a process the agent started).
// World.Prepare's, a grader's and a local MCP server's requests aren't, and neither are an API
// host's (api.*, api-*) outside a docs path, robots.txt and sitemaps.
func docsRead(q sax.Request) (how string, ok bool) {
	if q.URL == nil || stopped(q) || q.Method != "GET" && q.Method != "HEAD" {
		return "", false
	}
	how = "shell"
	switch {
	case q.Source == sax.FromHarness:
		how = "fetch"
	case q.Source == sax.FromPrepare || q.Source == sax.FromGrade || strings.HasPrefix(string(q.Source), "mcp:"):
		return "", false
	}
	if apiHost(q.URL) && !docsPath(q.URL) || crawlerFile(q.URL) {
		return "", false
	}
	return how, true
}

// crossHostLocation is where q's answer redirected it, when that's another host ("www." and
// default ports aside) over http or https; nil otherwise.
func crossHostLocation(q sax.Request) *url.URL {
	raw := ""
	for k, vs := range q.RespHeader {
		if strings.EqualFold(k, "Location") && len(vs) > 0 {
			raw = vs[0]
		}
	}
	loc, err := q.URL.Parse(strings.TrimSpace(raw))
	if raw == "" || err != nil || loc.Host == "" || loc.Scheme != "http" && loc.Scheme != "https" {
		return nil
	}
	if normHost(hostPort(q.URL)) == normHost(hostPort(loc)) {
		return nil
	}
	return loc
}

func redirectStatus(s int) bool {
	switch s {
	case 301, 302, 303, 307, 308:
		return true
	}
	return false
}
