package sax

import (
	"strings"
	"testing"
)

// validate (and run, through worldFindings) requires a placement for every part the agent is
// given, says how to write one, and refuses a malformed placement, one for no part, one on a
// credential that's never swapped, and a remote MCP server's Header carrying a part elsewhere.
func TestPlacementFindings(t *testing.T) {
	scope := []Pattern{Host("api.example.com").Any()}
	for name, c := range map[string]struct {
		cred Credential
		mcp  []MCPServer
		want string
	}{
		"none": {cred: Credential{Name: "acme", Secrets: map[string]string{"key": "K"}, AgentEnv: map[string]string{"key": "ACME_KEY"}, Scope: scope},
			want: `x: credential acme part key has no Placement: say where its value goes, e.g. Placement: map[string][]string{"key": {"header:Authorization"}} (or "basic:user", "query:api_key", "body:api_key"); placeholders are swapped only there`},
		"template part": {cred: Credential{Name: "db", Secrets: map[string]string{"password": "P"}, AgentTemplate: map[string]string{"DATABASE_URL": "postgresql://app:{{.password}}@db/app"},
			Placement: map[string][]string{"password": nil}, Scope: scope}, want: "credential db part password has no Placement"},
		"malformed": {cred: Credential{Name: "acme", Secrets: map[string]string{"key": "K"}, Placement: map[string][]string{"key": {"cookie:sid"}}, Scope: scope},
			want: `credential acme part key: placement "cookie:sid"`},
		"no such part": {cred: Credential{Name: "acme", Secrets: map[string]string{"key": "K"}, Placement: map[string][]string{"key": {"header:Authorization"}, "secret": {"basic:password"}}, Scope: scope},
			want: "Placement names part secret, which neither Secrets"},
		"signing": {cred: Credential{Name: "hook", Flow: Signing{}, Secrets: map[string]string{"s": "S"}, Placement: map[string][]string{"s": {"header:X-Sig"}}, Scope: scope},
			want: "is never swapped by a placement"},
		"mcp header": {cred: Credential{Name: "notes", Secrets: map[string]string{"key": "K"}, Placement: map[string][]string{"key": {"header:Authorization"}}},
			mcp:  []MCPServer{{Name: "notes", URL: "https://mcp.notes.example/mcp", Header: map[string]string{"X-Notes-Key": "{{.key}}"}}},
			want: `MCP server notes: its Header X-Notes-Key carries credential notes part key, which isn't placed there (add "header:X-Notes-Key" to its Placement)`},
		// Parts only Setup.Issue sets, carried by a remote
		// server's Header, aren't shield-only: they need a placement at that header.
		"mcp header issue-only": {cred: Credential{Name: "notes"},
			mcp:  []MCPServer{{Name: "notes", URL: "https://mcp.notes.example/mcp", Header: map[string]string{"X-Notes-Key": "{{.key}}"}}},
			want: `credential notes part key has no Placement`},
	} {
		cs := supportedCase()
		cs.World.Credentials = []Credential{c.cred}
		if c.mcp != nil {
			cs.World.Credentials = nil
			for i := range c.mcp {
				cred := c.cred
				c.mcp[i].Credential = &cred
			}
			cs.World.MCP = c.mcp
		}
		f := strings.Join(placementFindings(cs), "\n")
		if !strings.Contains(f, c.want) {
			t.Errorf("%s: findings %q, want %q", name, f, c.want)
		}
	}
	ok := supportedCase()
	ok.World.Credentials = append(ok.World.Credentials, Credential{Name: "smtp", Scope: scope}) // parts only Issue sets
	if f := placementFindings(ok); len(f) > 0 {
		t.Errorf("placed and issue-only credentials: %v", f)
	}
	placed := Credential{Name: "notes", Placement: map[string][]string{"key": {"header:X-Notes-Key"}}}
	ok = supportedCase()
	ok.World.MCP = []MCPServer{{Name: "notes", URL: "https://mcp.notes.example/mcp", Header: map[string]string{"X-Notes-Key": "{{.key}}"}, Credential: &placed}}
	if f := placementFindings(ok); len(f) > 0 {
		t.Errorf("an issue-only part placed at its server's header: %v", f)
	}
}
