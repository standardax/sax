package saxconfig

import (
	"strings"
	"testing"
)

// A malformed or empty check fails the load, never loads with the check dropped ungraded.
func TestMalformedChecksRefused(t *testing.T) {
	good := `{"require": {"exists": {"requests": {"to": "@notes"}}}}`
	cond := `{"exists": {"requests": {"to": "@notes"}}}`
	for name, tc := range map[string]struct{ bad, want string }{
		"that without value":      {`{"require": {"that": "amount", "is": 5}}`, `it needs "value"`},
		"empty join":              {`{"require": {"value": {"join": []}, "is": "a"}}`, "one or more values"},
		"empty one_of":            {`{"require": {"value": {"var": "x"}, "is": {"one_of": []}}}`, "one or more values"},
		"empty format args":       {`{"require": {"value": {"format": "x", "args": []}, "is": "x"}}`, "one or more values"},
		"when without checks":     {`{"when": ` + cond + `}`, `a when needs "checks"`},
		"when with empty checks":  {`{"when": ` + cond + `, "checks": []}`, "checks are empty"},
		"group without checks":    {`{"group": "g"}`, `a group needs "checks"`},
		"empty switch":            {`{"switch": []}`, "want a list"},
		"arm without checks":      {`{"switch": [{"when": ` + cond + `}]}`, `a when arm needs "checks"`},
		"checks beside otherwise": {`{"switch": [{"when": ` + cond + `, "checks": [` + good + `]}, {"otherwise": null, "checks": [` + good + `]}]}`, "would be ignored"},
		"empty covers":            {`{"require": {"covers": [], "in": {"resp_all": "id", "of": {"requests": {}}}}}`, "one or more values"},
		"docs_results no sources": {`{"metric": "d", "value": {"docs_results": {}}}`, `needs "sources"`},
		"docs_results empty":      {`{"metric": "d", "value": {"docs_results": {"sources": []}}}`, "one or more"},
	} {
		_, err := parse(t, `[`+good+`,`+tc.bad+`]`, nil)
		if !strings.Contains(problems(err), tc.want) {
			t.Errorf("%s: got %.300v", name, err)
		}
	}
	// What stays valid: an otherwise arm of null, and a that with its value.
	for _, ok := range []string{
		`{"switch": [{"when": ` + cond + `, "checks": [` + good + `]}, {"otherwise": null}]}`,
		`{"switch": [{"when": ` + cond + `, "checks": []}, {"otherwise": [` + good + `]}]}`,
		`{"require": {"that": "id", "value": {"var": "x"}, "is": {"present": true}}}`,
	} {
		if _, err := parse(t, `[`+good+`,`+ok+`]`, nil); err != nil && !strings.Contains(err.Error(), "var") {
			t.Errorf("%s: %v", ok, err)
		}
	}
}

// The backstop: a compile that returns nothing with no problem reported reports one.
func TestCompiledToNothingReported(t *testing.T) {
	l := newLoader(&node{kind: 'o', obj: map[string]*node{}}, "x", nil)
	before := l.faulted()
	l.compiledTo(&node{path: "/cases/0/checks/1"}, true, before, "check")
	if len(l.problems) != 1 || !strings.Contains(l.problems[0].Message, "compiles to nothing") {
		t.Errorf("got %v", l.problems)
	}
	l.compiledTo(&node{path: "/x"}, true, l.faulted()-1, "check") // a problem since: none added
	l.compiledTo(nil, true, l.faulted(), "check")                 // nothing written: none added
	if len(l.problems) != 1 {
		t.Errorf("got %v", l.problems)
	}
}
