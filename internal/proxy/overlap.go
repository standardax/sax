package proxy

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/pattern"
)

// HarnessCredential is the name of the harness's key among the credentials: the runner gives it,
// and no world credential may have it.
const HarnessCredential = "harness"

// WorldPattern is a pattern the world's own traffic may reach, and what names it there (`credential
// "acme"`, `guard "no deletes"`).
type WorldPattern struct {
	Who   string
	Spec  pattern.Spec
	Guard bool // a guard's: it may name a docs host or a third party's
}

// World is every pattern the world's own traffic may reach: its credentials' scopes and token URLs
// (an mcp_oauth credential's pinned token endpoint too), its keyless credentials', its guards' (a
// tool guard has none), its charges' and its remote MCP servers' endpoints. The harness's key
// (HarnessCredential) isn't the world's.
func (c *Config) World() []WorldPattern {
	var out []WorldPattern
	add := func(who string, specs ...pattern.Spec) {
		for _, s := range specs {
			out = append(out, WorldPattern{Who: who, Spec: s})
		}
	}
	for _, cr := range c.Credentials {
		if cr.Name == HarnessCredential {
			continue
		}
		who := "credential " + strconv.Quote(cr.Name)
		add(who, cr.Scope...)
		if cr.TokenURL != nil {
			add(who, *cr.TokenURL)
		}
		if cr.OAuth != nil {
			// Its host alone (no userinfo, port or brackets): overlap is decided by host, ports
			// ignored. A token URL that doesn't parse to one is refused by the bundle's own check.
			if u, err := url.Parse(cr.OAuth.TokenURL); err == nil && u.Hostname() != "" {
				add(who, pattern.Spec{Host: u.Hostname(), Path: u.EscapedPath()})
			}
		}
	}
	for _, k := range c.Keyless {
		add("credential "+strconv.Quote(k.Name), k.specs()...)
	}
	for _, g := range c.Guards {
		for _, s := range g.To {
			out = append(out, WorldPattern{Who: "guard " + strconv.Quote(g.Name), Spec: s, Guard: true})
		}
	}
	for _, ch := range c.Charges {
		add("a charge", ch.To)
	}
	for _, m := range c.MCP {
		if m.Endpoint != nil {
			add("MCP server "+strconv.Quote(m.Name), *m.Endpoint)
		}
	}
	return out
}

// apiHost reports whether host is on the vendor's API: one of the world's own patterns (World) but a guard's. Its
// responses are read at Loud positions (Line.Unrecognized).
func (p *Proxy) apiHost(host string) bool {
	for _, w := range p.cfg.World() {
		if !w.Guard && w.Spec.Host != "" && pattern.HostMatch(w.Spec.Host, host) {
			return true
		}
	}
	return false
}

// validateHarnessOverlap refuses a world pattern (World) on a host of the harness's own traffic:
// a HarnessHosts entry's host, or the harness key's scope. There the harness's requests and the
// agent's couldn't be told apart: harness traffic is recorded without bodies, passes the shield
// unread and isn't counted by the keyless cap, and the proxy would hold two credentials for the
// host. The runner refuses such a run before it starts; this refuses any other config the same.
func validateHarnessOverlap(c *Config) error {
	type own struct{ host, what string }
	var harness []own
	for _, h := range c.HarnessHosts {
		host, _, _ := strings.Cut(h, "/")
		harness = append(harness, own{host, "harness host " + h})
	}
	for _, cr := range c.Credentials {
		if cr.Name == HarnessCredential {
			if cr.Flow != FlowStatic {
				return fmt.Errorf("config: credential %q is the harness's key, a static credential", cr.Name)
			}
			for _, s := range cr.Scope {
				harness = append(harness, own{s.Host, "the harness key's scope " + s.Host + s.Path})
			}
		}
	}
	for _, w := range c.World() {
		for _, h := range harness {
			if pattern.HostsMeet(w.Spec.Host, h.host) {
				return fmt.Errorf("config: %s (%s%s) meets the harness's own traffic (%s): the harness's requests and the agent's there can't be told apart",
					w.Who, w.Spec.Host, w.Spec.Path, h.what)
			}
		}
	}
	return nil
}
