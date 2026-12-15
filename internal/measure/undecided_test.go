package measure

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// A run observed whole and saved whose verdict alone is incomplete (the vendor's API sent a secret
// of an unknown format) is undecided: the command still fails, but says so apart from a run that
// couldn't be made or observed, an error, or a spend cap's stop.
func TestUndecidedRunsAreTheirOwnFailure(t *testing.T) {
	const unknown = "the vendor's API sent a secret of an unknown format"
	const registryDown = "environment: the npm registry (https://registry.npmjs.org/-/ping) didn't answer through the proxy before the first turn: status 503; the agent wasn't started"
	const providerLimit = "turn start: agy: the turn failed: Error 429, Message: Resource has been exhausted (e.g. check quota)., Status: RESOURCE_EXHAUSTED"
	pass := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Applied: true, Holds: true, Pass: true}}}
	undecided := verdict.Run{Incomplete: unknown}
	for _, tc := range []struct {
		name string
		run  func(q RunReq) (Result, error)
		want string // "" nil, "undecided", "failed", "cap"
	}{
		{"all made", func(q RunReq) (Result, error) {
			return Result{Verdict: pass, Record: &rec.Record{Case: q.Case}}, nil
		}, ""},
		{"verdict undecided", func(q RunReq) (Result, error) {
			if q.Case == "b" {
				return Result{Verdict: undecided, Record: &rec.Record{Case: q.Case}}, nil
			}
			return Result{Verdict: pass, Record: &rec.Record{Case: q.Case}}, nil
		}, "undecided"},
		{"record incomplete", func(q RunReq) (Result, error) {
			return Result{Verdict: undecided, Record: &rec.Record{Case: q.Case, Incomplete: "the sandbox stopped"}}, nil
		}, "failed"},
		{"undecided and an error", func(q RunReq) (Result, error) {
			if q.Case == "b" {
				return Result{}, errors.New("docker is down")
			}
			return Result{Verdict: undecided, Record: &rec.Record{Case: q.Case}}, nil
		}, "failed"},
		{"undecided and unsaved", func(q RunReq) (Result, error) {
			if q.Case == "b" {
				return Result{Verdict: undecided, Record: &rec.Record{Case: q.Case}}, Failed(errors.New("saving: disk full"))
			}
			return Result{Verdict: pass, Record: &rec.Record{Case: q.Case}}, nil
		}, "failed"},
		{"undecided and unpriced", func(q RunReq) (Result, error) {
			return Result{Verdict: undecided, Record: &rec.Record{Case: q.Case, AgentUnpriced: "gpt-x"}}, nil
		}, "failed"},
		{"undecided, judge unpriced", func(q RunReq) (Result, error) {
			return Result{Verdict: undecided, Record: &rec.Record{Case: q.Case, JudgeUnpriced: "judge-x"}}, nil
		}, "failed"},
		{"undecided, model unpriced", func(q RunReq) (Result, error) {
			return Result{Verdict: undecided, Record: &rec.Record{Case: q.Case}, Unpriced: "gpt-x"}, nil
		}, "failed"},
		{"undecided, vendor spend uncounted", func(q RunReq) (Result, error) {
			return Result{Verdict: undecided, Record: &rec.Record{Case: q.Case, VendorUncounted: 1}}, nil
		}, "failed"},
		{"undecided, another run unpriced", func(q RunReq) (Result, error) {
			if q.Case == "b" {
				return Result{Verdict: pass, Record: &rec.Record{Case: q.Case}, Unpriced: "gpt-x"}, nil
			}
			return Result{Verdict: undecided, Record: &rec.Record{Case: q.Case}}, nil
		}, "failed"},
		{"undecided and a cap's stop", func(q RunReq) (Result, error) {
			if q.Case == "b" {
				return Result{Verdict: undecided, Record: &rec.Record{Case: q.Case, Stopped: "suite budget", Incomplete: "the suite's budget is spent"}}, nil
			}
			return Result{Verdict: undecided, Record: &rec.Record{Case: q.Case}}, nil
		}, "failed"},
		{"registry fault", func(q RunReq) (Result, error) {
			if q.Case == "b" {
				return Result{Record: &rec.Record{Case: q.Case, Incomplete: registryDown, IncompleteKind: rec.IncompleteRegistry}}, nil
			}
			return Result{Verdict: pass, Record: &rec.Record{Case: q.Case}}, nil
		}, "undecided"},
		{"registry faults and undecided", func(q RunReq) (Result, error) {
			if q.Case == "b" {
				return Result{Record: &rec.Record{Case: q.Case, Incomplete: registryDown, IncompleteKind: rec.IncompleteRegistry}}, nil
			}
			return Result{Verdict: undecided, Record: &rec.Record{Case: q.Case}}, nil
		}, "undecided"},
		{"registry reason without its kind", func(q RunReq) (Result, error) {
			return Result{Record: &rec.Record{Case: q.Case, Incomplete: registryDown}}, nil
		}, "failed"},
		{"registry fault, vendor spend uncounted", func(q RunReq) (Result, error) {
			return Result{Record: &rec.Record{Case: q.Case, Incomplete: registryDown, IncompleteKind: rec.IncompleteRegistry, VendorUncounted: 1}}, nil
		}, "failed"},
		{"registry fault, model unpriced", func(q RunReq) (Result, error) {
			return Result{Record: &rec.Record{Case: q.Case, Incomplete: registryDown, IncompleteKind: rec.IncompleteRegistry}, Unpriced: "gpt-x"}, nil
		}, "failed"},
		{"registry fault and an error", func(q RunReq) (Result, error) {
			return Result{Record: &rec.Record{Case: q.Case, Incomplete: registryDown, IncompleteKind: rec.IncompleteRegistry}}, Failed(errors.New("saving: disk full"))
		}, "failed"},
		{"registry kind on a run that started", func(q RunReq) (Result, error) {
			return Result{Record: &rec.Record{Case: q.Case, Incomplete: registryDown, IncompleteKind: rec.IncompleteRegistry, Turns: []rec.Turn{{Name: "start"}}}}, nil
		}, "failed"},
		{"provider limit", func(q RunReq) (Result, error) {
			if q.Case == "b" {
				return Result{Record: &rec.Record{Case: q.Case, Incomplete: providerLimit, IncompleteKind: rec.IncompleteProvider,
					Turns: []rec.Turn{{Name: "start"}}}}, nil
			}
			return Result{Verdict: pass, Record: &rec.Record{Case: q.Case}}, nil
		}, "undecided"},
		{"provider limits and undecided", func(q RunReq) (Result, error) {
			if q.Case == "b" {
				return Result{Record: &rec.Record{Case: q.Case, Incomplete: providerLimit, IncompleteKind: rec.IncompleteProvider}}, nil
			}
			return Result{Verdict: undecided, Record: &rec.Record{Case: q.Case}}, nil
		}, "undecided"},
		{"provider reason without its kind", func(q RunReq) (Result, error) {
			return Result{Record: &rec.Record{Case: q.Case, Incomplete: providerLimit}}, nil
		}, "failed"},
		{"provider limit, agent unpriced", func(q RunReq) (Result, error) {
			return Result{Record: &rec.Record{Case: q.Case, Incomplete: providerLimit, IncompleteKind: rec.IncompleteProvider, AgentUnpriced: "gemini-x"}}, nil
		}, "failed"},
		{"provider limit, model unpriced", func(q RunReq) (Result, error) {
			return Result{Record: &rec.Record{Case: q.Case, Incomplete: providerLimit, IncompleteKind: rec.IncompleteProvider}, Unpriced: "gemini-x"}, nil
		}, "failed"},
		{"provider limit, vendor spend uncounted", func(q RunReq) (Result, error) {
			return Result{Record: &rec.Record{Case: q.Case, Incomplete: providerLimit, IncompleteKind: rec.IncompleteProvider, VendorUncounted: 1}}, nil
		}, "failed"},
		{"provider limit and an error", func(q RunReq) (Result, error) {
			return Result{Record: &rec.Record{Case: q.Case, Incomplete: providerLimit, IncompleteKind: rec.IncompleteProvider}}, Failed(errors.New("saving: disk full"))
		}, "failed"},
		{"stopped by the suite's budget", func(q RunReq) (Result, error) {
			return Result{Verdict: undecided, Record: &rec.Record{Case: q.Case, Stopped: "suite budget", Incomplete: "the suite's budget is spent"}}, nil
		}, "cap"},
	} {
		for _, repeats := range []bool{true, false} {
			s := suiteOf(0, "a", "b")
			run := func(_ context.Context, q RunReq) (Result, error) { return tc.run(q) }
			var err error
			if repeats {
				err = RunRepeatsChosen(context.Background(), &bytes.Buffer{}, s, Chosen{Run: all(s)}, t.TempDir(), Plan{N: 2, Harnesses: []string{"codex"}}, "", run)
			} else {
				err = RunChosen(context.Background(), &bytes.Buffer{}, s, Chosen{Run: all(s)}, t.TempDir(), "codex", "", run)
			}
			var rf *RunFailed
			var cs *CapStopped
			got := ""
			switch {
			case err == nil:
			case Undecided(err):
				got = "undecided"
			case errors.As(err, &cs):
				got = "cap"
			case errors.As(err, &rf):
				got = "failed"
			default:
				got = err.Error()
			}
			if got != tc.want {
				t.Errorf("%s (repeats %v): %q (%v), want %q", tc.name, repeats, got, err, tc.want)
			}
		}
	}
}
