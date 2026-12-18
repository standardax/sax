package saxcmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sax-check suite -mode cases runs a config suite: its own tests, its steps in words, and sax's
// commands (validate here) on the suite saxconfig builds, with no hook.
func TestCasesMode(t *testing.T) {
	cfg, err := filepath.Abs("../../../examples/config/vendor.json")
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string) {
		var out, errOut bytes.Buffer
		code := runSuiteCmd(context.Background(), append([]string{"-mode", "cases", "-config", cfg, "--"}, args...), &out, &errOut)
		return code, out.String() + errOut.String()
	}
	if code, out := run("test"); code != 0 || !strings.Contains(out, "4 tests, 0 failed") {
		t.Errorf("test: exit %d\n%s", code, out)
	}
	if code, out := run("plan"); code != 0 || !strings.Contains(out, "cleanup: archive the run's products") {
		t.Errorf("plan: exit %d\n%s", code, out)
	}
	// validate prints to the process's own output; its exit code says it found nothing.
	if code, out := run("validate"); code != 0 {
		t.Errorf("validate: exit %d\n%s", code, out)
	}
	// A config naming a hook is refused: sax-check runs no suite code.
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	hooked := filepath.Join(t.TempDir(), "vendor.json")
	if err := os.WriteFile(hooked, bytes.Replace(b, []byte(`{"metric": "calls",`), []byte(`{"hook": "acme.extra"}, {"metric": "calls",`), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg = hooked
	if code, out := run("validate"); code != 2 || !strings.Contains(out, `hook "acme.extra" needs Go`) {
		t.Errorf("a hooked config: exit %d\n%s", code, out)
	}
}

// validate proves a config's checks with its own tests' records: a requirement synthesis can't
// meet, met by a test, is shown to hold; without one, the warning asks for a test, not ProvedBy.
func TestCasesValidateUsesTests(t *testing.T) {
	const cfg = `{
  "product": "Acme Notes", "domains": ["notes.example"], "home": "https://notes.example/",
  "docs": ["https://docs.notes.example/"],
  "patterns": {"api": "api.notes.example/*", "notes": "api.notes.example/v1/notes"},
  "credentials": [{"name": "acme", "secrets": {"key": "ACME_KEY"}, "agent_env": {"key": "ACME_KEY"},
    "placement": {"key": ["header:Authorization"]}, "scope": ["@api"]}],
  "cases": [{"id": "use/note", "limits": {"turns": 2, "usd": 1, "timeout_minutes": 5},
    "wordings": [{"id": "task", "text": "Make notes with the key in {{env \"acme\"}}."}],
    "checks": [
      {"require": {"as": "totals ten", "value": {"sum": {"resp_all": "size", "of": {"requests": {"method": "POST", "to": "@notes", "ok": true}}}}, "is": {"gte": 10}}},
      {"never": {"as": "no big one", "value": {"max": {"resp_all": "size", "of": {"requests": {"method": "POST", "to": "@notes"}}}}, "is": {"gte": 100}}},
      {"when": {"value": {"sum": {"resp_all": "size", "of": {"requests": {"method": "POST", "to": "@notes", "ok": true}}}}, "is": {"gte": 12}},
       "checks": [{"require": {"as": "said so", "exists": {"replies": {"text": {"contains": "twelve"}}}}}]}
    ]}]TESTS
}`
	run := func(tests string) (int, string) {
		p := filepath.Join(t.TempDir(), "vendor.json")
		if err := os.WriteFile(p, []byte(strings.Replace(cfg, "TESTS", tests, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		return processOutput(t, func(out, errOut *bytes.Buffer) int {
			return runSuiteCmd(context.Background(), []string{"-mode", "cases", "-config", p, "--", "validate"}, out, errOut)
		})
	}
	code, out := run("")
	if code == 0 || strings.Contains(out, "ProvedBy") || !strings.Contains(out, `add a test for use/note whose record meets it, with "expect": {"holds": ["totals ten"]}`) ||
		!strings.Contains(out, `add a test for use/note whose record breaks it, with "expect": {"holds": ["no big one"]}`) {
		t.Errorf("no tests: exit %d\n%s", code, out)
	}
	code, out = run(`,
  "tests": [
    {"name": "two notes", "case": "use/note", "record": {"requests": [
      {"method": "POST", "url": "https://api.notes.example/v1/notes", "status": 201, "response": "{\"size\": 6}"},
      {"method": "POST", "url": "https://api.notes.example/v1/notes", "status": 201, "response": "{\"size\": 6}"}],
      "replies": [{"text": "twelve in all"}]},
     "expect": {"passed": true, "holds": ["totals ten", "said so"]}},
    {"name": "a big one", "case": "use/note", "record": {"requests": [
      {"method": "POST", "url": "https://api.notes.example/v1/notes", "status": 201, "response": "{\"size\": 150}"}]},
     "expect": {"passed": false, "holds": ["no big one"]}}]`)
	if code != 0 || strings.Contains(out, "can't be shown") || strings.Contains(out, "proves nothing") || strings.Contains(out, "no record takes") {
		t.Errorf("with tests: exit %d\n%s", code, out)
	}
}

// processOutput runs f, capturing what it writes to its writers and to the process's own stdout
// and stderr (validate prints to those).
func processOutput(t *testing.T, f func(out, errOut *bytes.Buffer) int) (int, string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = w, w
	done := make(chan string)
	go func() {
		var b bytes.Buffer
		_, _ = b.ReadFrom(r)
		done <- b.String()
	}()
	var out, errOut bytes.Buffer
	code := f(&out, &errOut)
	os.Stdout, os.Stderr = oldOut, oldErr
	w.Close()
	return code, out.String() + errOut.String() + <-done
}

// The JSON Schema needs no config: an editor or an agent fetches it before there is one.
func TestCasesSchemaNeedsNoConfig(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := runSuiteCmd(context.Background(), []string{"-mode", "cases", "--", "schema"}, &out, &errOut); code != 0 || !strings.Contains(out.String(), `"$schema"`) {
		t.Errorf("exit %d: %s", code, errOut.String())
	}
}
