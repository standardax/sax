package runfiles

// preflight.json, and report.json's preflight: sax-check's check of a keyed run's test account
// before any attempt (internal/preflight).

// PreflightFile is the run folder's preflight.json, which -report reads back.
const PreflightFile = "preflight.json"

// The preflight's results, overall (Preflight.Result) and per check (PreflightCheck.Result).
const (
	// PreflightPass: every check that ran passed.
	PreflightPass = "pass"
	// PreflightSetupFailure: the test account or the configuration failed a check (the key
	// refused, no credit, an expectation unmet): no attempt ran, and it's never the vendor's
	// failure.
	PreflightSetupFailure = "setup_failure"
	// PreflightInconclusive: a check got no usable answer (no answer, a 5xx or 429 after a retry,
	// a bot wall, sax or a guard refusing it): no attempt ran; an infrastructure failure, not the
	// account's.
	PreflightInconclusive = "inconclusive"
	// PreflightSkipped: no check could tell (none declared, and no default that can), so the
	// attempts went ahead unchecked.
	PreflightSkipped = "skipped"
)

// Preflight is the preflight's outcome: its result, a plain message, and each check.
type Preflight struct {
	SchemaVersion int `json:"schema_version"`
	// Result is PreflightPass, PreflightSetupFailure, PreflightInconclusive or PreflightSkipped.
	Result string `json:"result"`
	// Message says, plainly, why it didn't pass ("the test account's key was refused on
	// api.acme.example (401)"), or why it was skipped.
	Message string           `json:"message,omitempty"`
	Checks  []PreflightCheck `json:"checks,omitempty"`
	// Warnings are what the preflight saw that isn't a result: an unregistered secret-looking
	// value in a response, never the value.
	Warnings []string `json:"warnings,omitempty"`
}

// PreflightCheck is one check's request and result. URL has no query; Status is the last
// answer's (0: none).
type PreflightCheck struct {
	Name       string `json:"name"`
	Credential string `json:"credential"`
	Method     string `json:"method"`
	URL        string `json:"url"`
	Status     int    `json:"status,omitempty"`
	Result     string `json:"result"`
	Reason     string `json:"reason,omitempty"`
}
