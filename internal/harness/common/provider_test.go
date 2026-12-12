package common

import (
	"errors"
	"fmt"
	"testing"
)

// A turn its harness failed because the model provider refused it for a rate limit, a quota or its
// own capacity is the provider's limit; any other failed turn, and any error that isn't a failed
// turn, isn't, whatever its text says.
func TestProviderLimited(t *testing.T) {
	limited := []string{
		"agent executor error: generating and executing: Error 429, Message: Resource has been exhausted (e.g. check quota)., Status: RESOURCE_EXHAUSTED",
		`success: API Error: 429 {"type":"error","error":{"type":"rate_limit_error","message":"Number of request tokens has exceeded your per-minute rate limit"}}`,
		`success: API Error: 529 {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
		"exceeded retry limit, last status: 429 Too Many Requests",
		"You exceeded your current quota, please check your plan and billing details.",
		`{"type":"usage_limit_reached","message":"The usage limit has been reached"}`,
		"insufficient_quota",
		"You've hit your usage limit. Try again later.",
		"Rate limit reached for gpt-x in organization org-x on tokens per min",
		"status 429",
		"HTTP 429: too many requests",
		`{"error": {"code": 429, "message": "slow down"}}`,
		"status_code=429",
		"HTTP/1.1 429",
		`{"type":"rate_limit_exceeded"}`,
	}
	for _, d := range limited {
		if !ProviderLimited(&TurnError{Harness: "x", Detail: d}) {
			t.Errorf("not limited: %q", d)
		}
		if !ProviderLimited(fmt.Errorf("turn start: %w", &TurnError{Harness: "x", Detail: d})) {
			t.Errorf("wrapped, not limited: %q", d)
		}
	}
	other := []string{
		"max turns",
		"error_max_turns",
		"x-cli exited 2: bad flag",
		"agy ended the turn at a print timeout sax didn't set",
		"line 429 of main.py: SyntaxError",
		"wrote 4290 bytes",
		"the separate limits of a generate limiter",
		"moderate-limit mode",
		"status canceled",
		"",
	}
	for _, d := range other {
		if ProviderLimited(&TurnError{Harness: "x", Detail: d}) {
			t.Errorf("limited: %q", d)
		}
	}
	// Not a failed turn: a command that couldn't run, a killed session.
	for _, err := range []error{nil, errors.New("Error 429: RESOURCE_EXHAUSTED"), errors.New("killed")} {
		if ProviderLimited(err) {
			t.Errorf("limited: %v", err)
		}
	}
}
