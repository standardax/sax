package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/saxconfig"
)

// stubGate makes doctor's outside checks answer without Docker or a build.
func stubGate(t *testing.T, dockerErr error) {
	t.Helper()
	oldD, oldG, oldP, oldR := doctorDocker, gateDocker, gateProxy, doctorResolve
	doctorDocker = func(context.Context) error { return dockerErr }
	gateDocker = func(context.Context, string, string) (string, error) { return "", nil }
	gateProxy = func(context.Context, string) error { return nil }
	doctorResolve = func(context.Context, string) error { return nil }
	t.Cleanup(func() { doctorDocker, gateDocker, gateProxy, doctorResolve = oldD, oldG, oldP, oldR })
}

// TestDoctor: one line per check, a fix under each failure, exit 1 on a failure and 0 without,
// and --for keeps to what a stage needs (no vendor key for pick; nothing of find's needs an agent).
func TestDoctor(t *testing.T) {
	stubGate(t, errors.New("Cannot connect to the Docker daemon"))
	for _, v := range []string{"ANTHROPIC_API_KEY", "CODEX_API_KEY", "GEMINI_API_KEY", "ACME_TEST_KEY"} {
		t.Setenv(v, "")
	}
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"doctor", "-config", examplePath, "-harness", "claude-code", "-sax-dir", "../../.."}, &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "FAIL docker:") || !strings.Contains(out.String(), "fix: start Docker") ||
		!strings.Contains(out.String(), "FAIL harness key claude-code") || !strings.Contains(out.String(), "fix: export the variable") {
		t.Fatalf("exit %d:\n%s%s", code, out.String(), errb.String())
	}
	stubGate(t, nil)
	t.Setenv("ANTHROPIC_API_KEY", "set-for-the-test")
	out.Reset()
	code = run(context.Background(), []string{"doctor", "--for", "pick", "-config", examplePath, "-harness", "claude-code", "-sax-dir", "../../..", "--format", "json"}, &out, &errb)
	var got struct {
		OK     bool          `json:"ok"`
		Checks []doctorCheck `json:"checks"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	for _, c := range got.Checks {
		if c.Name == "keyed secret" || c.Name == "key reference" {
			t.Errorf("pick checks the vendor's key: %+v", c)
		}
	}
	if code != 0 || !got.OK {
		t.Errorf("pick with its key set: exit %d %+v", code, got)
	}
	// find runs no agent: no Docker, proxy or key is checked, even with Docker down.
	stubGate(t, errors.New("Cannot connect to the Docker daemon"))
	t.Setenv("ANTHROPIC_API_KEY", "")
	out.Reset()
	if code := run(context.Background(), []string{"doctor", "--for", "find", "-config", examplePath}, &out, &errb); code != 0 || strings.Contains(out.String(), "docker") || strings.Contains(out.String(), "harness key") {
		t.Errorf("find: exit %d\n%s", code, out.String())
	}
	stubGate(t, nil)
	if code := run(context.Background(), []string{"doctor", "--for", "nothing"}, &out, &errb); code != 2 {
		t.Errorf("--for nothing: exit %d", code)
	}
}

// TestInstructions: the index, a topic with its examples written in, JSON, and an unknown topic.
func TestInstructions(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"instructions"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "examples") {
		t.Fatalf("index: %d %s", code, out.String())
	}
	out.Reset()
	if code := run(context.Background(), []string{"instructions", "examples"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "# fails: V-NO-PROOF") || !strings.Contains(out.String(), "config.v2") {
		t.Fatalf("examples: %d %s", code, out.String())
	}
	out.Reset()
	if code := run(context.Background(), []string{"instructions", "proof", "--format", "json"}, &out, &errb); code != 0 {
		t.Fatalf("json: %d", code)
	}
	var j map[string]any
	if err := json.Unmarshal(out.Bytes(), &j); err != nil || j["schema_version"] != "config.v2" || j["topic"] != "proof" {
		t.Errorf("json: %v %v", err, j)
	}
	if _, ok := j["summaries"].(map[string]any)["exercise"]; !ok {
		t.Errorf("json: no summaries: %v", j)
	}
	if code := run(context.Background(), []string{"instructions", "kinds"}, &out, &errb); code != 2 {
		t.Errorf("unknown topic: exit %d", code)
	}
	// skill: the whole sax-author skill, as the repository has it, with no topic footer.
	out.Reset()
	want, _ := os.ReadFile("../../../skills/sax-author/SKILL.md")
	if code := run(context.Background(), []string{"instructions", "skill"}, &out, &errb); code != 0 || out.String() != string(want) {
		t.Errorf("skill: exit %d, %d bytes, want the %d of SKILL.md", code, out.Len(), len(want))
	}
}

// TestFormatJSON: stdout is one JSON document and, on a failure, stderr one envelope, typed.
func TestFormatJSON(t *testing.T) {
	for _, c := range []struct {
		args       []string
		exit       int
		errType    string
		wantResult bool
	}{
		{[]string{"--format=json", "suite", "-config", "nowhere.json", "--", "run"}, 2, "config", false},
		{[]string{"experience", "--format=json"}, 2, "usage", false},
		{[]string{"--format", "json", "test", "nothing"}, 2, "usage", false},
		{[]string{"--format", "json", "-config", "nowhere.json"}, 2, "config", false},
		{[]string{"live-notice", "-config", examplePath, "-json", "--format", "json"}, 0, "", true},
	} {
		var out, errb bytes.Buffer
		code := entry(context.Background(), c.args, &out, &errb)
		var res result
		if err := json.Unmarshal(out.Bytes(), &res); err != nil || strings.Count(strings.TrimSpace(out.String()), "\n") != 0 {
			t.Errorf("%v: stdout isn't one JSON line: %v %q", c.args, err, out.String())
			continue
		}
		if code != c.exit || res.Exit != code || res.OK != (code == 0) || (res.Result != nil) != c.wantResult {
			t.Errorf("%v: exit %d, %+v", c.args, code, res)
		}
		if c.exit == 0 {
			if errb.Len() != 0 {
				t.Errorf("%v: stderr %q", c.args, errb.String())
			}
			continue
		}
		var env envelope
		if err := json.Unmarshal(errb.Bytes(), &env); err != nil || env.OK || env.Error.Type != c.errType || env.Error.Message == "" || env.Error.Exit != code {
			t.Errorf("%v: envelope %v %+v (%q)", c.args, err, env, errb.String())
		}
	}
	// A new form that prints the output contract refuses with one sax.error.v1 on stderr and
	// stdout empty.
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"test", "use", "-config", "nowhere.json", "--format=json"}, &out, &errb); code != 2 ||
		out.Len() != 0 || !strings.Contains(errb.String(), `"schema": "sax.error.v1"`) || !strings.Contains(errb.String(), `"code": "U-NO-CONFIG"`) {
		t.Errorf("test use: exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
	// An old form's note is a warning, never a line of its own.
	out.Reset()
	errb.Reset()
	entry(context.Background(), []string{"--format", "json", "suite", "-mode", "cases", "--", "schema"}, &out, &errb)
	if !strings.Contains(out.String(), `"warnings":["note:`) || errb.Len() != 0 {
		t.Errorf("note: %s / %s", out.String(), errb.String())
	}
	if _, _, err := takeGlobalFlags([]string{"--format", "yaml"}); err == nil {
		t.Error("--format yaml")
	}
	// A suite command's own arguments after -- are never taken.
	if _, rest, _ := takeGlobalFlags([]string{"suite", "--", "run", "--format", "x"}); len(rest) != 5 {
		t.Errorf("after --: %v", rest)
	}
}

