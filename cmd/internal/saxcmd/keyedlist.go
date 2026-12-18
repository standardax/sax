package saxcmd

// sax's own tools/list in a keyed run: when vendor.json names an mcp URL, each keyed task run
// lists the MCP server's tools itself before the first turn (internal/runner's Spec.ListTools),
// from the agent's container through the run's proxy with the key's placeholder, which the proxy
// swaps for the real key under the credential's own placement and scope. The recorded answer
// feeds the MCP tool checks (keyedtools.go) when the static probe was asked to sign in. The scope
// is never widened for it: an mcp host outside the credential's scope, or a placement with no
// header, makes it unauthenticated, and sax-check warns.

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/standardax/sax/checkconfig"
	saxpattern "github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/suite"
)

// listToolsServer names sax's own tools/list's server in the run's spec.
const listToolsServer = "sax-tools-list"

// keyedMCPScopeWarning and keyedMCPHeaderWarning say when the keyed tools/list goes without the key.
const (
	keyedMCPScopeWarning  = "the MCP host isn't in the credential's scope, so the keyed tools/list will be unauthenticated"
	keyedMCPHeaderWarning = "the credential's placement puts the key in no header, so the keyed tools/list will be unauthenticated"
)

// withKeyedToolsList has every task run of a keyed suite list the mcp server's tools itself (a
// suite case's run, never a pick study's agent run); any other mode's suite is s unchanged.
func withKeyedToolsList(c *Config, mode string, s *suite.Suite) *suite.Suite {
	if l := c.keyedToolsList(mode); l != nil {
		s.Engine = listingEngine{Engine: s.Engine, list: *l}
	}
	return s
}

// keyedToolsList is the server a mode's runs list the tools of: vendor.json's mcp in a keyed
// suite with a credential, nil otherwise. The key's placeholder goes in its header only when the
// mcp host is in the credential's scope and the placement puts the key in a header; otherwise it
// carries no credential at all (KeyedMCPWarnings says so).
func (c *Config) keyedToolsList(mode string) *runner.MCPServerSpec {
	if mode != modeKeyed || c.MCP == "" || c.Credential == nil {
		return nil
	}
	l := &runner.MCPServerSpec{Name: listToolsServer, URL: c.MCP}
	if name, value := c.mcpAuthHeader(); name != "" && c.mcpInScope() {
		l.Credential, l.Header = c.credName(), map[string]string{name: value}
	}
	return l
}

// listingEngine sets Spec.ListTools on each suite case's run.
type listingEngine struct {
	suite.Engine
	list runner.MCPServerSpec
}

func (e listingEngine) RunSpec(ref suite.CaseRef, base runner.Spec, in suite.RunInput) (runner.Spec, runner.Hooks, error) {
	spec, hooks, err := e.Engine.RunSpec(ref, base, in)
	if err == nil && ref.Pick == nil {
		l := e.list
		l.Header = cloneMap(e.list.Header)
		spec.ListTools = &l
	}
	return spec, hooks, err
}

func cloneMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// mcpAuthHeader is the header sax's own tools/list carries the key in, {{.key}} its placeholder:
// the placement's Authorization with the scheme api.auth names (bearer first, then another
// scheme, then a bare header:authorization; Bearer when api.auth names none), else the
// placement's first other header. "" when the placement puts the key in no header (basic, query
// and body placements aren't used: the request must go to the mcp URL exactly).
func (c *Config) mcpAuthHeader() (name, value string) {
	const key = "{{.key}}" // the credential's one part (credential)
	var other string
	hasAuth := false
	for _, p := range c.KeyPlacement() {
		h, ok := strings.CutPrefix(strings.ToLower(p), "header:")
		switch {
		case !ok:
		case h == "authorization":
			hasAuth = true
		case other == "":
			other = p[len("header:"):]
		}
	}
	if !hasAuth {
		if other == "" {
			return "", ""
		}
		return other, key
	}
	var forms []string
	if c.API != nil {
		for _, a := range c.API.Auth {
			forms = append(forms, strings.Split(strings.ToLower(a), "+")...)
		}
	}
	if slices.Contains(forms, "bearer") {
		return "Authorization", "Bearer " + key
	}
	for _, f := range forms {
		if checkconfig.AuthScheme(f) {
			return "Authorization", titleScheme(f) + " " + key
		}
	}
	if slices.Contains(forms, "header:authorization") {
		return "Authorization", key
	}
	return "Authorization", "Bearer " + key
}

// titleScheme is an api.auth scheme as a server reads it: each hyphenated part capitalized
// ("token" → "Token", "sso-key" → "Sso-Key"); schemes are case-insensitive.
func titleScheme(f string) string {
	parts := strings.Split(f, "-")
	for i, p := range parts {
		if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, "-")
}

// mcpInScope reports whether the mcp URL's host is in the credential's scope (an API host, as
// credential() scopes it), by the proxy's own host rule.
func (c *Config) mcpInScope() bool {
	u, err := url.Parse(c.MCP)
	if err != nil || u.Host == "" {
		return false
	}
	for _, h := range c.apiHosts() {
		if saxpattern.HostMatchOn(h, u.Host, u.Scheme) {
			return true
		}
	}
	return false
}

// KeyedMCPWarnings warn when sax's own keyed tools/list will go without the key (the mcp host
// outside the credential's scope, or a placement with no header) or be refused by a guard. None without mcp, a credential,
// or a readable mcp URL (validation refuses that).
func (c *Config) KeyedMCPWarnings() []string {
	if c.MCP == "" || c.Credential == nil {
		return nil
	}
	if u, err := url.Parse(c.MCP); err != nil || u.Host == "" {
		return nil
	}
	var warns []string
	switch {
	case !c.mcpInScope():
		warns = append(warns, keyedMCPScopeWarning)
	case func() bool { n, _ := c.mcpAuthHeader(); return n == "" }():
		warns = append(warns, keyedMCPHeaderWarning)
	}
	return append(warns, c.keyedMCPGuardWarnings()...)
}

// listingMethods are the MCP methods sax's own keyed tools/list sends.
var listingMethods = []string{"initialize", "notifications/initialized", "tools/list"}

// keyedMCPGuardWarnings warn when a guard would refuse sax's own keyed tools/list: one covering the
// mcp URL whole (method * or POST, without mcp_methods), or one whose mcp_methods list a method
// the listing sends.
func (c *Config) keyedMCPGuardWarnings() []string {
	var warns []string
	for _, g := range c.Guards {
		if !slices.ContainsFunc(g.URLs, func(u string) bool { return checkconfig.GuardCovers(u, c.MCP) }) {
			continue
		}
		if g.MCPMethods == nil {
			if g.Method == "*" || g.Method == "POST" {
				warns = append(warns, fmt.Sprintf("guard %q blocks the mcp URL whole, so the keyed tools/list will be refused: "+
					`add "mcp_methods": ["tools/call"] (method *) to block only its tool calls`, g.Name))
			}
			continue
		}
		var listed []string
		for _, m := range listingMethods {
			if slices.Contains(g.MCPMethods, m) {
				listed = append(listed, m)
			}
		}
		if len(listed) > 0 {
			warns = append(warns, fmt.Sprintf("guard %q blocks %s on the mcp URL, so the keyed tools/list will be refused", g.Name, strings.Join(listed, ", ")))
		}
	}
	return warns
}
