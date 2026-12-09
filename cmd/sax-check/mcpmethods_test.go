package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/standardax/sax/saxtest"
)

// A guard with mcp_methods blocks those MCP methods on its URLs and lets sax's own keyed
// tools/list through; the example config guards its MCP server's tool calls that way.
func TestGuardMCPMethods(t *testing.T) {
	c := loadExample(t)
	var found bool
	for i, g := range c.Guards {
		if len(g.MCPMethods) == 0 {
			continue
		}
		found = true
		sg := c.guards()[i]
		post := func(body string) bool {
			r := httptest.NewRequest("POST", c.MCP, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			return saxtest.Blocks(t, sg, r)
		}
		if post(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`) || post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`) {
			t.Error("the example's MCP guard blocks the keyed tools/list")
		}
		if !post(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"extract"}}`) {
			t.Error("the example's MCP guard lets a tool call through")
		}
	}
	if !found {
		t.Fatal("the example has no guard with mcp_methods")
	}
	if w := c.KeyedMCPWarnings(); strings.Contains(strings.Join(w, "\n"), "guard") {
		t.Errorf("the example's own guard warns: %q", w)
	}

	for name, g := range map[string]GuardConf{
		"empty list": {Name: "m", Method: "*", URLs: []string{"mcp.acme.example/*"}, MCPMethods: []string{}},
		"star":       {Name: "m", Method: "*", URLs: []string{"mcp.acme.example/*"}, MCPMethods: []string{"*"}},
		"POST":       {Name: "m", Method: "POST", URLs: []string{"mcp.acme.example/*"}, MCPMethods: []string{"tools/call"}},
		"space":      {Name: "m", Method: "*", URLs: []string{"mcp.acme.example/*"}, MCPMethods: []string{"tools call"}},
		"empty":      {Name: "m", Method: "*", URLs: []string{"mcp.acme.example/*"}, MCPMethods: []string{""}},
		"control":    {Name: "m", Method: "*", URLs: []string{"mcp.acme.example/*"}, MCPMethods: []string{"tools/call\x00"}},
		"GET":        {Name: "m", Method: "GET", URLs: []string{"mcp.acme.example/*"}, MCPMethods: []string{"tools/call"}},
	} {
		c := loadExample(t)
		c.Guards = []GuardConf{g}
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "guards[0]") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// sax-check warns before a keyed run when a guard would refuse its own tools/list: one blocking the
// mcp URL whole (method * or POST), or one whose mcp_methods list a method the listing sends.
func TestKeyedMCPGuardWarnings(t *testing.T) {
	for _, c := range []struct {
		name string
		g    GuardConf
		want string
	}{
		{"whole host", GuardConf{Name: "hosted MCP", Method: "*", URLs: []string{"mcp.acme.example/*"}}, `guard "hosted MCP" blocks the mcp URL whole`},
		{"POST on the path", GuardConf{Name: "hosted MCP", Method: "POST", URLs: []string{"mcp.acme.example/mcp"}}, `guard "hosted MCP" blocks the mcp URL whole`},
		{"lists tools/list", GuardConf{Name: "MCP", Method: "*", URLs: []string{"mcp.acme.example/*"}, MCPMethods: []string{"tools/call", "tools/list"}}, `guard "MCP" blocks tools/list on the mcp URL`},
		{"lists the handshake", GuardConf{Name: "MCP", Method: "*", URLs: []string{"mcp.acme.example/*"}, MCPMethods: []string{"notifications/initialized", "initialize"}}, `guard "MCP" blocks initialize, notifications/initialized on the mcp URL`},
		{"GET only", GuardConf{Name: "g", Method: "GET", URLs: []string{"mcp.acme.example/*"}}, ""},
		{"another host", GuardConf{Name: "g", Method: "*", URLs: []string{"api.acme.example/*"}}, ""},
		{"tool calls only", GuardConf{Name: "g", Method: "*", URLs: []string{"mcp.acme.example/*"}, MCPMethods: []string{"tools/call"}}, ""},
	} {
		cfg := loadExample(t)
		cfg.API.Hosts = []string{"api.acme.example", "mcp.acme.example"} // no scope warning
		cfg.Guards = []GuardConf{c.g}
		w := strings.Join(cfg.KeyedMCPWarnings(), "\n")
		if c.want == "" && w != "" || c.want != "" && !strings.Contains(w, c.want) {
			t.Errorf("%s: %q, want %q", c.name, w, c.want)
		}
	}
	// A guard with two patterns covering the URL warns once.
	cfg0 := loadExample(t)
	cfg0.API.Hosts = []string{"api.acme.example", "mcp.acme.example"}
	cfg0.Guards = []GuardConf{{Name: "hosted MCP", Method: "*", URLs: []string{"mcp.acme.example/*", "mcp.acme.example/mcp"}}}
	if w := cfg0.KeyedMCPWarnings(); len(w) != 1 {
		t.Errorf("two patterns: %q", w)
	}
	// The scope warning doesn't hide a guard's.
	cfg := loadExample(t)
	cfg.Guards = []GuardConf{{Name: "hosted MCP", Method: "*", URLs: []string{"mcp.acme.example/*"}}}
	if w := cfg.KeyedMCPWarnings(); len(w) != 2 || w[0] != keyedMCPScopeWarning {
		t.Errorf("scope and guard: %q", w)
	}
}

// The docs-hosts precheck never counts a guard with mcp_methods: it doesn't block reading a page.
func TestDocsHostsSkipsMCPMethodGuards(t *testing.T) {
	if guardBlocksPages(GuardConf{Name: "m", Method: "*", URLs: []string{"docs.acme.example/*"}, MCPMethods: []string{"tools/call"}}) {
		t.Error("an mcp_methods guard counts as blocking the docs")
	}
	if !guardBlocksPages(GuardConf{Name: "m", Method: "*", URLs: []string{"docs.acme.example/*"}}) {
		t.Error("a whole-host guard doesn't count")
	}
}
