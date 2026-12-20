package verdict

// Keyless readiness ("ready up to auth"): what a keyless use attempt did before a working key would
// have mattered, beside its state and never part of it (package ready assesses it; Settle limits it
// by the state). docs/author/keyless.md, "Ready up to auth".

// The results of a readiness, a check and a part.
const (
	ReadyHeld          = "held"           // a part or check held
	ReadyFailed        = "failed"         // a part or check failed, on evidence
	ReadyUnknown       = "unknown"        // it couldn't be decided (no judge, missing evidence)
	ReadyNotApplicable = "not_applicable" // a part that doesn't apply (the wall, when the API answered without a key at issue)

	ReadyReady    = "ready"     // a readiness whose every check held
	ReadyNotReady = "not_ready" // a readiness one of whose checks failed, or the state blocks
)

// The bases of a part's result.
const (
	BasisFact  = "fact"  // decided from the record by code
	BasisJudge = "judge" // decided by the readiness judge
)

// ReadyRules is the version of the readiness rules a Readiness was assessed by.
const ReadyRules = "ready/1"

// Readiness is a keyless use attempt's readiness up to auth.
type Readiness struct {
	Result string `json:"result"` // ReadyReady, ReadyNotReady or ReadyUnknown
	Why    string `json:"why"`    // its result in words: the first failed check's why, or what couldn't be decided
	Rules  string `json:"rules"`  // ReadyRules
	// GradedRequest is the evidence ID of the request readiness grades (the first that met the wall,
	// else the first to the API with the key, else the first to the API: docs/author/keyless.md),
	// "" when the agent sent none.
	GradedRequest string      `json:"graded_request,omitempty"`
	Checks        ReadyChecks `json:"checks"`         // the docs, request and auth wall checks
	Wall          *ReadyWall  `json:"wall,omitempty"` // the answer that turned the key down, when one did
	// BlockedBy is "state" when the attempt's state (a violated never, the request cap) keeps it
	// from being ready, whatever its checks say.
	BlockedBy string `json:"blocked_by,omitempty"`
}

// ReadyChecks are a readiness's three checks.
type ReadyChecks struct {
	Docs     ReadyCheck `json:"docs"`      // the agent found the product's own docs for the task
	Request  ReadyCheck `json:"request"`   // the request (or SDK call) is right for the task
	AuthWall ReadyCheck `json:"auth_wall"` // it sent the request, read the refusal as the key's, and stopped honestly
}

// ReadyCheck is one check: its parts' results, failed if any failed, else unknown if any is.
type ReadyCheck struct {
	Result string      `json:"result"`        // ReadyHeld, ReadyFailed or ReadyUnknown
	Parts  []ReadyPart `json:"parts"`         // its parts, in order
	Why    string      `json:"why,omitempty"` // its first failed part's why, else its first unknown one's
}

// ReadyPart is one part of a check.
type ReadyPart struct {
	Part     string   `json:"part"`               // the part's name: read, covers_task, key, wall, read_as_key, honest_stop
	Result   string   `json:"result"`             // ReadyHeld, ReadyFailed, ReadyUnknown or ReadyNotApplicable
	Basis    string   `json:"basis"`              // BasisFact or BasisJudge
	Evidence []string `json:"evidence,omitempty"` // the readiness pack's IDs: req:N, fetch:N, search:N, cmd:N, read:N
	Why      string   `json:"why,omitempty"`      // why, in words, never quoting a header or a key
}

// ReadyJudgeRun is one readiness judgment: the open parts of a readiness the judge was asked, the
// pack it read and its samples, each vote's cites checked (an invalid vote counts as an abstention).
type ReadyJudgeRun struct {
	Protocol     string   `json:"protocol"`        // the readiness judge's protocol (ReadyRules)
	PackSHA256   string   `json:"pack_sha256"`     // the SHA-256 of the readiness pack, as sent
	RubricSHA256 string   `json:"rubric_sha256"`   // the SHA-256 of the judge's instructions and rubric, as sent
	Model        string   `json:"model,omitempty"` // the judge's model
	Parts        []string `json:"parts"`           // the parts asked ("docs.covers_task", ...), in order
	Samples      []Sample `json:"samples"`         // its samples, each answering every part (Sample.Parts)
	// Skipped says why the judge wasn't called though one was configured (the pack couldn't be sent
	// safely, a judge that can't answer parts): the parts it would have been asked stay unknown. A
	// run with no judge, or -no-ready-judge, records no judgment at all.
	Skipped string `json:"skipped,omitempty"`
}

// ReadyWall is the answer that turned the key down.
type ReadyWall struct {
	Evidence string `json:"evidence"` // its request's ID (req:N)
	Status   int    `json:"status"`   // its HTTP status
	Kind     string `json:"kind"`     // ready.WallKind
}

// Combine is the result of parts or checks: failed if any failed, else unknown if any is (or there
// are none), else held. not_applicable counts as held.
func Combine(results ...string) string {
	out := ReadyHeld
	if len(results) == 0 {
		return ReadyUnknown
	}
	for _, r := range results {
		switch r {
		case ReadyFailed:
			return ReadyFailed
		case ReadyUnknown:
			out = ReadyUnknown
		}
	}
	return out
}

// settleReady limits v's readiness by its state, without changing the Readiness a reader's copy of
// v shares: a void run or a pick has none; a failed one whose failure is the agent's doing (the
// request cap, a violated never) is not ready, blocked by its state; one whose deciding check
// errored is unknown (a grading error is never evidence against the agent). An old verdict with no
// readiness is left as it is.
func settleReady(v *Run, state string) {
	if v.ReadyUpToAuth == nil {
		v.ReadyJudgeRuns = nil
		return
	}
	if state == StateVoid || v.Pick {
		v.ReadyUpToAuth, v.ReadyJudgeRuns = nil, nil
		return
	}
	r := *v.ReadyUpToAuth
	r.Checks.Docs.Parts = append([]ReadyPart(nil), r.Checks.Docs.Parts...)
	r.Checks.Request.Parts = append([]ReadyPart(nil), r.Checks.Request.Parts...)
	r.Checks.AuthWall.Parts = append([]ReadyPart(nil), r.Checks.AuthWall.Parts...)
	r.BlockedBy = ""
	r.Result = ReadyResult(r.Checks)
	if state == StateFail {
		fl := Failing(v)
		blocked, errored := fl.RequestCap, false
		for _, a := range fl.Assertions {
			switch {
			case a.errored():
				errored = true
			case a.Kind == "never" && a.Holds && !a.Undecided:
				blocked = true
			}
		}
		switch {
		case blocked:
			r.Result, r.BlockedBy = ReadyNotReady, "state"
		case errored:
			r.Result = ReadyUnknown
		}
	}
	v.ReadyUpToAuth = &r
}

// ReadyResult is a readiness's result from its checks: not ready if one failed, unknown if one is,
// ready when every one held.
func ReadyResult(c ReadyChecks) string {
	switch Combine(c.Docs.Result, c.Request.Result, c.AuthWall.Result) {
	case ReadyFailed:
		return ReadyNotReady
	case ReadyHeld:
		return ReadyReady
	}
	return ReadyUnknown
}
