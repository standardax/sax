package runner

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
)

// A reference run never loads the harness key, even with its variable set: the proxy then holds no
// "harness" credential and marks no harness hosts, so a world on
// the model API (an Admin API suite's reference run) validates.
func TestReferenceRunHoldsNoHarnessKey(t *testing.T) {
	t.Setenv("SAX_TEST_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	r := &run{spec: Spec{Harness: "claude-code", KeyEnv: "SAX_TEST_KEY", Reference: true}, h: lookupHarness("claude-code"), rec: &rec.Record{}}
	r.store.creds = map[string]*credRun{}
	if err := r.loadCredentials(); err != nil {
		t.Fatal(err)
	}
	if r.store.harness != nil {
		t.Fatal("a reference run loaded the harness key")
	}
	r.store.creds["anth"] = &credRun{c: CredentialSpec{Name: "anth", Flow: FlowStatic, Scope: []pattern.Spec{{Host: "api.anthropic.com", Path: "/v1/organizations/*"}}},
		real: map[string]string{"key": "real_0123456789abc"}, ph: map[string]string{"key": "ph_000000000000000"}}
	r.order = []string{"anth"}
	b, _, err := r.proxyConfig(TemplateContext{})
	if err != nil {
		t.Fatalf("the runner refused: %v", err)
	}
	var cfg proxy.Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	for _, c := range cfg.Credentials {
		if c.Name == proxy.HarnessCredential {
			t.Errorf("the proxy holds the harness key in a reference run")
		}
	}
	cfg.OutDir = t.TempDir()
	if len(cfg.HarnessHosts) > 0 || cfg.Validate() != nil {
		t.Errorf("harness hosts %q, Validate %v", cfg.HarnessHosts, cfg.Validate())
	}
}

// Cursor's model API is every cursor.sh service (its key goes only to the exchange on api2, the
// session token it gets everywhere else): a world on any of them is refused as on the key's scope,
// and *.cursor.sh stays the harness's; its auxiliary hosts (Statsig) still go to a world reaching
// them.
func TestCursorModelHostsStayTheHarness(t *testing.T) {
	h := lookupHarness("cursor")
	spec := Spec{Harness: "cursor"}
	for _, host := range []string{"api2direct.cursor.sh", "api3.cursor.sh", "repo42.cursor.sh", "*.cursor.sh", "API2.Cursor.sh:443"} {
		w := pattern.Spec{Host: host, Path: "/*"}
		err := refuseHarnessOverlap(h, spec, []proxy.WorldPattern{{Who: `credential "w"`, Spec: w}})
		if err == nil || !strings.Contains(err.Error(), "-harness chat") {
			t.Errorf("a world on %s: %v", host, err)
		}
		if got := harnessHosts(h, spec, []pattern.Spec{w}); !slices.Contains(got, "*.cursor.sh") {
			t.Errorf("a world on %s took *.cursor.sh: %q", host, got)
		}
	}
	err := refuseHarnessOverlap(h, spec, []proxy.WorldPattern{{Who: `credential "w"`, Spec: pattern.Spec{Host: "api3.cursor.sh", Path: "/*"}}})
	if err == nil || !strings.Contains(err.Error(), "the harness's model API (cursor's") {
		t.Errorf("the refusal doesn't say it's the model API: %v", err)
	}
	statsig := pattern.Spec{Host: "statsig.com", Path: "/*"}
	if refuseHarnessOverlap(h, spec, []proxy.WorldPattern{{Who: `credential "s"`, Spec: statsig}}) != nil ||
		slices.Contains(harnessHosts(h, spec, []pattern.Spec{statsig}), "statsig.com") {
		t.Error("an auxiliary host the world reaches isn't the world's")
	}
}

// A key pasted where the harness key's variable belongs (one shaped like a variable's name, so
// it resolves, to nothing) is never named in the error.
func TestHarnessKeyErrorNeverNamesAPastedKey(t *testing.T) {
	const pasted = "A1B2C3D4E5F6G7H8J9K0"
	r := &run{spec: Spec{Harness: "claude-code", KeyEnv: pasted}, h: lookupHarness("claude-code"), rec: &rec.Record{}}
	r.store.creds = map[string]*credRun{}
	err := r.loadCredentials()
	if err == nil || strings.Contains(err.Error(), pasted) || !strings.Contains(err.Error(), "not shown") {
		t.Errorf("%v", err)
	}
}
