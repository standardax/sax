package saxconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/verdict"
)

// TestV2AcmeMail: the v2 example of a read-only question loads through Open as its expansion,
// its offline tests and guard tests pass, and each test's record settles to the state it
// expects: the recorded run to pass, each mistake to fail.
func TestV2AcmeMail(t *testing.T) {
	c, err := Open("../examples/v2/acme-mail/sax.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Expansion == nil {
		t.Fatal("no expansion")
	}
	// The digest binds the document to the defaults' revision this package exports.
	sum := sha256.Sum256(append(fmt.Appendf(nil, "defaults_rev %d\n", DefaultsRev), c.Expansion.Document...))
	if DefaultsRev < 1 || c.Expansion.Digest != hex.EncodeToString(sum[:]) {
		t.Errorf("digest %s isn't the document's under defaults_rev %d", c.Expansion.Digest, DefaultsRev)
	}
	for _, w := range c.Warnings {
		t.Errorf("warning: %s: %s", w.Path, w.Message)
	}
	results := append(c.RunTests(), c.RunGuardTests()...)
	if len(results) != 9 {
		t.Errorf("%d tests", len(results))
	}
	for _, r := range results {
		if len(r.Failures) > 0 {
			t.Errorf("%s: %s", r.Name, strings.Join(r.Failures, "; "))
		}
	}
	if n := c.Samples(results)["ops/did-it-bounce"]; n != 1 {
		t.Errorf("%d recorded samples ground the case", n)
	}
	for _, tc := range c.tests {
		run := saxhook.Case(c.cases[tc.caseID], c.Suite).Judge(tc.proof, nil)
		verdict.Settle(&run, verdict.RecordFacts{})
		want := verdict.StateFail
		if *tc.passed {
			want = verdict.StatePass
		}
		if run.State != want {
			t.Errorf("%s: settled %s (%s), want %s", tc.name, run.State, run.StateWhy, want)
		}
	}
}

// TestV2KitchenSink: a v2 config using most of the format expands into a document the v1
// loader accepts with no problem: every lowering is one v1 knows.
func TestV2KitchenSink(t *testing.T) {
	c, err := Open("../internal/configv2/testdata/kitchen/sax.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range c.Warnings {
		t.Logf("warning: %s: %s", w.Path, w.Message)
	}
	if len(c.cases) != 2 {
		t.Errorf("%d cases", len(c.cases))
	}
}

// TestV2ProblemsPointAtTheSource: a problem the v1 loader finds in an expansion names the v2
// file and line it came from.
func TestV2ProblemsPointAtTheSource(t *testing.T) {
	dir := t.TempDir()
	cfg := `version: 2
product: Acme Mail
domains: [acme-mail.example]
docs: [https://acme-mail.example/docs]
api: {base: 'https://api.acme-mail.example', key: K, secret: S, class: test}
guards:
  - name: odd
    method: POST
    urls: ['api.acme-mail.example/emails']
    when: {to: {judge: nope}}
cases:
  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`
	if err := os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Open(filepath.Join(dir, "sax.yaml"), nil)
	if err == nil || !strings.Contains(err.Error(), "sax.yaml:7:5 (expanded /guards/0") {
		t.Errorf("got %v", err)
	}
}

