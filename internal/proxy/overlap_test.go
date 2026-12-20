package proxy

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/mcpauth"
	"github.com/standardax/sax/internal/pattern"
)

// The world never reaches the harness's own traffic: a credential's or keyless credential's
// scope or token URL, a guard, a charge or a remote MCP endpoint on a host of HarnessHosts (a
// path entry's host too) or of the harness key's scope is refused by Validate, whatever the
// spelling; the harness's own key there, and the world elsewhere, are fine.
func TestValidateRefusesHarnessOverlap(t *testing.T) {
	harness := Credential{Name: HarnessCredential, Flow: FlowStatic,
		Parts: map[string]Part{"api_key": {Placeholder: phHKey, Real: realHKey, Placement: harnessPlaces}},
		Scope: []pattern.Spec{spec("api.model.test", "/*")}}
	base := func() Config {
		return Config{OutDir: t.TempDir(), HarnessHosts: []string{"api.model.test", "*.sentry.test", "github.test/plugins.git/*"},
			Credentials: []Credential{harness, staticCred()}, Harness: callsTo("api.model.test", "/v1/messages")}
	}
	c := base()
	if err := c.Validate(); err != nil {
		t.Fatalf("a world apart from the harness's hosts: %v", err)
	}
	for name, edit := range map[string]func(*Config){
		"scope":           func(c *Config) { c.Credentials[1].Scope = []pattern.Spec{spec("API.Model.test.:443", "/v1/*")} },
		"wildcard scope":  func(c *Config) { c.Credentials[1].Scope = []pattern.Spec{spec("*.model.test", "/*")} },
		"auxiliary host":  func(c *Config) { c.Credentials[1].Scope = []pattern.Spec{spec("o1.sentry.test", "/api/*")} },
		"path entry host": func(c *Config) { c.Credentials[1].Scope = []pattern.Spec{spec("github.test", "/repos/*")} },
		"token URL": func(c *Config) {
			cc := ccCred(false)
			cc.TokenURL = &pattern.Spec{Host: "api.model.test", Path: "/token"}
			c.Credentials = append(c.Credentials, cc)
		},
		"keyless": func(c *Config) {
			c.Keyless = []Keyless{{Name: "k", Scope: []pattern.Spec{spec("api.model.test", "/*")}}}
		},
		"keyless token": func(c *Config) {
			c.Keyless = []Keyless{{Name: "k", Scope: []pattern.Spec{spec("api.k.test", "/*")}, TokenURL: &pattern.Spec{Host: "api.model.test", Path: "/t"}}}
		},
		"guard": func(c *Config) {
			c.Guards = []Guard{{Name: "g", Method: "POST", To: []pattern.Spec{spec("api.model.test", "/v1/*")}}}
		},
		"charge": func(c *Config) { c.Charges = []Charge{{To: spec("api.model.test", "/v1/*"), USD: 0.01}} },
		"MCP endpoint": func(c *Config) {
			c.MCP = []MCPServer{{Name: "m", Endpoint: &pattern.Spec{Host: "x.sentry.test", Path: "/mcp"}}}
		},
		"key scope only": func(c *Config) {
			c.HarnessHosts = nil
			c.Credentials[1].Scope = []pattern.Spec{spec("api.model.test", "/v1/*")}
		},
	} {
		c := base()
		edit(&c)
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "meets the harness's own traffic") {
			t.Errorf("%s: %v", name, err)
		}
	}
	c = base()
	c.Credentials[0].Flow = FlowSigning
	c.Credentials[0].Parts = map[string]Part{"api_key": {Placeholder: phHKey, Real: realHKey}} // a signing part has no placement
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "the harness's key, a static credential") {
		t.Errorf("a harness key that isn't static: %v", err)
	}
	// An mcp_oauth credential's pinned token endpoint is the world's too.
	oc := Config{Credentials: []Credential{{Name: "o", Flow: FlowMCPOAuth, Scope: []pattern.Spec{spec("mcp.vendor.test", "/mcp")},
		OAuth: &mcpauth.Bundle{TokenURL: "https://u:p@Auth.Model.test:8443/token"}}}}
	var got []string
	for _, w := range oc.World() {
		got = append(got, w.Who+" "+w.Spec.Host+w.Spec.Path)
	}
	if strings.Join(got, ", ") != `credential "o" mcp.vendor.test/mcp, credential "o" Auth.Model.test/token` {
		t.Errorf("an mcp_oauth credential's world: %q", got)
	}
}
