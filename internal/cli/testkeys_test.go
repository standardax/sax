package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// liveTestKey is a made-up key a class: test config holds that looks live (secrets.LiveShaped).
const liveTestKey = "acme_live_9x8y7z6w5v4u3t2s1r0q"

// holdsKeyPart reports whether s holds any 8 characters of liveTestKey in a row.
func holdsKeyPart(s string) bool {
	for i := 0; i+8 <= len(liveTestKey); i++ {
		if strings.Contains(s, liveTestKey[i:i+8]) {
			return true
		}
	}
	return false
}

// keySuite is a suite whose cases use credentials acme (class: test, ACME_KEY), acme2 (same
// reference) and pay (Live), as cases with names say.
func keySuite(prefix string) *suite.Suite {
	acme := runner.CredentialSpec{Name: "acme", Secrets: map[string]string{"key": "ACME_KEY"}}
	if prefix != "" {
		acme.RequirePrefix = map[string]string{"key": prefix}
	}
	pay := runner.CredentialSpec{Name: "pay", Secrets: map[string]string{"key": "PAY_KEY"}}
	oauth := runner.CredentialSpec{Name: "mcp", Flow: runner.FlowMCPOAuth, Secrets: map[string]string{runner.MCPOAuthPart: "MCP_TOKEN"}}
	return &suite.Suite{Cases: []suite.CaseInfo{
		{CaseMeta: measure.CaseMeta{ID: "use/a"}, Credentials: []runner.CredentialSpec{acme}},
		{CaseMeta: measure.CaseMeta{ID: "use/b"}, Credentials: []runner.CredentialSpec{acme}},
		{CaseMeta: measure.CaseMeta{ID: "use/skip", Skip: "not yet"}, Credentials: []runner.CredentialSpec{acme}},
		{CaseMeta: measure.CaseMeta{ID: "use/live"}, Credentials: []runner.CredentialSpec{pay}, Live: []string{"pay"}},
		{CaseMeta: measure.CaseMeta{ID: "use/oauth"}, Credentials: []runner.CredentialSpec{oauth}},
	}}
}

// testKeys is a check reading vals, asking through answers (each call takes the next; none left:
// no one can answer), its questions and notes kept.
func testKeys(vals map[string]string, answers ...string) (*TestKeys, *[]string, *bytes.Buffer) {
	var asked []string
	var notes bytes.Buffer
	tk := &TestKeys{Stderr: &notes,
		Resolve: func(_ context.Context, refs []string) (map[string]string, error) {
			out := map[string]string{}
			for _, r := range refs {
				if v, ok := vals[r]; ok {
					out[r] = v
				}
			}
			return out, nil
		},
		Ask: func(q string) (string, bool) {
			asked = append(asked, q)
			if len(answers) == 0 {
				return "", false
			}
			a := answers[0]
			answers = answers[1:]
			return a, true
		}}
	return tk, &asked, &notes
}

