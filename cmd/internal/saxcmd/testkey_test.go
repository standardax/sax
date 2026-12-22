package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/saxconfig"
)

// liveLookingTestKey is a made-up key, in a config marked class: test, that looks live.
const liveLookingTestKey = "acme_live_9x8y7z6w5v4u3t2s1r0q"

// holdsKeyPart reports whether s holds any 8 characters of liveLookingTestKey in a row.
func holdsKeyPart(s string) bool {
	for i := 0; i+8 <= len(liveLookingTestKey); i++ {
		if strings.Contains(s, liveLookingTestKey[i:i+8]) {
			return true
		}
	}
	return false
}

// readConfigWithout is the issue's repro: skills/sax-author/examples/read copied, with its
// require_prefix line taken out unless keep.
func readConfigWithout(t *testing.T, keep bool) string {
	t.Helper()
	src := filepath.Join("..", "..", "..", "skills", "sax-author", "examples", "read")
	dst := t.TempDir()
	if err := os.CopyFS(dst, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dst, "sax.yaml")
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !keep {
		b = []byte(strings.Replace(string(b), "  require_prefix: am_test_\n", "", 1))
	} else {
		b = []byte(strings.Replace(string(b), "require_prefix: am_test_", "require_prefix: acme_live_", 1))
	}
	if err := os.WriteFile(cfg, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// TestDoctorLiveLookingTestKey: doctor --for use asks, as a failing row with its own fix, about a
// class: test key that looks live (never also a passing row for it), says nothing with a matching
// require_prefix, fails a key that doesn't start with its require_prefix, and never shows any part
// of the key.
func TestDoctorLiveLookingTestKey(t *testing.T) {
	stubGate(t, nil)
	t.Setenv("ANTHROPIC_API_KEY", "set-for-the-test")
	t.Setenv("ACME_MAIL_TEST_KEY", liveLookingTestKey)
	doctor := func(cfg string, json bool) (int, string) {
		args := []string{"doctor", "--for", "use", "-config", cfg, "-harness", "claude-code", "-sax-dir", "../../.."}
		if json {
			args = append(args, "--format", "json")
		}
		var out, errb bytes.Buffer
		code := run(context.Background(), args, &out, &errb)
		return code, out.String() + errb.String()
	}
	cfg := readConfigWithout(t, false)
	code, out := doctor(cfg, false)
	if code != 1 || !strings.Contains(out, "FAIL key key/key: ACME_MAIL_TEST_KEY looks like a live key") || !strings.Contains(out, "Did you mean live?") ||
		!strings.Contains(out, "fix: a test key: set require_prefix") || strings.Contains(out, "ok   key key/key") || holdsKeyPart(out) {
		t.Fatalf("no require_prefix: exit %d\n%s", code, out)
	}
	if code, out := doctor(cfg, true); code != 1 || !strings.Contains(out, "require_prefix") || holdsKeyPart(out) {
		t.Errorf("json: exit %d\n%s", code, out)
	}
	if _, out := doctor(readConfigWithout(t, true), false); strings.Contains(out, "FAIL key key/key") || holdsKeyPart(out) {
		t.Errorf("a matching require_prefix:\n%s", out)
	}
	t.Setenv("ACME_MAIL_TEST_KEY", "am_live_wrongprefix0123456789")
	if _, out := doctor(filepath.Join("..", "..", "..", "skills", "sax-author", "examples", "read", "sax.yaml"), false); !strings.Contains(out, "doesn't start with the prefix its require_prefix asks for") ||
		strings.Contains(out, "am_test_") || strings.Contains(out, "wrongprefix") {
		t.Errorf("a key without its require_prefix:\n%s", out)
	}
	// Two credentials sharing one reference are each checked: a live one beside a test one.
	refs := suiteKeyRefs([]byte(`{"credentials":[{"name":"a","live":true,"secrets":{"key":"K"}},{"name":"b","secrets":{"key":"K"},"require_prefix":{"key":"x_"}},{"name":"m","flow":"mcp_oauth","secrets":{"token":"T"}}]}`))
	if len(refs) != 3 || !refs[0].live || refs[1].live || refs[1].requirePrefix != "x_" || !refs[2].live {
		t.Errorf("refs %+v", refs)
	}
}

// TestTestUseLiveLookingTestKey: the issue's repro, sax test use on a config whose class: test key
// looks live, run where no one can answer: exit 2 before any run, naming require_prefix, no part of
// the key in the output.
func TestTestUseLiveLookingTestKey(t *testing.T) {
	stubGate(t, nil)
	t.Setenv("ANTHROPIC_API_KEY", "set-for-the-test")
	t.Setenv("ACME_MAIL_TEST_KEY", liveLookingTestKey)
	t.Setenv(cli.NonInteractiveEnv, "1")
	cfg := readConfigWithout(t, false)
	code, all := processOutput(t, func(out, errb *bytes.Buffer) int {
		return run(context.Background(), []string{"test", "use", "--full", "--harness", "claude-code", "--config", cfg, "--max-usd", "5", "--run-dir", t.TempDir()}, out, errb)
	})
	if code != 2 || !strings.Contains(all, "require_prefix") || holdsKeyPart(all) {
		t.Fatalf("exit %d\n%s", code, all)
	}
}

// TestLegacyKeyedTestKey: a vendor.json key (not live, no require_prefix) that looks live is asked
// about before -keyed's preflight: refused (exit 2) when no one answers; a person's "test" carries
// on and is passed to the steps (cli.TestKeysAnsweredEnv); a require_prefix or live: true asks
// nothing.
func TestLegacyKeyedTestKey(t *testing.T) {
	t.Setenv("ACME_TEST_KEY", liveLookingTestKey)
	t.Setenv(cli.TestKeysAnsweredEnv, "")
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(answers ...string) *int {
		n := 0
		testKeyAsk = func(string) (string, bool) {
			n++
			if len(answers) == 0 {
				return "", false
			}
			a := answers[0]
			answers = answers[1:]
			return a, true
		}
		return &n
	}
	t.Cleanup(func() { testKeyAsk = nil })
	var errb bytes.Buffer
	n := ask()
	if code := legacyTestKey(context.Background(), c, options{}, []string{modeKeyed}, &errb); code != 2 || *n != 1 ||
		!strings.Contains(errb.String(), "require_prefix") || holdsKeyPart(errb.String()) {
		t.Fatalf("no one to answer: exit %d, asked %d\n%s", code, *n, errb.String())
	}
	n = ask("test")
	errb.Reset()
	if code := legacyTestKey(context.Background(), c, options{}, []string{modeKeyed}, &errb); code != 0 || *n != 1 || len(os.Getenv(cli.TestKeysAnsweredEnv)) != 64 || holdsKeyPart(errb.String()+os.Getenv(cli.TestKeysAnsweredEnv)) {
		t.Fatalf("answered test: exit %d, asked %d, env %q", code, *n, os.Getenv(cli.TestKeysAnsweredEnv))
	}
	// The step's own sax process, with no one to answer, carries on with that answer.
	child := cli.NewTestKeys()
	child.Ask = func(string) (string, bool) { return "", false }
	if err := child.CheckUses(context.Background(), []cli.KeyUse{{Name: c.credName(), Part: "key", Ref: c.Credential.Secret}}); err != nil {
		t.Errorf("the step asked again: %v", err)
	}
	n = ask()
	if code := legacyTestKey(context.Background(), c, options{}, []string{modeKeyless}, &errb); code != 0 || *n != 0 {
		t.Errorf("keyless: exit %d, asked %d", code, *n)
	}
	for name, edit := range map[string]func(){
		"require_prefix": func() { c.Credential.RequirePrefix = "acme_live_" },
		"live":           func() { c.Credential.RequirePrefix, c.Credential.Live = "", true },
	} {
		edit()
		n = ask()
		if code := legacyTestKey(context.Background(), c, options{}, []string{modeKeyed}, &errb); code != 0 || *n != 0 {
			t.Errorf("%s: exit %d, asked %d", name, code, *n)
		}
	}
	// vendor.json's require_prefix reaches the keyed run's credential (held as it's read), never a
	// keyless one's.
	c.Credential.Live, c.Credential.RequirePrefix = false, "acme_test_"
	if got := c.credential(modeKeyed).RequirePrefix["key"]; got != "acme_test_" {
		t.Errorf("keyed require_prefix %q", got)
	}
	if got := c.credential(modeKeyless).RequirePrefix; got != nil {
		t.Errorf("keyless require_prefix %v", got)
	}
	var raw map[string]any
	b, _ := json.Marshal(c.Credential)
	json.Unmarshal(b, &raw)
	if raw["require_prefix"] != "acme_test_" {
		t.Errorf("json %s", b)
	}
}

// TestRecordLiveLookingTestKey: config record asks about a class: test key that looks live before
// its first case's baseline: with no one to answer, exit 2, nothing recorded, no part of the key.
func TestRecordLiveLookingTestKey(t *testing.T) {
	t.Setenv("ACME_MAIL_TEST_KEY", liveLookingTestKey)
	t.Setenv(cli.NonInteractiveEnv, "1")
	cfg := readConfigWithout(t, false)
	c, err := saxconfig.Open(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(t.TempDir(), "rec")
	img, sb, no, live := "", "", "", false
	f := &recordFlags{runDir: &runDir, approve: &no, image: &img, sandbox: &sb, allowLive: &live, judge: &no, judgeKey: &no}
	var out, errb bytes.Buffer
	code := runRecord(context.Background(), c, saxhook.Suite(c.Suite), filepath.Dir(cfg), f, &out, &errb)
	all := out.String() + errb.String()
	if code != 2 || !strings.Contains(all, "require_prefix") || holdsKeyPart(all) {
		t.Fatalf("exit %d\n%s", code, all)
	}
	if _, err := os.Stat(filepath.Join(runDir, "baseline")); err == nil {
		t.Error("a baseline ran")
	}
}

// TestKeyedPreflightHoldsRequirePrefix: vendor.json's require_prefix is held before -keyed's
// preflight sends the key: a key without it blocks, as a setup failure, with nothing sent and
// neither the key nor the prefix shown.
func TestKeyedPreflightHoldsRequirePrefix(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	spec := stubPreflight(t, runfiles.Preflight{Result: runfiles.PreflightPass})
	c.Credential.RequirePrefix = "acme_test_" // the stub's key is acme_sk_…
	got := keyedPreflight(context.Background(), c, options{runDir: t.TempDir()}, probeSaw(401, nil))
	if got.Result != runfiles.PreflightSetupFailure || !strings.Contains(got.Message, "require_prefix") || strings.Contains(got.Message, "acme_test_") ||
		strings.Contains(got.Message, "acme_sk_") || spec.Key.Real != "" {
		t.Fatalf("%+v (sent: %v)", got, spec.Key.Real != "")
	}
	c.Credential.RequirePrefix = "acme_sk_"
	if got := keyedPreflight(context.Background(), c, options{runDir: t.TempDir()}, probeSaw(401, nil)); got.Result != runfiles.PreflightPass || spec.Key.Real == "" {
		t.Errorf("a matching prefix: %+v", got)
	}
}
