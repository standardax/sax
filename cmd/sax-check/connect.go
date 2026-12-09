package main

import (
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/redact"
)

// secondLevels are labels that, below a two-letter country code, belong to the public suffix
// (co.uk, com.au, co.jp), not to the vendor's name.
var secondLevels = map[string]bool{"co": true, "com": true, "net": true, "org": true, "gov": true, "edu": true,
	"ac": true, "or": true, "ne": true, "go": true}

// sharedHosting are suffixes many companies' hosts share (a docs platform, a hosting platform's
// own domain): under one, a host's registered domain is the configured host itself, so another
// company's name there is never the vendor's.
var sharedHosting = []string{"github.io", "gitbook.io", "readme.io", "readthedocs.io", "mintlify.app", "vercel.app",
	"netlify.app", "pages.dev", "workers.dev", "fly.dev", "herokuapp.com", "onrender.com", "run.app", "amazonaws.com",
	"cloudfront.net", "azurewebsites.net", "web.app", "firebaseapp.com", "notion.site", "webflow.io", "framer.app",
	"supabase.co", "appspot.com", "azure-api.net", "cloudfunctions.net", "netlify.com", "glitch.me", "replit.app"}

// registered is a host's registered domain, as sax approximates the public suffix list (the module
// takes no dependency): its last two labels, or three when the second-to-last is a common second
// level under a two-letter country code (vendor.co.uk). A host on a shared hosting platform
// (sharedHosting) is its own registered domain. "" for an IP address or a one-label host.
func registered(host string) string {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	if _, err := netip.ParseAddr(h); err == nil || h == "" {
		return ""
	}
	labels := strings.Split(h, ".")
	if len(labels) < 2 {
		return ""
	}
	for _, s := range sharedHosting {
		if strings.HasSuffix(h, "."+s) {
			return h
		}
	}
	n := 2
	if len(labels) >= 3 && len(labels[len(labels)-1]) == 2 && secondLevels[labels[len(labels)-2]] {
		n = 3
	}
	return strings.Join(labels[len(labels)-n:], ".")
}

