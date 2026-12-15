package cli

import (
	"context"
	"sync"

	"github.com/standardax/sax/internal/suite"
)

// preflightGate runs the suite's Preflight (sax-check suite's check of the test accounts) once per
// run or fix invocation, just before its first run starts, and gives every run its outcome: after
// a block, no run starts.
type preflightGate struct {
	s     *suite.Suite
	dir   string
	cases []string
	live  bool

	once sync.Once
	err  error
}

// newPreflightGate is the gate for an invocation that runs cases from dir, nil when nothing is
// checked: the suite has no Preflight, or the invocation runs nothing paid (-estimate-only) or
// nothing with a real key (-keyless).
func newPreflightGate(s *suite.Suite, dir string, cases []string, o RunOptions, estimateOnly bool) *preflightGate {
	if s.Preflight == nil || estimateOnly || o.Keyless || dir == "" || len(cases) == 0 {
		return nil
	}
	return &preflightGate{s: s, dir: dir, cases: cases, live: o.Live}
}

// check runs the preflight the first time it's called, over the cases that will run: not
// skipped, and with Live credentials only under -allow-live (the others are refused before any
// real key is read). Every later call returns the same outcome.
func (g *preflightGate) check(ctx context.Context) error {
	if g == nil {
		return nil
	}
	g.once.Do(func() {
		var ids []string
		for _, id := range g.cases {
			c := g.s.Case(id)
			if c == nil || c.Skip != "" || len(c.Live) > 0 && !g.live {
				continue
			}
			ids = append(ids, id)
		}
		if len(ids) > 0 {
			g.err = g.s.Preflight(ctx, suite.PreflightInput{Cases: ids, RunDir: g.dir})
		}
	})
	return g.err
}

// blocked is the gate's block, nil when it didn't block (or there's no gate).
func (g *preflightGate) blocked() error {
	if g == nil {
		return nil
	}
	return g.err
}
