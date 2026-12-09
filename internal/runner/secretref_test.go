package runner

import (
	"context"
	"github.com/standardax/sax/internal/detect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/secrets/gcpsm"
	"github.com/standardax/sax/internal/secrets/onepassword"
)

// mapSource is a secret manager over a map, counting its batches.
type mapSource struct {
	scheme  string
	vals    map[string]string
	batches atomic.Int32
}

func (m *mapSource) Scheme() string { return m.scheme }
func (m *mapSource) ResolveBatch(_ context.Context, refs []string) (map[string]string, error) {
	m.batches.Add(1)
	out := map[string]string{}
	for _, r := range refs {
		if v, ok := m.vals[r]; ok {
			out[r] = v
		}
	}
	return out, nil
}

var refAPI = CredentialSpec{Name: "api", Flow: FlowStatic, Secrets: map[string]string{"key": "op://Vault/API/key"},
	AgentEnv: map[string]string{"key": "API_KEY"}, Placement: map[string][]string{"key": {"header:Authorization"}}}
var refHook = CredentialSpec{Name: "hook", Flow: FlowSigning, Secrets: map[string]string{"secret": "op://Vault/Hook/secret"},
	AgentEnv: map[string]string{"secret": "HOOK_SECRET"}, Placement: map[string][]string{"secret": {"header:Authorization"}}}

func opResolver(t *testing.T) (*secrets.Resolver, *mapSource) {
	linkOnePassword(t)
	src := &mapSource{scheme: "op", vals: map[string]string{
		"op://Vault/API/key":      "pk_live_fromvault_0123456789",
		"op://Vault/Hook/secret":  "whsec_fromvault_abcdef0123",
		"op://Vault/Harness/key":  "sk-ant-api03-" + strings.Repeat("v", 40),
		"op://Vault/Judge/apikey": "sk-ant-api03-judge-" + strings.Repeat("j", 30),
	}}
	return secrets.NewResolver(secrets.Env{}, src), src
}

// A run reads its credentials and its harness key through the secret sources, in one batch, and
// redacts what they resolved.
func TestRunResolvesSecretReferences(t *testing.T) {
	res, src := opResolver(t)
	spec := testSpec(t, "x/refs")
	spec.KeyEnv = "op://Vault/Harness/key"
	spec.Credentials = []CredentialSpec{refAPI, refHook}
	spec.Secrets = res
	r := runFake(t, spec, Hooks{Drive: startOnly}, &fakeSess{})
	if src.batches.Load() != 1 {
		t.Errorf("%d batches, want one", src.batches.Load())
	}
	if r.Record.Placeholders["api/key"] == "" || strings.Contains(r.Record.Placeholders["api/key"], "fromvault") {
		t.Errorf("placeholder %q", r.Record.Placeholders["api/key"])
	}

	spec = testSpec(t, "x/refs")
	spec.Credentials = []CredentialSpec{{Name: "api", Secrets: map[string]string{"key": "op://Vault/Absent/key"}, Placement: map[string][]string{"key": {"header:Authorization"}}}}
	spec.Secrets = res
	_, err := Run(context.Background(), spec, Hooks{Drive: startOnly})
	if err == nil || !strings.Contains(err.Error(), "credential api: op://Vault/Absent/key is not set") {
		t.Fatalf("got %v", err)
	}
}

// A saved run's redactor and offline Exec's Signing values come through the sources too; the
// env-only resolver (the manifest's) never asks a secret manager.
func TestSavedRunResolvesSecretReferences(t *testing.T) {
	res, src := opResolver(t)
	red, vals, err := SavedRedactor(context.Background(), []CredentialSpec{refAPI, refHook}, nil, "", res, detect.Config{}, "op://Vault/Judge/apikey")
	if err != nil {
		t.Fatal(err)
	}
	out := red.String("pk_live_fromvault_0123456789 whsec_fromvault_abcdef0123 sk-ant-api03-judge-" + strings.Repeat("j", 30))
	if out != "[redacted api/key] [redacted hook/secret] [redacted harness/key]" || len(vals) != 3 {
		t.Fatalf("redacted %q (%d values)", out, len(vals))
	}

	before := src.batches.Load()
	red, _, err = SavedRedactor(context.Background(), []CredentialSpec{refAPI}, nil, "", nil, detect.Config{})
	if err != nil || src.batches.Load() != before {
		t.Fatalf("the env-only redactor asked a source: %v", err)
	}
	if red.String("pk_live_fromvault_0123456789") != "pk_live_fromvault_0123456789" {
		t.Fatal("the env-only redactor can't know a vault's value")
	}

	_, r := offlineRun(t)
	r.Placeholders["api/key"] = "pk_test_placeholder01"
	env := SavedCredEnv(r, []CredentialSpec{refAPI, refHook}, res)
	got, err := env("hook", false)
	if err != nil || got["HOOK_SECRET"] != "whsec_fromvault_abcdef0123" {
		t.Fatalf("Signing value %v %v", got, err)
	}
}

// linkOnePassword links the 1Password integration for one test, as a suite's blank import does.
func linkOnePassword(t *testing.T) {
	t.Helper()
	if secrets.Registered("op") {
		return
	}
	onepassword.Register()
	t.Cleanup(func() { secrets.UnregisterScheme("op") })
}

// linkGCPSM links the gcp integration's Secret Manager source for one test, as a suite's blank
// import does.
func linkGCPSM(t *testing.T) {
	t.Helper()
	if secrets.Registered("gcpsm") {
		return
	}
	gcpsm.Register()
	t.Cleanup(func() { secrets.UnregisterScheme("gcpsm") })
}
