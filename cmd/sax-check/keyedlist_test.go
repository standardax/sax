package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/suite"
)

// specFor is the runner Spec a mode's suite gives its first case's run (or a pick agent run).
func specFor(t *testing.T, c *Config, mode string, pick bool) runner.Spec {
	t.Helper()
	s := withKeyedToolsList(c, mode, saxhook.Suite(buildSuite(c, filepath.Dir(examplePath), ".", mode)))
	ref := suite.CaseRef{}
	if pick {
		ref.Pick = &measure.AgentReq{ID: "pick/s/p/plain", Prompt: measure.Prompt{Text: "which?"}}
	} else {
		if len(s.Cases) == 0 {
			t.Fatalf("%s: no cases", mode)
		}
		ref.ID = s.Cases[0].ID
	}
	spec, _, err := s.Engine.RunSpec(ref, runner.Spec{RunDir: t.TempDir(), SuiteDir: "."}, suite.RunInput{Ctx: context.Background()})
	if err != nil && !pick {
		t.Fatalf("%s: %v", mode, err)
	}
	return spec
}

// A keyed run with mcp set lists the tools itself; a keyless or accountless one, a pick study's
// agent run, or a config without mcp never does.
func TestKeyedToolsListSpec(t *testing.T) {
	c := loadExample(t)
	spec := specFor(t, c, modeKeyed, false)
	l := spec.ListTools
	if l == nil || l.URL != c.MCP || l.Local() {
		t.Fatalf("keyed: ListTools %+v", l)
	}
	// The example's mcp host isn't in the key's scope (api.acme.example): no credential, no header.
	if l.Credential != "" || len(l.Header) != 0 {
		t.Fatalf("out of scope, the listing carries %q %v", l.Credential, l.Header)
	}
	if spec := specFor(t, c, modeKeyless, false); spec.ListTools != nil {
		t.Fatal("a keyless run lists the tools")
	}
	if spec := specFor(t, c, modeKeyed, true); spec.ListTools != nil {
		t.Fatal("a pick agent run lists the tools")
	}
	c.MCP = ""
	if spec := specFor(t, c, modeKeyed, false); spec.ListTools != nil {
		t.Fatal("a config without mcp lists the tools")
	}
	// In scope: the placeholder's marker in the placement's header, the credential named.
	c = loadExample(t)
	c.API.Hosts = []string{"api.acme.example", "mcp.acme.example"}
	l = specFor(t, c, modeKeyed, false).ListTools
	if l == nil || l.Credential != c.credName() || l.Header["Authorization"] != "Bearer {{.key}}" {
		t.Fatalf("in scope: %+v", l)
	}
}

func TestMCPAuthHeader(t *testing.T) {
	for _, c := range []struct {
		auth, placement []string
		name, value     string
	}{
		{[]string{"bearer"}, nil, "Authorization", "Bearer {{.key}}"},
		{[]string{"token"}, nil, "Authorization", "Token {{.key}}"},
		{[]string{"sso-key"}, nil, "Authorization", "Sso-Key {{.key}}"},
		{[]string{"token", "bearer"}, nil, "Authorization", "Bearer {{.key}}"},
		{[]string{"header:authorization"}, nil, "Authorization", "{{.key}}"},
		{nil, []string{"header:Authorization"}, "Authorization", "Bearer {{.key}}"},
		{nil, []string{"header:authorization"}, "Authorization", "Bearer {{.key}}"},
		{[]string{"header:x-api-key"}, nil, "x-api-key", "{{.key}}"},
		{[]string{"query:api_key+header:x-api-key"}, nil, "x-api-key", "{{.key}}"},
		{[]string{"basic"}, nil, "", ""},
		{[]string{"query:api_key"}, nil, "", ""},
		{nil, []string{"body:api_key"}, "", ""},
	} {
		cfg := &Config{API: &API{Auth: c.auth}, Credential: &Cred{Placement: c.placement}}
		if n, v := cfg.mcpAuthHeader(); n != c.name || v != c.value {
			t.Errorf("auth %v placement %v: %q %q, want %q %q", c.auth, c.placement, n, v, c.name, c.value)
		}
	}
}

// The scope warning fires when the mcp host is outside the key's scope, the header one when the
// placement puts the key in no header; -keyed and -estimate-only say it.
func TestKeyedMCPWarnings(t *testing.T) {
	c := loadExample(t)
	if w := c.KeyedMCPWarnings(); len(w) != 1 || w[0] != keyedMCPScopeWarning {
		t.Fatalf("out of scope: %q", w)
	}
	if keyedMCPScopeWarning != "the MCP host isn't in the credential's scope, so the keyed tools/list will be unauthenticated" {
		t.Fatal("the warning's wording changed")
	}
	c.API.Hosts = []string{"api.acme.example", "mcp.acme.example"}
	if w := c.KeyedMCPWarnings(); len(w) != 0 {
		t.Fatalf("in scope: %q", w)
	}
	c.API.Auth, c.Credential.Placement = nil, []string{"query:api_key"}
	if w := c.KeyedMCPWarnings(); len(w) != 1 || w[0] != keyedMCPHeaderWarning {
		t.Fatalf("no header: %q", w)
	}
	c.MCP = ""
	if w := c.KeyedMCPWarnings(); len(w) != 0 {
		t.Fatalf("no mcp: %q", w)
	}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"-config", examplePath, "-keyed", "-estimate-only", "-harness", "claude-code"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String()+errb.String(), keyedMCPScopeWarning) {
		t.Fatalf("-estimate-only didn't warn:\n%s\n%s", out.String(), errb.String())
	}
}

// sax's own tools/list, recorded in the turn "prepare", feeds the tool checks, and each row names
// the keyed run's tools/list as its source.
func TestKeyedToolListReadsSaxsOwnExchange(t *testing.T) {
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "probe.json"), signInProbe()); err != nil {
		t.Fatal(err)
	}
	q := listReq("2", "", 200, `{"jsonrpc":"2.0","id":2,"result":{"tools":[`+goodTool+`]}}`)
	q.Source, q.Turn = "prepare", "prepare"
	q.Header = map[string][]string{"Mcp-Session-Id": {"s1"}, "MCP-Protocol-Version": {"2025-11-25"}}
	q.Body = []byte(`{"id":2,"jsonrpc":"2.0","method":"tools/list","params":{}}`)
	writeKeyedRun(t, dir, "0", []rec.Request{q})
	rep := keyedToolsReport(t, dir, "-keyed")
	r := checkOf(t, rep, checkcatalog.MCPToolSchema)
	if r.Result != resPass || !strings.HasPrefix(r.Detail, "from the keyed run's tools/list") {
		t.Fatalf("mcp-tool-schema: %+v", r)
	}
}

func loadExample(t *testing.T) *Config {
	t.Helper()
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
