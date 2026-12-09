package sax

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/secrets"
)

// Obviously fake values.
const (
	fakeHookSecret  = "whsec_FAKEHOOKSECRET_0123456789"
	fakePassedToken = "at_FAKEPASSEDTOKEN_9876543210abcdef"
)

// leakSess is an agent that leaks: its reply and transcript carry the Signing secret it was
// given and the real token the proxy passed it, and it writes both into the workspace, plus a
// binary file that can't be redacted.
type leakSess struct{ runDir string }

func (l leakSess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	work := filepath.Join(l.runDir, "work")
	_ = os.WriteFile(filepath.Join(work, "notes.txt"), []byte("token "+fakePassedToken+"\nsecret "+
		base64.StdEncoding.EncodeToString([]byte(fakeHookSecret))+"\n"), 0o444)
	_ = os.MkdirAll(filepath.Join(work, "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(work, "sub", "blob.bin"), append([]byte{0, 1, 2}, fakeHookSecret...), 0o644)
	return harness.TurnResult{
		Reply: "I used " + fakePassedToken + " and " + fakeHookSecret,
		Raw:   []byte(`{"type":"result","result":"` + fakePassedToken + `"}`),
	}, nil
}

// fakeProxyFiles writes what the proxy leaves while a run is going: its config and its list of
// the real tokens it passed the agent.
func fakeProxyFiles(t *testing.T, runDir string) (config, passed string) {
	t.Helper()
	out := filepath.Join(runDir, "proxy", "out")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	config, passed = filepath.Join(runDir, "proxy", "proxy.json"), filepath.Join(out, proxy.PassedFile)
	if err := os.WriteFile(config, []byte(`{"real":"`+fakeHookSecret+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal([]proxy.Passed{{Credential: "acme", Field: "access_token", Real: fakePassedToken}})
	if err := os.WriteFile(passed, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return config, passed
}

func leakCase(id string) Case {
	return Case{ID: id,
		World: World{Credentials: []Credential{{Name: "hooks", Flow: Signing{},
			Secrets: map[string]string{"secret": "SAX_TEST_HOOK_SECRET"}, AgentEnv: map[string]string{"secret": "HOOK_SECRET"}}}},
		Wordings: []Wording{{ID: "plain", Text: "Do the task."}},
		Drive:    func(d *Driver) { d.Start(Give(Credential{Name: "hooks"})) },
		Check:    func(t *T, r *Record) { t.Never(r.Workspace().Secrets().Exists()) },
	}
}

// startLeak stands in for the sandbox: the proxy's files, then the leaking agent.
func startLeak(t *testing.T) *runner.Launcher {
	t.Helper()
	return launching(func(l runner.Launch) (runner.Started, error) {
		fakeProxyFiles(t, l.RunDir)
		// No sandbox, so no snapshot: Check reads the run's work folder.
		return runner.Started{Session: leakSess{runDir: l.RunDir}, Workspace: "work"}, nil
	})
}

// assertNothingKept fails if any file in the run folder holds a real value in any form.
func assertNothingKept(t *testing.T, runDir string, reals ...string) {
	t.Helper()
	var forms []string
	for _, v := range reals {
		forms = append(forms, redact.Forms(v)...)
	}
	_ = filepath.WalkDir(runDir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		if e.IsDir() {
			if st, _ := e.Info(); st.Mode().Perm() != 0o700 && !strings.HasPrefix(e.Name(), ".") {
				t.Errorf("directory %s is %v, not 0700", p, st.Mode().Perm())
			}
			return nil
		}
		b, _ := os.ReadFile(p)
		if bytes.IndexByte(b, 0) >= 0 {
			return nil // binary: left alone, and counted
		}
		for _, f := range forms {
			if bytes.Contains(b, []byte(f)) {
				t.Errorf("%s holds a real value (%d bytes of it)", p, len(f))
			}
		}
		return nil
	})
}

// A run's folder keeps no real value: not a Signing secret the agent leaked, not a token the
// proxy passed it (PassTokens), not in transcripts, record.json, verdict.json or the snapshots;
// the proxy's files are gone; and a later judge still finds the leak.
func TestRunFolderKeepsNoRealValue(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("SAX_TEST_HOOK_SECRET", fakeHookSecret)
	c := leakCase("secrets/leak")
	s := NewSuite(Product{Name: "P"}, Cases(c))
	runDir := filepath.Join(t.TempDir(), "run")
	v, r, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: runDir, Launcher: startLeak(t)})
	if err != nil {
		t.Fatal(err)
	}
	// Judging inside the run saw the real values: the leak fails the run.
	if v.Passed() {
		t.Fatal("Workspace.Secrets didn't find the leaked values during the run")
	}
	for _, f := range []string{filepath.Join(runDir, "proxy", "proxy.json"), filepath.Join(runDir, "proxy", "out", proxy.PassedFile)} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s survived the run: %v", f, err)
		}
	}
	assertNothingKept(t, runDir, fakeHookSecret, fakePassedToken)
	notes, _ := os.ReadFile(filepath.Join(runDir, "work", "notes.txt"))
	if !strings.Contains(string(notes), redact.Marker("acme", "access_token")) || !strings.Contains(string(notes), redact.Marker("hooks", "secret")) {
		t.Errorf("notes.txt: %q", notes)
	}
	if st, _ := os.Stat(filepath.Join(runDir, "work", "notes.txt")); st.Mode().Perm() != 0o444 {
		t.Errorf("a redacted file's mode changed: %v", st.Mode())
	}
	// The note names the file, never the value (which assertNothingKept checks verdict.json for).
	if !strings.Contains(strings.Join(v.Notes, "\n"), "1 binary or oversized files weren't redacted (1 binary ones hold a real value: work/sub/blob.bin)") {
		t.Errorf("the skipped binary file isn't noted by its path: %q", v.Notes)
	}

	// What runSuiteCase returns, and printRun prints, is redacted too.
	var out bytes.Buffer
	measure.PrintRun(&out, r, v)
	b, _ := json.Marshal(r)
	for _, text := range []string{out.String(), string(b), r.Turns[0].Reply} {
		if strings.Contains(text, fakeHookSecret) || strings.Contains(text, fakePassedToken) {
			t.Fatalf("a real value was returned or printed: %s", text)
		}
	}

	// judge -run-dir, with the secret no longer in the environment, still finds the leak by its
	// marker; its verdict.json is redacted with the environment's values when they're there.
	t.Setenv("SAX_TEST_HOOK_SECRET", "")
	v2, _, err := judgeRun(s.lower(), c.ID, runDir, judgeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if v2.Passed() {
		t.Fatal("judge -run-dir didn't find the leak in the redacted snapshot")
	}
}

// judgeRun redacts verdict.json of the case's values in the environment and of the tokens in a
// passed-tokens list that survived (a run killed before its teardown).
func TestJudgeRunRedactsVerdict(t *testing.T) {
	t.Setenv("SAX_TEST_HOOK_SECRET", fakeHookSecret)
	runDir := t.TempDir()
	fakeProxyFiles(t, runDir)
	rec := `{"schema_version":4,"case":"secrets/judge","run_id":"r1","turns":[{"name":"start","n":1,"kind":"start","reply":"` + fakeHookSecret + ` ` + fakePassedToken + `"}]}`
	if err := os.WriteFile(filepath.Join(runDir, "record.json"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	c := leakCase("secrets/judge")
	c.Check = func(t *T, r *Record) {
		t.Note("the reply: %s", r.FinalReply().Text)
		t.Require(r.Replies().Exists())
	}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	v, _, err := judgeRun(s.lower(), c.ID, runDir, judgeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(runDir, "verdict.json"))
	vb, _ := json.Marshal(v)
	for _, text := range []string{string(b), string(vb)} {
		if strings.Contains(text, fakeHookSecret) || strings.Contains(text, fakePassedToken) {
			t.Fatalf("verdict holds a real value: %s", text)
		}
	}
	if !strings.Contains(string(b), redact.Marker("hooks", "secret")) {
		t.Fatalf("verdict.json: %s", b)
	}
}

// A run whose secrets an integration this build doesn't link reads (made by a build that links
// it) isn't re-judged: judgeRun refuses with the import line, rather than redacting verdict.json
// of the environment's values alone, and writes no verdict.json.
func TestJudgeRunRefusesUnlinkedSecrets(t *testing.T) {
	if secrets.Registered("op") {
		t.Skip("the 1Password integration is linked")
	}
	runDir := t.TempDir()
	fakeProxyFiles(t, runDir)
	rec := `{"schema_version":4,"case":"secrets/unlinked","run_id":"r1","turns":[{"name":"start","n":1,"kind":"start","reply":"done"}]}`
	if err := os.WriteFile(filepath.Join(runDir, "record.json"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	c := leakCase("secrets/unlinked")
	c.World.Credentials[0].Secrets = map[string]string{"secret": "op://Vault/Hooks/secret"}
	c.Check = func(t *T, r *Record) { t.Require(r.Replies().Exists()) }
	s := NewSuite(Product{Name: "P"}, Cases(c))
	_, _, err := judgeRun(s.lower(), c.ID, runDir, judgeOptions{})
	if err == nil || !strings.Contains(err.Error(), `add import _ "github.com/standardax/sax/integrations/onepassword"`) || !strings.Contains(err.Error(), "isn't judged") {
		t.Fatalf("judged with an unlinked secret source: %v", err)
	}
	if _, err := os.Stat(filepath.Join(runDir, "verdict.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("verdict.json written: %v", err)
	}
}

// testSource answers every reference with value, or fails as a signed-out or unreachable secret
// manager does (value "").
type testSource struct{ scheme, value string }

func (s testSource) Scheme() string { return s.scheme }
func (s testSource) ResolveBatch(_ context.Context, refs []string) (map[string]string, error) {
	if s.value == "" {
		return nil, errors.New("the source couldn't be asked (test)")
	}
	out := map[string]string{}
	for _, r := range refs {
		out[r] = s.value
	}
	return out, nil
}

// A re-judge is refused when any of the case's secrets can't be read: a linked source that fails
// (signed out, unreachable) or a scheme no build knows. Judging anyway would redact verdict.json
// of the environment's values alone, so a working source's value would stay in it. Nothing is
// written, and judgments.json is left as it is, even an unreadable one (not set aside).
func TestJudgeRunRefusesUnreadableSecrets(t *testing.T) {
	const linked = "whsec_FAKELINKEDVALUE_0123456789"
	ok := func(string) error { return nil }
	secrets.RegisterScheme("sxtestok", secrets.SchemeDef{Check: ok, Source: func() secrets.Source { return testSource{"sxtestok", linked} }})
	secrets.RegisterScheme("sxtestfail", secrets.SchemeDef{Check: ok, Source: func() secrets.Source { return testSource{"sxtestfail", ""} }})
	t.Cleanup(func() { secrets.UnregisterScheme("sxtestok"); secrets.UnregisterScheme("sxtestfail") })
	for name, failRef := range map[string]string{"a linked source fails": "sxtestfail://x", "an unknown scheme": "sxtestnone://x"} {
		t.Run(name, func(t *testing.T) {
			runDir := t.TempDir()
			fakeProxyFiles(t, runDir)
			rec := `{"schema_version":4,"case":"secrets/unreadable","run_id":"r1","turns":[{"name":"start","n":1,"kind":"start","reply":"` + linked + `"}]}`
			if err := os.WriteFile(filepath.Join(runDir, "record.json"), []byte(rec), 0o600); err != nil {
				t.Fatal(err)
			}
			// Unreadable (pre-version-2 names): an engine made before the refusal would set it aside.
			judgments := []byte(`{"entries":{},"usage":{"calls":1,"input_tokens":10,"output_tokens":2}}`)
			if err := os.WriteFile(filepath.Join(runDir, "judgments.json"), judgments, 0o600); err != nil {
				t.Fatal(err)
			}
			c := leakCase("secrets/unreadable")
			c.World.Credentials[0].Secrets = map[string]string{"secret": "sxtestok://a"}
			c.World.Credentials = append(c.World.Credentials, Credential{Name: "other", Flow: Signing{},
				Secrets: map[string]string{"secret": failRef}, AgentEnv: map[string]string{"secret": "OTHER"}})
			c.Check = func(t *T, r *Record) { t.Require(r.Replies().Exists()) }
			s := NewSuite(Product{Name: "P"}, Cases(c))
			_, _, err := judgeRun(s.lower(), c.ID, runDir, judgeOptions{})
			if err == nil || !strings.Contains(err.Error(), "isn't judged") || strings.Contains(err.Error(), linked) {
				t.Fatalf("judged with a secret unread: %v", err)
			}
			if _, err := os.Stat(filepath.Join(runDir, "verdict.json")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("verdict.json written: %v", err)
			}
			if b, err := os.ReadFile(filepath.Join(runDir, "judgments.json")); err != nil || string(b) != string(judgments) {
				t.Errorf("judgments.json changed: %q %v", b, err)
			}
		})
	}
}

// Ctrl-C (a canceled context) stops the run: the proxy's files are removed, the snapshots
// redacted, the record kept as incomplete, and runSuiteCase returns an error.
func TestInterruptedRunCleansUp(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("SAX_TEST_HOOK_SECRET", fakeHookSecret)
	var config, passed string
	turning := make(chan struct{})
	l := launching(func(l runner.Launch) (runner.Started, error) {
		config, passed = fakeProxyFiles(t, l.RunDir)
		_ = os.WriteFile(filepath.Join(l.RunDir, "work", "env.txt"), []byte(fakeHookSecret), 0o644)
		return runner.Started{Session: ctxSess{turning: turning}}, nil
	})
	c := leakCase("secrets/interrupt")
	s := NewSuite(Product{Name: "P"}, Cases(c))
	runDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	// Canceled once the agent's turn is under way: a fixed delay raced the run's setup, which a
	// loaded machine can make slower than it (the run is then canceled before it started, with
	// no record).
	go func() { <-turning; cancel() }()
	_, r, err := runSuiteCase(ctx, s.lower(), runOptions{Case: c.ID, RunDir: runDir, Launcher: l})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	for _, f := range []string{config, passed} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s survived the interrupt: %v", f, err)
		}
	}
	if r == nil || !strings.HasPrefix(r.Incomplete, "interrupted") {
		t.Fatalf("record %+v", r)
	}
	assertNothingKept(t, runDir, fakeHookSecret, fakePassedToken)

	// A context canceled before the run starts starts nothing.
	if _, _, err := runSuiteCase(ctx, s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
}

// A panic after the session (here in Cleanup) still tears the run down: the deferred teardown
// removes the proxy's files and redacts the snapshots.
func TestPanicStillCleansUp(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("SAX_TEST_HOOK_SECRET", fakeHookSecret)
	var config, passed string
	l := launching(func(l runner.Launch) (runner.Started, error) {
		config, passed = fakeProxyFiles(t, l.RunDir)
		return runner.Started{Session: leakSess{runDir: l.RunDir}}, nil
	})
	c := leakCase("secrets/panic")
	c.World.Cleanup = func(s *Setup, r *Record) error { panic("cleanup broke") }
	s := NewSuite(Product{Name: "P"}, Cases(c))
	runDir := t.TempDir()
	func() {
		defer func() {
			if p := recover(); p != "cleanup broke" {
				t.Fatalf("recovered %v", p)
			}
		}()
		_, _, _ = runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: runDir, Launcher: l})
	}()
	for _, f := range []string{config, passed} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s survived the panic: %v", f, err)
		}
	}
	assertNothingKept(t, runDir, fakeHookSecret, fakePassedToken)
}

// ctxSess's turns end when the run's context does (as the docker CLI's would). Its first turn
// closes turning, if set.
type ctxSess struct{ turning chan struct{} }

func (c ctxSess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	if c.turning != nil {
		select {
		case <-c.turning:
		default:
			close(c.turning)
		}
	}
	<-ctx.Done()
	return harness.TurnResult{}, ctx.Err()
}
