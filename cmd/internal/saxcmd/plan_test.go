package saxcmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A sax-check run under a plan holds what's left of it (or -max-usd, the lower) before its first
// paid step and settles what its steps spent; it's refused (exit 2) when vendor.json or sax.lock
// changed, a harness or model differs, the credential is live in keyed runs, or with -yes or
// -allow-live, and (exit 3) when the plan's money is spent.
func TestCheckPlan(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	b, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "vendor.json")
	if err := os.WriteFile(cfgPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	plan := filepath.Join(dir, "plan.json")
	o := options{config: cfgPath, harness: "claude-code,codex", n: 1, maxUSD: 10, plan: plan, planUSD: 4}
	start := func(o options, mode string) (*checkPlan, int, string) {
		var w bytes.Buffer
		modes, pick := planSteps(c, o, mode)
		p, code := startCheckPlan(ctx, c, o, mode, pick, estimateOf(c, o, modes, pick, nil), &w)
		return p, code, w.String()
	}
	p, code, out := start(o, modeKeyless)
	if code != 0 || p.capUSD != 4 || !strings.Contains(out, "$0.00 of $4.00 spent") {
		t.Fatalf("start: %d %+v %s", code, p, out)
	}
	if _, err := os.Stat(plan); err == nil {
		t.Fatal("the plan was made before the run held it")
	}
	if code := p.hold(ctx, 1, &bytes.Buffer{}); code != 0 {
		t.Fatalf("hold: %d", code)
	}
	var w bytes.Buffer
	p.settle(1.25, "", &w)
	if !strings.Contains(w.String(), "$1.25 of $4.00 spent, $2.75 left") {
		t.Fatalf("settle: %s", w.String())
	}
	o.planUSD = 0
	if p, code, _ := start(o, modeKeyless); code != 0 || p.capUSD != 2.75 {
		t.Fatalf("second run: %d %+v", code, p)
	}
	o2 := o
	o2.maxUSD, o2.maxUSDSet = 1, true
	if p, code, _ := start(o2, modeKeyless); code != 0 || p.capUSD != 1 {
		t.Fatalf("-max-usd 1: %d %+v", code, p)
	}
	o2 = o
	o2.models = map[string]string{"codex": "gpt-6.1-terra"}
	if _, code, out := start(o2, modeKeyless); code != 2 || !strings.Contains(out, "wasn't approved for") {
		t.Errorf("another model: %d %s", code, out)
	}
	if err := os.WriteFile(cfgPath, append(b, ' '), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, code, out := start(o, modeKeyless); code != 2 || !strings.Contains(out, "config changed") {
		t.Errorf("a changed vendor.json: %d %s", code, out)
	}
	live := *c
	cred := *c.Credential
	cred.Live = true
	live.Credential = &cred
	var lw bytes.Buffer
	if _, code := startCheckPlan(ctx, &live, o, modeKeyed, false, estimateOf(&live, o, nil, false, nil), &lw); code != 2 || !strings.Contains(lw.String(), "live") {
		t.Errorf("a live credential: %d %s", code, lw.String())
	}
	for _, bad := range []options{{plan: plan, yes: true}, {plan: plan, live: true}, {planUSD: 3}, {plan: plan, maxUSDSet: true}} {
		if checkPlanFlags(bad, &bytes.Buffer{}) != 2 {
			t.Errorf("%+v not refused", bad)
		}
	}
}

// TestStepChecksIdentity: a full check's step refuses a v2 config that changed after its parent
// estimated and approved it (here, its sax.lock), before it runs anything; the same config runs.
func TestStepChecksIdentity(t *testing.T) {
	src := filepath.Join("..", "..", "..", "examples", "v2", "acme-mail")
	dir := t.TempDir()
	for _, f := range []string{"sax.yaml", "tests.yaml"} {
		b, err := os.ReadFile(filepath.Join(src, f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "sax.yaml")
	c, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := configIdentity(path, c.expansion)
	if err != nil {
		t.Fatal(err)
	}
	if env := identityEnv(options{identity: id}); len(env) != 1 || env[0] != identityVar+"="+id {
		t.Fatalf("a v2 config's steps get no identity: %v", env)
	}
	if err := identityHolds(c, path, id); err != nil {
		t.Errorf("the same config: %v", err)
	}
	t.Setenv(identityVar, id)
	var errb bytes.Buffer
	if code := suiteStep(path, modeKeyless, []string{"list"}, &errb); code != 0 {
		t.Errorf("the approved config's step: exit %d: %s", code, errb.String())
	}
	if err := os.WriteFile(filepath.Join(dir, "sax.lock"), []byte(`{"harnesses": {}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	errb.Reset()
	if code := suiteStep(path, modeKeyless, []string{"list"}, &errb); code != 2 || !strings.Contains(errb.String(), "changed after") {
		t.Errorf("a changed config's step: exit %d: %s", code, errb.String())
	}
	// A v1 config's step gets an empty identity: it must still be v1 (a v2 one there is refused),
	// and an identity inherited from an outer step never reaches it.
	if env := identityEnv(options{}); len(env) != 1 || env[0] != identityVar+"=" {
		t.Errorf("a v1 config's steps: %v", env)
	}
	v1, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := identityHolds(v1, examplePath, ""); err != nil {
		t.Errorf("a v1 config's step: %v", err)
	}
	if err := identityHolds(c, path, ""); err == nil {
		t.Error("a v2 config where the parent loaded a v1 one ran")
	}
}