// TestTestKeysCheck: a class: test key that looks live is asked about once per invocation, and
// without someone to answer is refused (exit 2) naming require_prefix; a matching require_prefix,
// a live credential, a skipped case, an OAuth bundle, a keyless run and a key that doesn't look
// live are never asked about; nothing said holds any part of the key.
func TestTestKeysCheck(t *testing.T) {
	ctx := context.Background()
	vals := map[string]string{"ACME_KEY": liveTestKey, "PAY_KEY": "pay_live_0123456789abcdef", "MCP_TOKEN": `{"live_x":"prod"}`}

	tk, asked, _ := testKeys(vals)
	err := tk.Check(ctx, keySuite(""), []string{"use/a"}, false)
	var ref *measure.Refused
	if !errors.As(err, &ref) || ExitCode(err) != 2 || !strings.Contains(err.Error(), "require_prefix") || !strings.Contains(err.Error(), "ACME_KEY") ||
		!strings.Contains(err.Error(), "class: test") || len(*asked) != 1 {
		t.Fatalf("no one to answer: %v (asked %d)", err, len(*asked))
	}
	if holdsKeyPart(err.Error()) || holdsKeyPart(strings.Join(*asked, "")) {
		t.Fatal("the refusal or the question holds part of the key")
	}
	if err2 := tk.Check(ctx, keySuite(""), []string{"use/b"}, false); err2 == nil || len(*asked) != 1 {
		t.Errorf("asked again: %v %d", err2, len(*asked))
	}

	for name, c := range map[string]struct {
		s    *suite.Suite
		ids  []string
		kl   bool
		vals map[string]string
	}{
		"matching require_prefix": {keySuite("acme_live_"), []string{"use/a"}, false, vals},
		"live credential":         {keySuite(""), []string{"use/live"}, false, vals},
		"skipped case":            {keySuite(""), []string{"use/skip"}, false, vals},
		"oauth bundle":            {keySuite(""), []string{"use/oauth"}, false, vals},
		"keyless":                 {keySuite(""), []string{"use/a"}, true, vals},
		"not live-shaped":         {keySuite(""), []string{"use/a"}, false, map[string]string{"ACME_KEY": "acme_test_0123456789abcdef"}},
		"unset":                   {keySuite(""), []string{"use/a"}, false, map[string]string{}},
	} {
		tk, asked, _ := testKeys(c.vals)
		if err := tk.Check(ctx, c.s, c.ids, c.kl); err != nil || len(*asked) != 0 {
			t.Errorf("%s: %v, asked %d", name, err, len(*asked))
		}
	}
	// An empty require_prefix checks nothing, so it doesn't stand for an answer.
	s := keySuite("")
	s.Cases[0].Credentials[0].RequirePrefix = map[string]string{"key": ""}
	if tk, _, _ := testKeys(vals); tk.Check(ctx, s, []string{"use/a"}, false) == nil {
		t.Error("an empty require_prefix stood for an answer")
	}

	// "test": carry on, asked once across cases and calls; the note names require_prefix, never the key.
	tk, asked, notes := testKeys(vals, "test")
	for i := 0; i < 3; i++ {
		if err := tk.Check(ctx, keySuite(""), []string{"use/a", "use/b"}, false); err != nil {
			t.Fatalf("answered test: %v", err)
		}
	}
	if len(*asked) != 1 || !strings.Contains(notes.String(), "require_prefix") || holdsKeyPart(notes.String()) || tk.Answered() != answeredMark(KeyUse{"acme", "key", "ACME_KEY"}, liveTestKey) {
		t.Errorf("answered test: asked %d, note %q, answered %q", len(*asked), notes.String(), tk.Answered())
	}
	// "live", or anything else: refused, exit 2; the answer itself is never echoed.
	for _, a := range []string{"live", "yes", "", liveTestKey} {
		tk, _, notes := testKeys(vals, a)
		err := tk.Check(ctx, keySuite(""), []string{"use/a"}, false)
		if ExitCode(err) != 2 || holdsKeyPart(err.Error()+notes.String()) {
			t.Errorf("answer %q: %v", a[:min(len(a), 4)], err)
		}
		if a == "live" && !strings.Contains(err.Error(), "class: live") {
			t.Errorf("live: %v", err)
		}
	}
	// A person's answer in a parent sax process (TestKeysAnsweredEnv) isn't asked again: its mark
	// is bound to the key's value, so a name alone, or another key's mark, answers nothing.
	for env, want := range map[string]bool{
		answeredMark(KeyUse{"acme", "key", "ACME_KEY"}, liveTestKey): true,
		"acme/key": false,
		answeredMark(KeyUse{"acme", "key", "ACME_KEY"}, "acme_live_another_key0"): false,
	} {
		t.Setenv(TestKeysAnsweredEnv, env)
		tk, asked, _ := testKeys(vals)
		if err := tk.Check(ctx, keySuite(""), []string{"use/a"}, false); (err == nil) != want || (len(*asked) == 0) != want {
			t.Errorf("env %q: %v, asked %d", env[:min(len(env), 8)], err, len(*asked))
		}
	}
}

