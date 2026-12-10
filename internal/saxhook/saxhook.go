// Package saxhook connects package saxtest, and the tests of packages that read a run, to package
// sax's unexported evaluation without growing sax's public API: two typed factories, which
// package sax sets in its init; nothing else should.
package saxhook

import (
	"net/http"
	"net/url"
	"time"

	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/suite"
)

var (
	// Suite lowers s (a *sax.Suite) as sax.Main does: for cli.JudgeRun in the tests of checks and
	// sax-check, and saxtest.Findings.
	Suite func(s any) *suite.Suite
	// Case is one case, c (an sax.Case, or nil for Blocks alone), judged in suite (a *sax.Suite:
	// its baselines, product and verdict roles); nil or a nil *sax.Suite for none.
	Case func(c, suite any) suite.CaseEngine

	// At sets where the next assertions, branches and switches of t (a *sax.T) are, in place of
	// the Go caller's file and line: a config suite's JSON location ("vendor.json#/cases/0/checks/3").
	// "" goes back to the caller's file and line.
	At func(t any, where string)
	// InScope reports whether a request with this URL is in the scope of c (a sax.Credential), as
	// its patterns match URLs: setup steps are refused off their credential's scope.
	InScope func(c any, u *url.URL) bool
	// FollowUps gives the manifest a config suite's Drive follow-ups for each case ID, in words:
	// s is a *sax.Suite. A config suite has no Go source to read them from.
	FollowUps func(s any, byCase map[string][]srcscan.FollowUp)
	// HoldsSecret reports whether v holds, or is part of, a real value the run knows (a
	// credential's part, an issued part), for s a *sax.Setup; it never returns the values.
	HoldsSecret func(s any, v string) bool
	// EmptyRecord is a record with nothing in it (a *sax.Record), for wording a config's
	// assertions as the manifest does, from what they describe.
	EmptyRecord func() any
	// StepClient is a setup step's client for credential c (a sax.Credential), for s a *sax.Setup:
	// Setup.Client's swap transport, dialing only public addresses, following no redirect, and
	// giving up after timeout.
	StepClient func(s, c any, timeout time.Duration) (*http.Client, error)
)

// ToolCall is a tool call for CaseEngine.Blocks.
type ToolCall struct {
	Server, Tool string
	Args         []byte
}