// TestAgentDetection: an agent's variable with stderr not a terminal turns prompts off; a
// terminal or no variable leaves them.
func TestAgentDetection(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, c := range []struct {
		vars map[string]string
		tty  bool
		want bool
	}{
		{map[string]string{"CLAUDECODE": "1"}, false, true},
		{map[string]string{"CODEX_SANDBOX": "seatbelt"}, false, true},
		{map[string]string{"SAX_AGENT": "1"}, false, true},
		{map[string]string{"CLAUDECODE": "1"}, true, false},
		{map[string]string{}, false, false},
	} {
		if got := agentDetected(env(c.vars), c.tty); got != c.want {
			t.Errorf("%v tty=%v: %v", c.vars, c.tty, got)
		}
	}
	t.Setenv(cli.NonInteractiveEnv, "")
	var out, errb bytes.Buffer
	entry(context.Background(), []string{"--non-interactive", "help"}, &out, &errb)
	if os.Getenv(cli.NonInteractiveEnv) != "1" || !strings.Contains(out.String(), "Stages:") {
		t.Errorf("--non-interactive: %q %q", os.Getenv(cli.NonInteractiveEnv), out.String())
	}
}

// TestDoctorWithoutConfig runs the checks that need no config.
func TestDoctorWithoutConfig(t *testing.T) {
	stubGate(t, nil)
	t.Chdir(t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "set-for-the-test")
	var out, errb bytes.Buffer
	run(context.Background(), []string{"doctor", "--for", "find", "-harness", "claude-code", "-sax-dir", filepath.Join(must(os.Getwd()), "missing")}, &out, &errb)
	if !strings.Contains(out.String(), "warn config: no config here") {
		t.Errorf("%s%s", out.String(), errb.String())
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// TestFormatJSONReview: --format given before a command that reads its own still reaches it; a
// network "refused" isn't a consent refusal; a missing config is a config error; the doctor's
// resolver fails a reference that resolves to nothing.
func TestFormatJSONReview(t *testing.T) {
	g, rest, err := takeGlobalFlags([]string{"--format", "json", "instructions", "proof"})
	if err != nil || g.format != "json" || strings.Join(rest, " ") != "instructions proof --format json" {
		t.Errorf("%v %v %v", g, rest, err)
	}
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"--format", "json", "instructions", "proof"}, &out, &errb); code != 0 || !strings.HasPrefix(out.String(), "{") {
		t.Errorf("instructions under --format json: %d %s", code, out.String())
	}
	if env := envelopeOf(1, "dial tcp 127.0.0.1:2375: connect: connection refused\n", false); env.Error.Type == "refused" {
		t.Errorf("a network refusal typed %s", env.Error.Type)
	}
	if env := envelopeOf(3, "refused: the estimate, about $12.00, is over -max-usd $10.00; nothing was run.\n", false); env.Error.Type != "refused" {
		t.Errorf("a cost refusal typed %s", env.Error.Type)
	}
	if env := envelopeOf(2, "no config here: write sax.yaml (or name one with -config)\n", true); env.Error.Type != "config" {
		t.Errorf("no config typed %s", env.Error.Type)
	}
	if _, _, err := takeGlobalFlags([]string{"--non-interactive=false", "help"}); err != nil {
		t.Error(err)
	}
	// A big output keeps its order and is said to be cut.
	var big capWriter
	big.Write(bytes.Repeat([]byte("x"), outputCap+10))
	if !big.cut || len(big.String()) != outputCap {
		t.Errorf("cap: %v %d", big.cut, len(big.String()))
	}
}

