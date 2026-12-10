package runner

import (
	"slices"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
)

// The proxy gets each part's placement; the harness key goes only in the model APIs' key headers;
// a static credential that gives the agent nothing and declares no placement (parts only Issue
// sets) is shield_only, and the proxy accepts it without a placement.
func TestProxyCredentialPlacement(t *testing.T) {
	t.Setenv("SAX_TEST_KEY", "sk-ant-api03-REALHARNESSKEY0123456789")
	r := &run{spec: Spec{Harness: "claude-code", KeyEnv: "SAX_TEST_KEY"}, h: lookupHarness("claude-code"), rec: &rec.Record{}}
	r.store.creds = map[string]*credRun{}
	if err := r.loadCredentials(); err != nil {
		t.Fatal(err)
	}
	hc, err := proxyCredential(r.store.harness)
	if err != nil {
		t.Fatal(err)
	}
	if got := hc.Parts["api_key"].Placement; !slices.Equal(got, harnessPlacement) || hc.ShieldOnly {
		t.Errorf("harness placement %v, shield_only %v", got, hc.ShieldOnly)
	}
	placed := &credRun{c: CredentialSpec{Name: "api", Flow: FlowStatic, Secrets: map[string]string{"key": "K"},
		Placement: map[string][]string{"key": {"header:X-Api-Key"}}},
		real: map[string]string{"key": "REAL-0123456789abcdef"}, ph: map[string]string{"key": "ph_0123456789abcdef"}}
	shield := &credRun{c: CredentialSpec{Name: "smtp", Flow: FlowStatic},
		real: map[string]string{"user": "REAL-smtp-user-0123"}, ph: map[string]string{"user": "ph_smtp_user_0123456"}}
	var cs []proxy.Credential
	for _, cr := range []*credRun{placed, shield} {
		pc, err := proxyCredential(cr)
		if err != nil {
			t.Fatal(err)
		}
		cs = append(cs, pc)
	}
	if got := cs[0].Parts["key"].Placement; !slices.Equal(got, []string{"header:X-Api-Key"}) || cs[0].ShieldOnly {
		t.Errorf("placed: %v %v", got, cs[0].ShieldOnly)
	}
	if !cs[1].ShieldOnly || len(cs[1].Parts["user"].Placement) > 0 {
		t.Errorf("issued-only credential: %+v", cs[1])
	}
	// Parts only Issue sets that a remote MCP server's Header carries are placed there (validate
	// requires it), so the credential isn't shield_only and its header swaps.
	mcpIssued := &credRun{c: CredentialSpec{Name: "notes", Flow: FlowStatic, Placement: map[string][]string{"key": {"header:X-Notes-Key"}}},
		real: map[string]string{"key": "REAL-notes-key-0123"}, ph: map[string]string{"key": "ph_notes_key_0123456"}}
	if pc, err := proxyCredential(mcpIssued); err != nil || pc.ShieldOnly || !slices.Equal(pc.Parts["key"].Placement, []string{"header:X-Notes-Key"}) {
		t.Errorf("an MCP header's issued part: %+v %v", pc, err)
	}
	cfg := proxy.Config{OutDir: t.TempDir(), Credentials: cs}
	cfg.Credentials[0].Scope = []pattern.Spec{{Host: "api.vendor.test"}}
	cfg.Credentials[1].Scope = []pattern.Spec{{Host: "smtp.vendor.test"}}
	if err := cfg.Validate(); err != nil {
		t.Errorf("validate: %v", err)
	}
}