// TestTestKeysBrokenReference: a batch that fails (one reference broken) is read again one at a
// time, so another credential's live-looking key is still asked about.
func TestTestKeysBrokenReference(t *testing.T) {
	s := &suite.Suite{Cases: []suite.CaseInfo{{CaseMeta: measure.CaseMeta{ID: "use/a"}, Credentials: []runner.CredentialSpec{
		{Name: "broken", Secrets: map[string]string{"key": "BROKEN_KEY"}},
		{Name: "acme", Secrets: map[string]string{"key": "ACME_KEY"}},
	}}}}
	tk, asked, _ := testKeys(nil)
	tk.Resolve = func(_ context.Context, refs []string) (map[string]string, error) {
		if len(refs) > 1 || refs[0] == "BROKEN_KEY" {
			return nil, errors.New("can't read BROKEN_KEY")
		}
		return map[string]string{refs[0]: liveTestKey}, nil
	}
	if err := tk.Check(context.Background(), s, []string{"use/a"}, false); ExitCode(err) != 2 || len(*asked) != 1 || !strings.Contains(err.Error(), "credential acme") {
		t.Fatalf("%v, asked %d", err, len(*asked))
	}
}

// TestTestKeysBeforeThePreflight: a run whose class: test key looks live is refused before its
// preflight sends anything, and before the runner starts.
func TestTestKeysBeforeThePreflight(t *testing.T) {
	calls, lowered := 0, 0
	s := keySuite("")
	s.Engine = fakeEngine{lowered: &lowered}
	s.Preflight = func(context.Context, suite.PreflightInput) error { calls++; return nil }
	o := RunOptions{Case: "use/a", RunDir: t.TempDir(), SuiteDir: t.TempDir(), LockerOpen: true}
	o.TestKeys, _, _ = testKeys(map[string]string{"ACME_KEY": liveTestKey})
	o.preflight = newPreflightGate(s, o.RunDir, []string{"use/a"}, o, false)
	if _, _, err := RunSuiteCase(context.Background(), s, o); ExitCode(err) != 2 || calls != 0 {
		t.Fatalf("%v, preflight %d", err, calls)
	}
}

// TestTestKeysCommandsRefuse: run (one case, a selection, repeats), validate -live and fix
// refuse a class: test key that looks live with exit 2 when no one can answer (a test's stdin
// isn't a terminal), before any run or preflight, naming require_prefix and holding no part of the
// key; a fix's folder is left free.
func TestTestKeysCommandsRefuse(t *testing.T) {
	t.Setenv("ACME_KEY", liveTestKey)
	t.Setenv(NonInteractiveEnv, "1")
	preflights := 0
	mk := func() *suite.Suite {
		s := keySuite("")
		for i := range s.Cases {
			s.Cases[i].LimitUSD = 1
			s.Cases[i].Reference = "ref"
		}
		s.Preflight = func(context.Context, suite.PreflightInput) error { preflights++; return nil }
		return s
	}
	dir := t.TempDir()
	for name, args := range map[string][]string{
		"run one":        {"run", "-case", "use/a", "-run-dir", filepath.Join(dir, "one"), "-max-usd", "5", "-yes"},
		"selection":      {"run", "-id", "use/a", "-run-dir", filepath.Join(dir, "sel"), "-max-usd", "5", "-yes"},
		"repeats":        {"run", "-case", "use/a", "-n", "2", "-run-dir", filepath.Join(dir, "rep"), "-max-usd", "5", "-yes"},
		"validate -live": {"validate", "-live", "-case", "use/a", "-run-dir", filepath.Join(dir, "live")},
	} {
		code, stdout, stderr := captured(t, func() int { return Main(args, mk()) })
		if code != 2 || !strings.Contains(stderr, "require_prefix") || holdsKeyPart(stdout+stderr) {
			t.Errorf("%s: exit %d\n%s%s", name, code, stdout, stderr)
		}
	}
	fixDir := filepath.Join(dir, "fix")
	_, err := RunFix(context.Background(), &bytes.Buffer{}, mk(), FixArgs{
		O:    RunOptions{Case: "use/a", RunDir: fixDir, SuiteDir: t.TempDir(), Harness: "claude-code"},
		N:    1,
		Cand: CandidateArgs{Pages: StringList{"https://docs.example.com/=" + t.TempDir()}},
		Cost: CostFlags{MaxUSD: 5, MaxSet: true, Yes: true},
	}, func(context.Context, *suite.Suite, RunOptions) (_ verdict.Run, _ *rec.Record, _ error) {
		t.Fatal("a fix run started")
		return
	})
	if ExitCode(err) != 2 || !strings.Contains(err.Error(), "require_prefix") {
		t.Errorf("fix: %v", err)
	}
	if _, serr := os.Stat(filepath.Join(fixDir, "record")); serr == nil {
		t.Error("fix claimed its folder")
	}
	if preflights != 0 {
		t.Errorf("%d preflights ran", preflights)
	}
}