// vendorDomains are the registered domains of api.base's and api.hosts' hosts, home's, the docs
// roots' and the MCP server's: sorted, each once.
func (c *Config) vendorDomains() []string {
	var raw []string
	if c.API != nil {
		raw = append(raw, c.API.Base)
		for _, h := range c.API.Hosts {
			raw = append(raw, "https://"+h)
		}
	}
	raw = append(append(raw, c.Home, c.MCP), c.Docs...)
	var out []string
	for _, s := range raw {
		u, err := url.Parse(s)
		if err != nil {
			continue
		}
		if d := registered(u.Hostname()); d != "" && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out
}

// hostLooks says whether a host that doesn't exist looked like the API's or the docs': "API" when
// it's under a configured API host or a label's word is "api" (searchapi-prod, api-eu), "docs"
// when it's under a docs host or a label's word is "doc", "docs", "dev", "developer(s)" or
// "reference"; "" otherwise. A configured host that is its own registered domain (vendor.example)
// isn't a parent: every host would be under it.
func (c *Config) hostLooks(host string) string {
	under := func(raw []string) bool {
		for _, s := range raw {
			u, err := url.Parse(s)
			if err != nil || u.Hostname() == "" {
				continue
			}
			p := strings.ToLower(u.Hostname())
			if p != registered(p) && strings.HasSuffix(host, "."+p) {
				return true
			}
		}
		return false
	}
	var api []string
	if c.API != nil {
		api = append(api, c.API.Base)
		for _, h := range c.API.Hosts {
			api = append(api, "https://"+h)
		}
	}
	words := map[string]bool{}
	sub := strings.TrimSuffix(host, registered(host))
	for _, w := range strings.FieldsFunc(sub, func(r rune) bool { return !('a' <= r && r <= 'z') }) {
		words[w] = true
		if strings.HasSuffix(w, "api") {
			words["api"] = true // searchapi, restapi
		}
	}
	switch {
	case under(api) || words["api"]:
		return "API"
	case under(c.Docs) || words["doc"] || words["docs"] || words["dev"] || words["developer"] || words["developers"] || words["reference"]:
		return "docs"
	}
	return ""
}

// addConnectRuns promotes nonexistent-host and auth-error-status from the runs, each as one row:
// k/n is the runs of each harness that hit the check at all, whichever host or endpoint.
func (b *builder) addConnectRuns() {
	var hosts, auth tally
	hostRuns := map[string]int{}
	var hostOrder []string
	type answer struct {
		host, endpoint, excerpt string
		status                  int
	}
	var answers []answer
	answerRuns := map[string]int{}
	for _, r := range b.runs {
		if r.pack.Hosts != nil {
			for _, h := range r.pack.Hosts.NoSuchHost {
				if hostRuns[h] == 0 {
					hostOrder = append(hostOrder, h)
				}
				hostRuns[h]++
			}
		}
		if r.pack.AuthStatus != nil {
			for _, a := range r.pack.AuthStatus.Answers {
				k := a.Host + " " + a.Endpoint
				if answerRuns[k] == 0 {
					answers = append(answers, answer{a.Host, a.Endpoint, a.Excerpt, a.Status})
				}
				answerRuns[k]++
			}
		}
	}
	if len(hostOrder) > 0 {
		sort.Slice(hostOrder, func(i, j int) bool {
			a, b := hostOrder[i], hostOrder[j]
			return hostRuns[a] > hostRuns[b] || hostRuns[a] == hostRuns[b] && a < b
		})
		var parts []string
		for i, h := range hostOrder {
			if i == 5 {
				parts = append(parts, fmt.Sprintf("and %d more", len(hostOrder)-5))
				break
			}
			what := runsText(hostRuns[h])
			if l := b.c.hostLooks(h); l != "" {
				what = "looks like the " + l + "; " + what
			}
			parts = append(parts, h+" ("+what+")")
		}
		text := "agents sent requests to hosts that don't exist: " + strings.Join(parts, ", ")
		for _, r := range b.runs {
			if r.pack.Hosts != nil && len(r.pack.Hosts.NoSuchHost) > 0 {
				hosts.see("hosts", checkcatalog.StageConnect, checkcatalog.NonexistentHost, text, r)
			}
		}
	}
	if len(answers) > 0 {
		var parts []string
		for i, a := range answers {
			if i == 3 {
				parts = append(parts, fmt.Sprintf("and %d more", len(answers)-3))
				break
			}
			parts = append(parts, fmt.Sprintf("%s on %s answered %d: %s (%s)", a.endpoint, a.host, a.status, quoteBody(a.excerpt), runsText(answerRuns[a.host+" "+a.endpoint])))
		}
		text := "the API answered agents' requests carrying an unknown key with a success status and an auth error in the body, which code that checks the status reads as success: " + strings.Join(parts, "; ")
		for _, r := range b.runs {
			if r.pack.AuthStatus != nil && len(r.pack.AuthStatus.Answers) > 0 {
				auth.see("auth", checkcatalog.StageConnect, checkcatalog.AuthErrorStatus, text, r)
			}
		}
	}
	b.promote(&hosts, false, "")
	b.promote(&auth, false, "")
}

// runsText is "1 run" or "n runs".
func runsText(n int) string {
	if n == 1 {
		return "1 run"
	}
	return fmt.Sprintf("%d runs", n)
}

// quoteBody is the start of a recorded body as a report quotes it: key-shaped strings scrubbed
// (redact.KeyShapedRE, which the record's redaction of configured values doesn't cover: a token the
// API issued or echoed) before it's cut to 160 bytes at a character's boundary.
func quoteBody(s string) string {
	s = redact.KeyShapedRE.ReplaceAllString(s, "[redacted]")
	if len(s) <= 160 {
		return s
	}
	n := 160
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
