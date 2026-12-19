package cli

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/suite"
)

// The preflight runs once per invocation, over the cases that will run: a skipped case's
// credentials aren't read, nor a Live case's without -allow-live; it never runs for
// -estimate-only, -keyless, or a suite that has none; and every run after a block meets it.
func TestPreflightGate(t *testing.T) {
	var got [][]string
	block := error(nil)
	s := &suite.Suite{Cases: []suite.CaseInfo{
		{CaseMeta: measure.CaseMeta{ID: "use/a"}},
		{CaseMeta: measure.CaseMeta{ID: "use/skip", Skip: "not yet"}},
		{CaseMeta: measure.CaseMeta{ID: "use/live"}, Live: []string{"pay"}},
	}, Preflight: func(_ context.Context, in suite.PreflightInput) error {
		got = append(got, in.Cases)
		if in.RunDir != "runs" {
			t.Errorf("run dir %q", in.RunDir)
		}
		return block
	}}
	all := []string{"use/a", "use/skip", "use/live"}
	g := newPreflightGate(s, "runs", all, RunOptions{}, false)
	for i := 0; i < 3; i++ {
		if err := g.check(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 1 || !slices.Equal(got[0], []string{"use/a"}) {
		t.Fatalf("calls %v", got)
	}
	got = nil
	if err := newPreflightGate(s, "runs", all, RunOptions{Live: true}, false).check(context.Background()); err != nil || len(got) != 1 || !slices.Equal(got[0], []string{"use/a", "use/live"}) {
		t.Fatalf("with -allow-live: %v %v", err, got)
	}
	for name, g := range map[string]*preflightGate{
		"estimate-only": newPreflightGate(s, "runs", all, RunOptions{}, true),
		"keyless":       newPreflightGate(s, "runs", all, RunOptions{Keyless: true}, false),
		"no preflight":  newPreflightGate(&suite.Suite{Cases: s.Cases}, "runs", all, RunOptions{}, false),
		"no folder":     newPreflightGate(s, "", all, RunOptions{}, false),
	} {
		if g != nil {
			t.Errorf("%s: a gate", name)
		}
	}
	got = nil
	if err := newPreflightGate(s, "runs", []string{"use/skip"}, RunOptions{}, false).check(context.Background()); err != nil || got != nil {
		t.Errorf("only a skipped case: %v %v", err, got)
	}
	block = &suite.PreflightBlocked{Message: "the test account's key was refused on api.acme.example (401)"}
	g = newPreflightGate(s, "runs", all, RunOptions{}, false)
	for i := 0; i < 2; i++ {
		if err := g.check(context.Background()); !errors.Is(err, block) {
			t.Fatalf("run %d: %v", i, err)
		}
	}
	if ExitCode(g.blocked()) != 1 || ExitCode(errors.Join(errors.New("case use/a"), g.blocked())) != 1 {
		t.Error("a preflight block isn't exit 1")
	}
	if want := "setup failure: the test account's key was refused on api.acme.example (401); no agent ran, and nothing here is the vendor's failure"; block.Error() != want {
		t.Errorf("message %q", block.Error())
	}
}

// fakeEngine refuses or lowers every case; its other methods aren't reached.
type fakeEngine struct {
	suite.Engine
	refuse  error
	lowered *int
}

func (e fakeEngine) Refusals(suite.CaseRef, suite.RefusalInput) error      { return e.refuse }
func (e fakeEngine) WorldFindings(suite.CaseRef, string) []string          { return nil }
func (e fakeEngine) Judged(suite.CaseRef, string) (bool, bool)             { return false, false }
func (e fakeEngine) JudgeRefusal(suite.CaseRef, string, *llm.Engine) error { return nil }
func (e fakeEngine) CaseHash(suite.CaseRef, string, *srcscan.Pkg) (string, string, error) {
	return "", "", errors.New("no source")
}
func (e fakeEngine) RunSpec(_ suite.CaseRef, base runner.Spec, _ suite.RunInput) (runner.Spec, runner.Hooks, error) {
	*e.lowered++
	return base, runner.Hooks{}, nil
}

// A run meets the preflight only once it has passed every refusal of its own, and a block stops
// it before the runner starts.
func TestPreflightAfterTheRunsRefusals(t *testing.T) {
	calls, lowered := 0, 0
	block := &suite.PreflightBlocked{Message: "no credits"}
	s := &suite.Suite{Cases: []suite.CaseInfo{{CaseMeta: measure.CaseMeta{ID: "use/a"}}},
		Preflight: func(context.Context, suite.PreflightInput) error { calls++; return block }}
	o := RunOptions{Case: "use/a", RunDir: t.TempDir(), SuiteDir: t.TempDir(), LockerOpen: true}
	refused := errors.New("refused here")
	s.Engine = fakeEngine{refuse: refused, lowered: &lowered}
	o.preflight = newPreflightGate(s, o.RunDir, []string{"use/a"}, o, false)
	if _, _, err := RunSuiteCase(context.Background(), s, o); !errors.Is(err, refused) || calls != 0 {
		t.Fatalf("a refused run: %v, preflight %d", err, calls)
	}
	s.Engine = fakeEngine{lowered: &lowered}
	o.preflight = newPreflightGate(s, o.RunDir, []string{"use/a"}, o, false)
	if _, _, err := RunSuiteCase(context.Background(), s, o); !errors.Is(err, block) || calls != 1 || lowered != 1 {
		t.Fatalf("a blocked run: %v, preflight %d, lowered %d", err, calls, lowered)
	}
}
