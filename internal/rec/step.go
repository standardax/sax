package rec

import "time"

// StepsFile is the run folder's step log: one JSON line (a Step) per request a config suite's setup
// or cleanup step sent, redacted as it's written and again when the run ends.
const StepsFile = "steps.jsonl"

// Step is one line of StepsFile: when, the phase ("setup" or "cleanup"), the step's name, its
// method and its URL as written (templates unfilled; a static value of a query key named like a
// secret shown as "[redacted]"), the response's status (0 without one), which attempt it was, how
// long it took in milliseconds, and when something failed, what in words that carry no value.
type Step struct {
	T       time.Time `json:"t"`
	Phase   string    `json:"phase"`
	Name    string    `json:"name"`
	Method  string    `json:"method"`
	URL     string    `json:"url"`
	Status  int       `json:"status"`
	Attempt int       `json:"attempt"`
	Millis  int64     `json:"ms"`
	Error   string    `json:"error,omitempty"`
}
