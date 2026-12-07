package sax

import "github.com/standardax/sax/internal/cli"

// The command moved to internal/cli (docs/internals/history.md, "The root package split"); these
// tests still drive it with sax's authoring types, by the names they used.
type (
	runOptions    = cli.RunOptions
	judgeOptions  = cli.JudgeOptions
	judgeChoice   = cli.JudgeChoice
	fixArgs       = cli.FixArgs
	pickOptions   = cli.PickOptions
	candidateArgs = cli.CandidateArgs
	costFlags     = cli.CostFlags
	mcpAuthDeps   = cli.McpAuthDeps
	stringList    = cli.StringList
)

var (
	runSuiteCase      = cli.RunSuiteCase
	judgeRun          = cli.JudgeRun
	accept            = cli.Accept
	resolveJudge      = cli.ResolveJudge
	pagesURLs         = cli.PagesURLs
	exitCode          = cli.ExitCode
	validateLiveV     = cli.ValidateLiveV
	runFix            = cli.RunFix
	withCandidates    = cli.WithCandidates
	runPicks          = cli.RunPicks
	mcpAuthMain       = cli.McpAuthMain
	validateHarnesses = cli.ValidateHarnesses
	outRef            = cli.OutRef
	fixShims          = cli.FixShims
	resolveInbox      = cli.ResolveInbox
	pickAgent         = cli.PickAgent
	measured          = cli.Measured
	textProviders     = cli.TextProviders
	reclassifyPicks   = cli.ReclassifyPicks
	fixSkills         = cli.FixSkills
	fixRuns           = cli.FixRuns
	caseRuns          = cli.CaseRuns
	candidateFiles    = cli.CandidateFiles
	terminals         = cli.Terminals
	sweepStale        = cli.SweepStale
	measuredIn        = cli.MeasuredIn
	lockNotes         = cli.LockNotes
	judgeSpend        = cli.JudgeSpend
	interruptible     = cli.Interruptible
	failedRequests    = cli.FailedRequests
	explicitN         = cli.ExplicitN
	credName          = cli.CredName
	checkStore        = cli.CheckStore
	caseRev           = cli.CaseRev
)
