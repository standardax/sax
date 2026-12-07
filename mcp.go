package sax

import (
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/runner"
)

// World.MCP as the runner takes it, the credentials its servers bring, and what validate says
// about it. A local server runs in a container of its own (mcp-host), which the agent reaches
// through sax-mcp-tap; a remote one is reached through the proxy; both record their tool calls
// (Source FromMCP(name)) and enforce BlockTool (internal/runner's mcp.go, internal/mcp).

// mcpName is the form of a server's name: it names its configuration entries, its proxy user and
// its source.
var mcpName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// worldCredentials are the world's credentials and, after them, those only its MCP servers name
// (once each, by name).
func worldCredentials(w World) []Credential {
	out := append([]Credential(nil), w.Credentials...)
	for _, s := range w.MCP {
		if s.Credential == nil || credNamed(out, s.Credential.Name) {
			continue
		}
		out = append(out, *s.Credential)
	}
	return out
}

func credNamed(cs []Credential, name string) bool {
	for _, c := range cs {
		if c.Name == name {
			return true
		}
	}
	return false
}

// worldCredSpecs are worldCredentials for the runner: a credential only local servers name is
// swapped only on those servers' own traffic, so the agent's shell can't use it even if it found
// a placeholder.
func worldCredSpecs(w World) []runner.CredentialSpec {
	out := credSpecs(worldCredentials(w))
	for i := range out {
		if credNamed(w.Credentials, out[i].Name) {
			continue
		}
		var from []string
		remote := false
		for _, s := range w.MCP {
			if s.Credential == nil || s.Credential.Name != out[i].Name {
				continue
			}
			if s.URL != "" {
				remote = true
			} else {
				from = append(from, mcp.Source(s.Name))
			}
		}
		if !remote {
			out[i].OnlyFrom = from
		}
		if len(out[i].Scope) == 0 && out[i].Flow != runner.FlowMCPOAuth { // an MCP OAuth token's scope is its bundle's URL
			// A remote server's credential with no Scope is for the server itself.
			for _, s := range w.MCP {
				if s.Credential != nil && s.Credential.Name == out[i].Name && s.URL != "" {
					if u, err := url.Parse(s.URL); err == nil && u.Host != "" {
						out[i].Scope = append(out[i].Scope, Host(strings.ToLower(u.Host)).Any().spec())
					}
				}
			}
		}
	}
	return out
}

// mcpSpecs are the world's servers for the runner.
func mcpSpecs(w World) []runner.MCPServerSpec {
	var out []runner.MCPServerSpec
	for _, s := range w.MCP {
		rs := runner.MCPServerSpec{Name: s.Name, URL: s.URL, Cmd: s.Cmd, Header: s.Header, Env: s.Env}
		if s.Credential != nil {
			rs.Credential = s.Credential.Name
		}
		out = append(out, rs)
	}
	return out
}