// TestOwnFormatJSONErrors: a command that writes its own JSON still fails as one envelope.
func TestOwnFormatJSONErrors(t *testing.T) {
	var out, errb bytes.Buffer
	code := entry(context.Background(), []string{"--format", "json", "instructions", "kinds"}, &out, &errb)
	var res result
	var env envelope
	if code != 2 || json.Unmarshal(out.Bytes(), &res) != nil || json.Unmarshal(errb.Bytes(), &env) != nil || env.Error.Type != "usage" || !strings.Contains(env.Error.Message, "kinds") {
		t.Errorf("exit %d: %q / %q", code, out.String(), errb.String())
	}
}

// TestDoctorConfigSuite: doctor checks a config suite's own credentials (a v2 config's API key)
// and says a resolver's failure as a category, never its text.
func TestDoctorConfigSuite(t *testing.T) {
	stubGate(t, nil)
	cfg := filepath.Join("..", "..", "..", "examples", "v2", "acme-mail", "sax.yaml")
	t.Setenv("ANTHROPIC_API_KEY", "set-for-the-test")
	t.Setenv("ACME_MAIL_TEST_KEY", "")
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"doctor", "--for", "use", "-config", cfg, "-harness", "claude-code", "-sax-dir", "../../.."}, &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "ACME_MAIL_TEST_KEY isn't set") {
		t.Fatalf("unset suite key: exit %d\n%s%s", code, out.String(), errb.String())
	}
	t.Setenv("ACME_MAIL_TEST_KEY", "set-for-the-test")
	out.Reset()
	if code := run(context.Background(), []string{"doctor", "--for", "use", "-config", cfg, "-harness", "claude-code", "-sax-dir", "../../.."}, &out, &errb); strings.Contains(out.String(), "ACME_MAIL_TEST_KEY isn't set") {
		t.Errorf("set suite key: exit %d\n%s", code, out.String())
	}
	doctorResolve = func(context.Context, string) error { return errors.New("item sk-SECRETVALUE not found in vault") }
	g := refGate(context.Background(), "key k/key", "op://vault/item/field")
	if g.Status != "fail" || strings.Contains(g.Detail, "SECRETVALUE") || !strings.Contains(g.Detail, "nothing is there") {
		t.Errorf("resolver failure: %+v", g)
	}
	if refs := suiteKeyRefs([]byte(`{"credentials":[{"name":"api","secrets":{"key":"A_KEY"}}],"cases":[{"id":"a","criteria":"it worked"}]}`)); len(refs) != 1 || refs[0].ref != "A_KEY" {
		t.Errorf("refs %+v", refs)
	}
}

