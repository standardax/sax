package saxcmd

import "github.com/standardax/sax/internal/runfiles"

// report.json's types live in runfiles, so package results names them (results.Report); here
// they keep the names the report's builder uses.
type (
	Report           = runfiles.Report
	Stage            = runfiles.Stage
	Finding          = runfiles.Finding
	Count            = runfiles.Count
	PickFacts        = runfiles.PickFacts
	PickRatio        = runfiles.PickRatio
	Rejection        = runfiles.Rejection
	PickCount        = runfiles.PickCount
	HeadToHeadResult = runfiles.HeadToHeadResult
	RunCount         = runfiles.RunCount
	PeerSummary      = runfiles.PeerSummary
	PeerFact         = runfiles.PeerFact
	Spend            = runfiles.ReportSpend
	Gate             = runfiles.Gate
	Selection        = runfiles.HarnessSelection
	SkippedHarness   = runfiles.SkippedHarness
	CheckResult      = runfiles.CheckResult
	PassCount        = runfiles.PassCount
	HarnessInfo      = runfiles.HarnessInfo
	Unregistered     = runfiles.UnregisteredSecret
	RunOutcome       = runfiles.RunOutcome
	OutcomeJudge     = runfiles.OutcomeJudge
	Calibration      = runfiles.JudgeCalibration
)