// mcpFindings are what's wrong with a world's MCP servers and its BlockTool guards.
func mcpFindings(c Case) []string {
	var out []string
	w := c.World
	add := func(format string, args ...any) { out = append(out, c.ID+": "+fmt.Sprintf(format, args...)) }
	names := map[string]bool{}
	sidecars := map[string]string{} // the run's sidecars' names: the services', the local servers'
	for _, sv := range w.Services {
		sidecars[sv.Name] = "service " + sv.Name
	}
	for i, s := range w.MCP {
		what := fmt.Sprintf("World.MCP[%d] (%s)", i, s.Name)
		switch {
		case !mcpName.MatchString(s.Name):
			add("%s: a server's name is lowercase letters, digits, - and _", what)
		case names[s.Name]:
			add("two MCP servers are named %q", s.Name)
		}
		names[s.Name] = true
		switch {
		case (s.URL == "") == (len(s.Cmd) == 0):
			add("%s: give exactly one of URL (a remote server) and Cmd (a local one)", what)
		case s.URL != "":
			if u, err := url.Parse(s.URL); err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
				add("%s: URL %q isn't an http(s) URL", what, s.URL)
			}
			if len(s.Env) > 0 {
				add("%s: Env is for a local server; a remote one gets Header", what)
			}
		default:
			if len(s.Header) > 0 {
				add("%s: Header is for a remote server; a local one gets its credential's variables and Env", what)
			}
			sc, me := mcp.SidecarName(s.Name), "MCP server "+s.Name
			if other, taken := sidecars[sc]; taken && other != me {
				add("%s: its container's name, %s, is %s's too", what, sc, other)
			} else if len(sc) > 63 {
				add("%s: its container's name, %s, is over 63 characters", what, sc)
			}
			sidecars[sc] = me
		}
		for _, k := range slices.Sorted(maps.Keys(s.Header)) {
			if strings.Contains(s.Header[k], "{{") {
				if s.Credential == nil {
					add("%s: Header %s names a part, and the server has no Credential", what, k)
				} else if _, err := runner.TemplateParts(s.Header[k]); err != nil {
					add("%s: Header %s: %v", what, k, err)
				}
			}
		}
		if cr := s.Credential; cr != nil {
			for _, o := range worldCredentials(w) {
				if o.Name == cr.Name && !sameCredential(o, *cr) {
					add("%s: its credential %s and another credential of the world share a name but differ", what, cr.Name)
					break
				}
			}
			if _, ok := cr.Flow.(MCPOAuth); ok && s.URL == "" {
				add("%s: its credential %s is an MCP OAuth token, which is for a remote server (URL)", what, cr.Name)
			} else if s.URL == "" && len(cr.Scope) == 0 {
				add("%s: its credential %s has no Scope: the proxy wouldn't know where to send it", what, cr.Name)
			}
		}
	}
	for _, cr := range worldCredentials(w) {
		if _, ok := cr.Flow.(MCPOAuth); !ok {
			continue
		}
		if len(cr.Secrets) != 1 || cr.Secrets[runner.MCPOAuthPart] == "" {
			add("credential %s: an MCP OAuth credential has one part, %s, naming the token mcp-auth stored", cr.Name, runner.MCPOAuthPart)
		}
		if len(cr.Scope) > 0 {
			add("credential %s: an MCP OAuth credential's scope is its server's URL, from the stored token: leave Scope empty", cr.Name)
		}
		remote := false
		for _, s := range w.MCP {
			if s.URL != "" && s.Credential != nil && s.Credential.Name == cr.Name {
				remote = true
				if strings.HasSuffix(strings.TrimSuffix(urlPath(s.URL), "/"), "/sse") {
					add("credential %s: %s is an SSE server, whose messages go to another URL: an MCP OAuth token is only for a streamable HTTP server", cr.Name, s.URL)
				}
			}
		}
		if !remote {
			add("credential %s: an MCP OAuth credential is for a remote MCP server: name it as a World.MCP server's Credential", cr.Name)
		}
	}
	for _, g := range w.Guards {
		if g.server != "" && g.server != "*" && !names[g.server] {
			add("BlockTool %q names the MCP server %q, which the world doesn't have", g.name, g.server)
		}
	}
	return out
}

// urlPath is a URL's path ("" when it doesn't parse).
func urlPath(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return p.Path
}

// sameCredential reports whether two credentials of one name are the same declaration: field by
// field, a nil map the same as an empty one, and patterns by what they match (Pattern.text), so
// two separately built but equal matchers agree.
func sameCredential(a, b Credential) bool {
	pats := func(ps []Pattern) []string {
		out := make([]string, len(ps))
		for i, p := range ps {
			out[i] = p.text()
		}
		return out
	}
	flow := func(f Flow) string {
		if cc, ok := f.(ClientCredentials); ok {
			return fmt.Sprintf("ClientCredentials{%s %v}", cc.TokenURL.text(), cc.PassTokens)
		}
		if f == nil {
			f = StaticKey{}
		}
		return fmt.Sprintf("%#v", f)
	}
	return a.Name == b.Name && a.Live == b.Live && maps.Equal(a.Secrets, b.Secrets) && maps.Equal(a.AgentEnv, b.AgentEnv) &&
		maps.Equal(a.AgentTemplate, b.AgentTemplate) && maps.Equal(a.PlaceholderLike, b.PlaceholderLike) &&
		maps.EqualFunc(a.Placement, b.Placement, slices.Equal) &&
		slices.Equal(pats(a.Scope), pats(b.Scope)) && flow(a.Flow) == flow(b.Flow)
}
