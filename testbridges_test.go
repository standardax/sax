package sax

import (
	"context"
	"io"

	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/manifest"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/saxlock"
)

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

// SetGoldenStandIns installs TestCLIGolden's stand-ins in its child: the launcher in place of
// Docker, the pick classifier and memory baseline in place of the model APIs, and no Docker
// sweep, image check or image version.
func SetGoldenStandIns(l *runner.Launcher, classify measure.Classifier, memory measure.MemoryCaller) {
	cli.TestHooks.Launcher, cli.TestHooks.Classify, cli.TestHooks.Memory = l, classify, memory
	cli.SweepContainers = func(context.Context) ([]string, error) { return nil, nil }
	saxlock.ImagePresent = func(context.Context, string) (bool, error) { return true, nil }
	saxlock.ImageVersion = func(_ context.Context, image, cli string) (string, error) { return cli + " 1.0.0 (golden)", nil }
}

// ManifestOptions and Manifest are saxtest's (a test of package sax can't import saxtest): the
// manifest of the cases (all when nil), as saxtest.Manifest and the manifest command print it.
type ManifestOptions = manifest.Options

func Manifest(w io.Writer, s *Suite, cases []Case, o ManifestOptions) error {
	return manifest.Render(w, buildManifest(s, cases, o), o)
}