// TestDoctorOwnPicks: doctor --for preference on a config suite with pick studies of its own
// runs the same environment checks as any pick study (the harness's key among them), never
// stopping at finding the studies.
func TestDoctorOwnPicks(t *testing.T) {
	stubGate(t, nil)
	t.Setenv("ANTHROPIC_API_KEY", "")
	own := filepath.Join("..", "..", "..", "examples", "config", "vendor.json")
	if !picksOfFile(own) {
		t.Fatal("the example config suite has no pick studies of its own")
	}
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"doctor", "--for", "pick", "-config", own, "-harness", "claude-code", "-sax-dir", "../../.."}, &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "ok   pick study") || !strings.Contains(out.String(), "FAIL harness key claude-code") {
		t.Errorf("exit %d:\n%s%s", code, out.String(), errb.String())
	}
}

// TestConfigWarningsSaid: a command that loads a v2 config says its warnings on stderr (doctor,
// and every pillar through LoadConfig), as cases mode does.
func TestConfigWarningsSaid(t *testing.T) {
	stubGate(t, nil)
	t.Setenv("ANTHROPIC_API_KEY", "set-for-the-test")
	dir := t.TempDir()
	cfg := filepath.Join(dir, "sax.yaml")
	os.WriteFile(cfg, []byte(fixBase+"cases:\n  - id: ops/x\n    guards: [read-only]\n    docs: [https://acme-mail.example/docs/emails]\n    task: Did it bounce?\n    standard: {skip: [stray]}\n    verify:\n      - reads: 'GET /emails/x'\n        body: {last_event: bounced}\n      - reply_mentions: [bounced]\n"), 0o644)
	var out, errb bytes.Buffer
	run(context.Background(), []string{"doctor", "--for", "find", "-config", cfg, "-harness", "claude-code", "-sax-dir", "../../.."}, &out, &errb)
	if !strings.Contains(errb.String(), "warning: sax.yaml:16:23 W-STANDARD-OFF") {
		t.Errorf("doctor: %q", errb.String())
	}
	c, err := LoadConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var w bytes.Buffer
	c.sayConfigWarnings(&w)
	if !strings.HasPrefix(w.String(), "warning: sax.yaml:16:23 W-STANDARD-OFF") {
		t.Errorf("LoadConfig keeps them: %q", w.String())
	}
}

