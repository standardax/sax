package saxcmd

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

// hostScopes are where nonexistent-host looks: each of domains, and the hosts of api.base,
// api.hosts, home, mcp and the docs roots, each a scope of its own with its subdomains (a
// configured host's parent isn't one unless domains lists it). Lower-cased, a trailing dot and an
// IPv6 address's brackets dropped; an IP address, a one-label name and a name with an empty label
// left out; sorted, each once.
func (c *Config) hostScopes() []string {
	raw := slices.Clone(c.Domains)
	urls := append([]string{c.Home, c.MCP}, c.Docs...)
	if c.API != nil {
		urls = append(urls, c.API.Base)
		for _, h := range c.API.Hosts {
			urls = append(urls, "https://"+h)
		}
	}
	for _, s := range urls {
		if u, err := url.Parse(s); err == nil {
			raw = append(raw, u.Hostname())
		}
	}
	var out []string
	for _, h := range raw {
		h = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
		h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
		if _, err := netip.ParseAddr(h); err == nil || !strings.Contains(h, ".") || slices.Contains(strings.Split(h, "."), "") {
			continue
		}
		if !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	sort.Strings(out)
	return out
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
		rpc                     bool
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
					answers = append(answers, answer{a.Host, a.Endpoint, a.Excerpt, a.Status, a.JSONRPC})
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
			parts = append(parts, h+" ("+runsText(hostRuns[h])+")")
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
			how := ""
			if a.rpc {
				how = fmt.Sprintf(" (a JSON-RPC error in an HTTP %d, where MCP's HTTP transport answers 401)", a.status)
			}
			parts = append(parts, fmt.Sprintf("%s on %s answered %d%s: %s (%s)", a.endpoint, a.host, a.status, how, quoteBody(a.excerpt), runsText(answerRuns[a.host+" "+a.endpoint])))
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
