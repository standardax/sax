package llm

import "github.com/standardax/sax/internal/runfiles"

// The run folder's judge files, defined in runfiles (a leaf the results package reads them
// through) and named here as this package always has.
type (
	// JudgmentsFile is a run folder's judgments.json.
	JudgmentsFile = runfiles.JudgmentsFile
	// CachedJudgment is a rubric's decided samples over one bundle, by one provider's model.
	CachedJudgment = runfiles.CachedJudgment
	// Usage counts the judge's calls and tokens, over every judge of the run folder.
	Usage = runfiles.Usage
	// Tokens counts a model's tokens where it reports them by kind (Codex, the Responses API).
	Tokens = runfiles.Tokens
)

// JudgmentsFileName is the judge's cache in a run folder.
const JudgmentsFileName = runfiles.JudgmentsFileName