// TestV2TwoAgentKeys: a case whose agent holds two keys loads, its key metric counting both.
func TestV2TwoAgentKeys(t *testing.T) {
	dir := t.TempDir()
	cfg := `version: 2
product: Acme Mail
domains: [acme-mail.example]
docs: [https://acme-mail.example/docs]
api: {base: 'https://api.acme-mail.example', key: K, secret: S, class: test}
keys:
  - {name: hooks, role: agent, class: test, secrets: {key: HOOKS}, agent_env: {key: HOOKS_KEY}, placement: {key: ['header:X-Hook-Key']}, scope: ['hooks.acme-mail.example/*']}
guards: [read-only]
allow: [{method: POST, endpoint: /emails}]
cases:
  - id: a
    docs: [https://acme-mail.example/d]
    keys: [hooks, key]
    task: Send the welcome email, then register a hook for its events.
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
      - reply_mentions: [sent]
`
	if err := os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := Open(filepath.Join(dir, "sax.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(c.Expansion.Document)
	for _, want := range []string{`"using": "hooks"`, `"hooks.acme-mail.example/*"`, `"except": [`} {
		if !strings.Contains(doc, want) {
			t.Errorf("the expansion has no %s", want)
		}
	}
}

// TestV2Exercise: a v2 build case with an exercise expands into the engine's version-2 fields,
// and its tests settle as the format promises: the app's correlated call passes; the agent's own
// call, or the app's at startup, fails; a record without the exercise isn't graded; a state read of
// the object {{run.token}} names holds on its read after alone.
func TestV2Exercise(t *testing.T) {
	c, err := Open("../internal/configv2/testdata/exercise/sax.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	if st := c.verifySteps["build/checkout"]; len(st) != 1 || st[0].pollUntil == nil || st[0].pollMax != 30*time.Second || !st[0].pollContinue {
		t.Errorf("the polled state's step %+v", st)
	}
	results := c.RunTests()
	if len(results) != 6 {
		t.Errorf("%d tests", len(results))
	}
	for _, r := range results {
		if len(r.Failures) > 0 {
			t.Errorf("%s: %s", r.Name, strings.Join(r.Failures, "; "))
		}
	}
}

// TestV2VeridexRecorded: the format's build example, without its app_state fact (the engine
// doesn't snapshot the workspace yet), loads, expands and grades recorded runs: the app's
// correlated call with the judge's pass passes; the agent's own call, or the app's at startup
// without the run's token, fails.
func TestV2VeridexRecorded(t *testing.T) {
	src := "../examples/v2/veridex"
	dir := t.TempDir()
	b, err := os.ReadFile(filepath.Join(src, "sax.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := string(b)
	appState := "      - app_state: data/users.json\n        item: {at: users, has: {email: 'stanley+{{run.token}}@example.com', veridex_decision: '{{facts.eval.decision}}'}}\n        as: the app recorded Veridex's decision on the user\n"
	if !strings.Contains(cfg, appState) {
		t.Fatal("the example's app_state fact moved")
	}
	cfg = strings.Replace(cfg, appState, "", 1)
	cfg = strings.Replace(cfg, "version: 2\n", "version: 2\ninclude: [tests.yaml]\n", 1)
	tests, err := os.ReadFile("../internal/configv2/testdata/veridex-recorded/tests.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{"sax.yaml": []byte(cfg), "tests.yaml": tests} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c, err := Open(filepath.Join(dir, "sax.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	results := c.RunTests()
	if len(results) != 3 {
		t.Errorf("%d tests", len(results))
	}
	for _, r := range results {
		if len(r.Failures) > 0 {
			t.Errorf("%s: %s", r.Name, strings.Join(r.Failures, "; "))
		}
	}
}

// TestV2GuardsAndVarsLoad: what the expander writes for wildcard scopes with an allowed write, a
// step URL with a query, namespaced wording vars and the top level's parallel loads as v1.
func TestV2GuardsAndVarsLoad(t *testing.T) {
	dir := t.TempDir()
	cfg := `version: 2
product: Acme Mail
domains: [acme-mail.example]
docs: [https://acme-mail.example/docs]
api: {base: 'https://api.acme-mail.example', key: K, secret: S, class: test}
keys:
  - {name: hooks, role: agent, class: test, secrets: {key: HOOKS}, agent_env: {key: HOOKS_KEY}, placement: {key: ['header:X-Hook-Key']}, scope: ['*.acme-mail.example/*']}
guards: [read-only]
allow: [{method: POST, endpoint: hooks.acme-mail.example/search}]
limits: {parallel: 2}
cases:
  - id: a
    docs: [https://acme-mail.example/d]
    keys: [hooks, key]
    task: Which hooks fire for {{setup.first}} in run {{run.id}}?
    follow_up: And for {{setup.run_id}}?
    setup:
      - {get: 'https://api.acme-mail.example?limit=1', save: {first: data.0.id, run_id: data.0.id}}
    verify:
      - calls: POST hooks.acme-mail.example/search
        body: {hits: {gte: 1}}
      - reply_mentions: [fires]
`
	if err := os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := Open(filepath.Join(dir, "sax.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(c.Expansion.Document)
	for _, want := range []string{`"*.acme-mail.example/*"`, `"hooks.acme-mail.example/search"`, `"https://api.acme-mail.example/?limit=1"`,
		`{{._v2_s_first}}`, `{{._v2_r_id}}`, `{{._v2_s_run_id}}`} {
		if !strings.Contains(doc, want) {
			t.Errorf("the expansion has no %s", want)
		}
	}
}
