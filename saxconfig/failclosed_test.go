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

// What would drop out ungraded is refused: an include of a define whose checks are empty, an
// otherwise arm before another arm or twice, and a by-path filter naming no path ({} keeps every
// event, so its selector reads as if it filtered).
func TestFailOpenRemaindersRefused(t *testing.T) {
	good := `{"require": {"exists": {"requests": {"to": "@notes"}}}}`
	cond := `{"exists": {"requests": {"to": "@notes"}}}`
	withDef := func(def, checks string) error {
		src := strings.Replace(base, `"patterns"`, `"define": `+def+`, "patterns"`, 1)
		_, err := Parse([]byte(strings.Replace(src, "CHECKS", checks, 1)), "/suite/vendor.json", nil)
		return err
	}
	for _, c := range []struct {
		name string
		err  error
		says string
	}{
		{"empty include", withDef(`{"empty": {"checks": []}}`, `[`+good+`, {"include": "empty"}]`), `the define "empty"'s checks are empty`},
		{"otherwise first", func() error {
			_, err := parse(t, `[`+good+`, {"switch": [{"otherwise": null}, {"when": `+cond+`, "checks": [`+good+`]}]}]`, nil)
			return err
		}(), "goes last, once"},
		{"two otherwise", func() error {
			_, err := parse(t, `[`+good+`, {"switch": [{"when": `+cond+`, "checks": []}, {"otherwise": null}, {"otherwise": [`+good+`]}]}]`, nil)
			return err
		}(), "goes last, once"},
		{"empty with_resp", func() error {
			_, err := parse(t, `[`+good+`, {"require": {"exists": {"requests": {"with_resp": {}}}}}]`, nil)
			return err
		}(), "with_resp: name at least one path"},
		{"empty with_body", func() error {
			_, err := parse(t, `[`+good+`, {"require": {"exists": {"requests": {"with_body": {}}}}}]`, nil)
			return err
		}(), "with_body: name at least one path"},
	} {
		if got := problems(c.err); !strings.Contains(got, c.says) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.says)
		}
	}
	// What these refuse is still taken written right.
	for _, checks := range []string{
		`[` + good + `, {"switch": [{"when": ` + cond + `, "checks": []}, {"otherwise": [` + good + `]}]}]`,
		`[` + good + `, {"require": {"exists": {"requests": {"with_resp": {"id": {"present": true}}}}}}]`,
	} {
		if _, err := parse(t, checks, nil); err != nil {
			t.Errorf("%s: %v", checks, err)
		}
	}
	if err := withDef(`{"some": {"checks": [`+good+`]}}`, `[{"include": "some"}]`); err != nil {
		t.Errorf("a define with checks: %v", err)
	}
}