// TestTestKeysUnreadIsReadAgain: a key that can't be read at the first check isn't remembered as
// fine: the next check (a run's) reads it again and asks.
func TestTestKeysUnreadIsReadAgain(t *testing.T) {
	vals := map[string]string{}
	tk, asked, _ := testKeys(vals)
	if err := tk.Check(context.Background(), keySuite(""), []string{"use/a"}, false); err != nil || len(*asked) != 0 {
		t.Fatalf("unread: %v, asked %d", err, len(*asked))
	}
	vals["ACME_KEY"] = liveTestKey
	if err := tk.Check(context.Background(), keySuite(""), []string{"use/a"}, false); ExitCode(err) != 2 || len(*asked) != 1 {
		t.Errorf("read the second time: %v, asked %d", err, len(*asked))
	}
}

// TestTestKeysUnreadSecretRefuses: a secret manager's reference that can't be read for the check
// (a timeout) refuses (exit 2), so a run's own later read never sends it unchecked; an unset
// variable is left to the run's own refusal.
func TestTestKeysUnreadSecretRefuses(t *testing.T) {
	s := &suite.Suite{Cases: []suite.CaseInfo{{CaseMeta: measure.CaseMeta{ID: "use/a"}, Credentials: []runner.CredentialSpec{
		{Name: "acme", Secrets: map[string]string{"key": "op://vault/acme/key"}},
	}}}}
	tk, asked, _ := testKeys(nil)
	tk.Resolve = func(context.Context, []string) (map[string]string, error) { return nil, errors.New("op: timed out") }
	err := tk.Check(context.Background(), s, []string{"use/a"}, false)
	if ExitCode(err) != 2 || !strings.Contains(err.Error(), "couldn't be read") || strings.Contains(err.Error(), "timed out") || len(*asked) != 0 {
		t.Fatalf("%v, asked %d", err, len(*asked))
	}
}

// TestTestKeysSetVariableIsRead: a variable that's set is checked even when the resolver fails.
func TestTestKeysSetVariableIsRead(t *testing.T) {
	t.Setenv("ACME_KEY", liveTestKey)
	tk, asked, _ := testKeys(nil)
	tk.Resolve = func(context.Context, []string) (map[string]string, error) { return nil, errors.New("resolver down") }
	if err := tk.Check(context.Background(), keySuite(""), []string{"use/a"}, false); ExitCode(err) != 2 || len(*asked) != 1 {
		t.Fatalf("%v, asked %d", err, len(*asked))
	}
}
