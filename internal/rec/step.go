package rec

import "time"

// StepsFile is the run folder's step log: one JSON line (a Step) per request a config suite's setup
// or cleanup step sent, redacted as it's written and again when the run ends.
const StepsFile = "steps.jsonl"

// Step is one line of StepsFile: when, the phase ("setup" or "cleanup"), the step's name, its
// method and its URL as written (templates unfilled; a static value of a query key named like a
// secret shown as "[redacted]"), the response's status (0 without one), which attempt it was, how
// long it took in milliseconds, and when something failed, what in words that carry no value.
// A config's run_objects cleanup adds Object: on its delete's line, and on a line of its own (no
// request) for an object it found and didn't delete.
type Step struct {
	T       time.Time   `json:"t"`
	Phase   string      `json:"phase"`
	Name    string      `json:"name"`
	Method  string      `json:"method"`
	URL     string      `json:"url"`
	Status  int         `json:"status"`
	Attempt int         `json:"attempt"`
	Millis  int64       `json:"ms"`
	Error   string      `json:"error,omitempty"`
	Object  *StepObject `json:"object,omitempty"`
}

// StepObject is an object a run_objects cleanup found: its kind, its ID (of the kind's id_shape),
// why it counted as the run's, and, for one it didn't delete, why not.
type StepObject struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Why     string `json:"why,omitempty"`
	Skipped string `json:"skipped,omitempty"`
}
