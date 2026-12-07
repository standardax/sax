// Package saxhook connects package saxtest, and the tests of packages that read a run, to package
// sax's unexported evaluation without growing sax's public API: two typed factories, which
// package sax sets in its init; nothing else should.
package saxhook

import "github.com/standardax/sax/internal/suite"

var (
	// Suite lowers s (a *sax.Suite) as sax.Main does: for cli.JudgeRun in the tests of checks and
	// sax-check, and saxtest.Findings.
	Suite func(s any) *suite.Suite
	// Case is one case, c (an sax.Case, or nil for Blocks alone), judged with suite's baselines:
	// suite is a *sax.Suite, a nil *sax.Suite for none, or nil for the one c came from.
	Case func(c, suite any) suite.CaseEngine
)

// ToolCall is a tool call for CaseEngine.Blocks.
type ToolCall struct {
	Server, Tool string
	Args         []byte
}
