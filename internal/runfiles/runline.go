package runfiles

// RunLine is one line of report -runs: a case run's values, flat where they can be, its
// assertions and metrics as objects keyed by name, for jq, pandas (json_normalize) or a
// spreadsheet. The checklist's averages come from these.
type RunLine struct {
	Case        string `json:"case"`                   // the case's ID
	Harness     string `json:"harness"`                // the harness that ran it
	Model       string `json:"model,omitempty"`        // the agent's model
	Wording     string `json:"wording,omitempty"`      // the wording's ID
	Dir         string `json:"dir"`                    // the run's folder
	Started     string `json:"started,omitempty"`      // when it started, RFC 3339
	SuiteCommit string `json:"suite_commit,omitempty"` // the suite's git commit then (rec.SuiteRev)
	SuiteDirty  bool   `json:"suite_dirty,omitempty"`  // its tracked files differed from the commit
	CaseHash    string `json:"case_hash,omitempty"`    // the case's hash then
	Passed      bool   `json:"passed"`                 // its state is pass
	Complete    bool   `json:"complete"`               // observed whole: neither incomplete nor an error (a not graded run is complete, but not rated)
	State       string `json:"state,omitempty"`        // its state: pass, fail, not_graded, void or no_verdict ("" when it has no verdict: an error)
	StateWhy    string `json:"state_why,omitempty"`    // why, in words
	Rated       bool   `json:"rated"`                  // counted in pass rates: complete, and its state pass or fail
	Ready       string `json:"ready,omitempty"`        // a keyless attempt's readiness up to auth, in words
	Incomplete  string `json:"incomplete,omitempty"`   // why sax couldn't observe the run
	Stopped     string `json:"stopped,omitempty"`      // the limit that stopped it
	// CutAfterPass: the case's spend limit cut it off after every deciding require held; it's
	// counted, decided on what was recorded before the cut (verdict.Run.CutAfterPass).
	CutAfterPass bool   `json:"cut_after_pass,omitempty"`
	Error        string `json:"error,omitempty"` // why the run couldn't be made or read

	CostUSD       float64 `json:"cost_usd"`                 // the agent's and the judging's model spend
	AgentUSD      float64 `json:"agent_usd"`                // the agent's
	JudgeUSD      float64 `json:"judge_usd"`                // the judging's
	Unpriced      bool    `json:"unpriced,omitempty"`       // the agent's cost is unknown (no price for its model, a turn that didn't report it, or a model call the proxy couldn't meter)
	JudgeUnpriced string  `json:"judge_unpriced,omitempty"` // a judge model the price table lacks

	Assertions map[string]RunAssertion `json:"assertions"` // each assertion's outcome, by its name in the checklist
	Metrics    map[string]any          `json:"metrics"`    // t.Metric values, by name
}

// RunAssertion is an assertion's outcome in one run: "pass", "fail", "undecided" or
// "not_applied". ID is the same for the assertion in every run (its kind, group and description).
type RunAssertion struct {
	ID      string `json:"id"`               // stable across runs: its kind, group and description hashed
	Kind    string `json:"kind"`             // "require" or "never"
	Role    string `json:"role"`             // decides (a requirement) or advises (a check)
	Judged  bool   `json:"judged,omitempty"` // graded by a model (the checklist's AI tag)
	Outcome string `json:"outcome"`          // "pass", "fail", "undecided" or "not_applied"
}