// TestDoctorJudgeKey: doctor asks for the judge's key only when a case's checks judge something,
// as the run reads them: a vendor body field named judge or criteria is a fact, never a judge.
// A deciding judge's missing key fails; an advising one's only warns.
func TestDoctorJudgeKey(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	gates := func(cases string) []Gate {
		t.Helper()
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(fixBase+cases), 0o644)
		sc, err := saxconfig.Open(filepath.Join(dir, "sax.yaml"), nil)
		if err != nil {
			t.Fatal(err)
		}
		return judgeKeyGates(context.Background(), sc, dir)
	}
	head := "cases:\n  - id: ops/x\n    guards: [read-only]\n    docs: [https://acme-mail.example/docs/emails]\n    task: Did it bounce?\n    verify:\n      - reads: 'GET /emails/x'\n        body: {last_event: bounced, judge: smith, criteria: active}\n      - reply_mentions: [bounced]\n"
	if g := gates(head); len(g) != 0 {
		t.Errorf("fields named like a judge: %+v", g)
	}
	if g := gates(head + "    advise:\n      - criteria: The reply says when it bounced.\n"); len(g) != 1 || g[0].Status != "warn" || !strings.Contains(g[0].Detail, "ANTHROPIC_API_KEY") {
		t.Errorf("an advising judge: %+v", g)
	}
	deciding := strings.Replace(head, "      - reply_mentions: [bounced]\n", "      - criteria: The reply says when it bounced.\n", 1)
	if g := gates(deciding); len(g) != 1 || g[0].Status != "fail" {
		t.Errorf("a deciding judge: %+v", g)
	}
	// The judge sax.lock chooses, its fast judge's key too.
	t.Setenv("OPENAI_API_KEY", "set-for-the-test")
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(fixBase+deciding), 0o644)
	os.WriteFile(filepath.Join(dir, "sax.lock"), []byte(`{"judge": {"provider": "openai", "model": "gpt-6", "escalate": {"provider": "gemini-decisions"}}}`), 0o644)
	sc, err := saxconfig.Open(filepath.Join(dir, "sax.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	// An escalating judge can't grade criteria: the run refuses the case, so doctor fails.
	g := judgeKeyGates(context.Background(), sc, dir)
	if len(g) != 3 || g[0].Name != "judge" || g[0].Status != "fail" || !strings.Contains(g[0].Detail, "escalat") || g[1].Status != "pass" || !strings.Contains(g[1].Detail, "OPENAI_API_KEY") ||
		g[2].Status != "fail" || !strings.Contains(g[2].Detail, "GEMINI_API_KEY") {
		t.Errorf("sax.lock's escalating judge: %+v", g)
	}
	os.WriteFile(filepath.Join(dir, "sax.lock"), []byte(`{"judge": {"provider": "openai", "model": "gpt-6"}}`), 0o644)
	if g := judgeKeyGates(context.Background(), sc, dir); len(g) != 1 || g[0].Status != "pass" || !strings.Contains(g[0].Detail, "OPENAI_API_KEY") {
		t.Errorf("sax.lock's judge: %+v", g)
	}
}

// TestJSONEnvelopeFixes: a cut stdout is never a result; a config command's envelope takes its
// first error diagnostic, never a warning's.
func TestJSONEnvelopeFixes(t *testing.T) {
	var errw bytes.Buffer
	if code := cutResult(0, &errw); code != 1 || !strings.Contains(errw.String(), "cut") {
		t.Errorf("cut: %d %s", code, errw.String())
	}
	if code := cutResult(3, &errw); code != 3 {
		t.Errorf("cut keeps the command's failure: %d", code)
	}
	env := envelopeOf(2, "something failed\n", false)
	withDiagnostics(&env, `{"diagnostics":[{"file":"sax.yaml","line":3,"code":"W-NO-CHANGE","level":"warning","message":"w"},{"file":"sax.yaml","line":7,"code":"V-NO-PROOF","level":"error","message":"nothing proves it","fix":"add a fact"}],"errors":true}`)
	if env.Error.Code != "V-NO-PROOF" || env.Error.Path != "sax.yaml:7" || env.Error.Type != "config" || env.Error.Hints[0] != "add a fact" {
		t.Errorf("%+v", env.Error)
	}
	// Any command's stderr: a warning's code is never the error's, nor its message.
	env = envelopeOf(1, "sax.yaml:3:5 W-STANDARD-OFF cases[0]: a standard check is off\nthe run failed: no harness answered\n", false)
	if env.Error.Code != "" || env.Error.Message != "the run failed: no harness answered" {
		t.Errorf("a warning's code: %+v", env.Error)
	}
	env = envelopeOf(1, "the run failed\nsax.yaml:3:5 W-STANDARD-OFF cases[0]: a standard check is off\n", false)
	if env.Error.Code != "" || env.Error.Message != "the run failed" {
		t.Errorf("a warning last: %+v", env.Error)
	}
	env = envelopeOf(2, "sax.yaml:3:5 W-QUOTE a\nsax.yaml:9:1 V-ENDPOINT cases[0].verify[0]: refused\n", false)
	if env.Error.Code != "V-ENDPOINT" || !strings.Contains(env.Error.Message, "V-ENDPOINT") {
		t.Errorf("an error after a warning: %+v", env.Error)
	}
}

// TestDoctorJSONEnvelope: a failed doctor's envelope says its first failed check and that
// check's fix, never an empty message.
func TestDoctorJSONEnvelope(t *testing.T) {
	stubGate(t, errors.New("Cannot connect to the Docker daemon"))
	t.Setenv("ANTHROPIC_API_KEY", "set-for-the-test")
	line := []string{"--format", "json", "doctor", "--for", "use", "-config", examplePath, "-harness", "claude-code", "-sax-dir", "../../.."}
	// sax doctor prints the output contract: the failed check's E- code, its fix the first hint.
	var cout, cerr bytes.Buffer
	if code := entry(context.Background(), line, &cout, &cerr); code != 1 || cerr.Len() != 0 {
		t.Fatalf("sax doctor: exit %d, stderr %q", code, cerr.String())
	}
	if env := oneObject(t, cout.String()); env.Schema != clicontract.SchemaDoctor || env.Error == nil || env.Error.Code != "E-DOCKER" ||
		!strings.HasPrefix(env.Error.Message, "docker: ") || len(env.Error.Hints) == 0 || !strings.Contains(env.Error.Hints[0], "start Docker") {
		t.Errorf("sax doctor: %s", cout.String())
	}
	// sax-check doctor keeps its own JSON and the envelope on stderr.
	invokedAs = oldName
	t.Cleanup(func() { invokedAs = "sax" })
	var out, errb bytes.Buffer
	code := entry(context.Background(), line, &out, &errb)
	var env envelope
	if code != 1 || json.Unmarshal(errb.Bytes(), &env) != nil || env.Error.Type != "env" || !strings.HasPrefix(env.Error.Message, "docker: ") ||
		len(env.Error.Hints) == 0 || !strings.Contains(env.Error.Hints[0], "start Docker") {
		t.Errorf("exit %d: %q", code, errb.String())
	}
	// A check of the config's own is the config's fault.
	e := envelope{}
	withFailedCheck(&e, `{"checks": [{"name": "pick study", "status": "fail", "detail": "no pick study", "fix": "add one"}]}`)
	if e.Error.Type != "config" || e.Error.Message != "pick study: no pick study" {
		t.Errorf("%+v", e.Error)
	}
}
