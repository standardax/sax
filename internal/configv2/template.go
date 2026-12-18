package configv2

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Where a template may be used (§4.3.2's matrix).
type tctx int

const (
	inTask     tctx = iota // a task, a follow-up, the go-ahead, an exercise prompt
	inStepURL              // a setup, teardown or verify step's URL: whole path segments only
	inStepBody             // a step's body or headers
	inVerify               // a value a fact compares
	inExercise             // an exercise request's body
	inReply                // a reply_mentions item
	inEndpoint             // a fact's endpoint path segment
	inApp                  // an app_state or response value: a verify value, or a fact's value
)

func (c tctx) String() string {
	return [...]string{"a task", "a step's URL", "a step's body or headers", "a verify value", "an exercise request", "reply_mentions", "an endpoint", "an app_state or response value"}[c]
}

// tmpl is one {{...}} in a text: its namespace and name, and for run.date its days.
type tmpl struct {
	ns, name string // key/"" or cred, setup/x, run/id|date|token, facts/<id>, path
	path     string // facts: the path in the fact's event
	days     int
	src      string // as written
}

// part is literal text or a template.
type part struct {
	lit string
	t   *tmpl
}

var tmplRE = regexp.MustCompile(`\{\{([^{}]*)\}\}`)
var nameRE = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
var dateRE = regexp.MustCompile(`^date([+-][0-9]+)?$`)

// parseTemplates splits text into literals and templates. "{{{{" writes a literal "{{". A
// template outside the grammar is an error.
func parseTemplates(s string) ([]part, error) {
	var out []part
	// Literal text is gathered in a builder and written as one part before each template and at
	// the end: never re-copied once per piece.
	var pending strings.Builder
	lit := func(t string) { pending.WriteString(t) }
	flush := func() {
		if pending.Len() > 0 {
			out = append(out, part{lit: pending.String()})
			pending.Reset()
		}
	}
	for s != "" {
		i := strings.Index(s, "{{")
		if i < 0 {
			lit(s)
			break
		}
		lit(s[:i])
		s = s[i:]
		if strings.HasPrefix(s, "{{{{") {
			lit("{{")
			s = s[4:]
			continue
		}
		m := tmplRE.FindStringSubmatchIndex(s)
		if m == nil || m[0] != 0 {
			return nil, fmt.Errorf("%q opens a template it doesn't close: write {{{{ for a literal {{", trunc(s, 30))
		}
		t, err := parseTemplate(strings.TrimSpace(s[m[2]:m[3]]))
		if err != nil {
			return nil, err
		}
		t.src = s[:m[1]]
		flush()
		out = append(out, part{t: t})
		s = s[m[1]:]
	}
	flush()
	return out, nil
}

func parseTemplate(in string) (*tmpl, error) {
	ns, rest, _ := strings.Cut(in, ".")
	switch ns {
	case "key":
		if rest == "" {
			return &tmpl{ns: "key", name: "key"}, nil
		}
		return &tmpl{ns: "key", name: rest}, nil
	case "setup":
		if !nameRE.MatchString(rest) {
			return nil, fmt.Errorf("{{%s}}: a setup value's name is lower-case letters, digits and _", in)
		}
		return &tmpl{ns: "setup", name: rest}, nil
	case "run":
		switch {
		case rest == "id", rest == "token":
			return &tmpl{ns: "run", name: rest}, nil
		case dateRE.MatchString(rest):
			t := &tmpl{ns: "run", name: "date"}
			if len(rest) > 4 {
				var err error
				if t.days, err = strconv.Atoi(rest[4:]); err != nil {
					return nil, fmt.Errorf("{{%s}}: days from -3660 to 3660", in)
				}
			}
			if t.days < -3660 || t.days > 3660 {
				return nil, fmt.Errorf("{{%s}}: days from -3660 to 3660", in)
			}
			return t, nil
		}
		return nil, fmt.Errorf("{{%s}} isn't a run value: use run.id, run.date, run.date-7 or run.token", in)
	case "facts":
		id, p, ok := strings.Cut(rest, ".")
		if !ok || !nameRE.MatchString(id) || p == "" {
			return nil, fmt.Errorf("{{%s}}: write {{facts.<fact id>.<path>}}", in)
		}
		return &tmpl{ns: "facts", name: id, path: p}, nil
	}
	return nil, fmt.Errorf("{{%s}} isn't a template: use key, setup.<name>, run.id, run.date, run.token or facts.<id>.<path>", in)
}

// allowed says whether a template may be used in a context, and why not.
func (t *tmpl) allowed(c tctx) string {
	ok := false
	switch t.ns {
	case "key":
		ok = c == inTask
	case "setup":
		ok = true // a saved value fits every context
	case "run":
		switch t.name {
		case "id":
			ok = c != inReply
		case "date":
			ok = c == inTask || c == inStepBody || c == inVerify || c == inExercise || c == inApp
		case "token":
			// An endpoint's segment is a verify value too (a state read of the object the token names).
			ok = c == inVerify || c == inExercise || c == inApp || c == inEndpoint
		}
	case "facts":
		// §6.3: an app's recorded state or answer may be held to what the vendor answered.
		ok = c == inReply || c == inApp
	}
	if ok {
		return ""
	}
	why := fmt.Sprintf("%s can't be used in %s", t.src, c)
	switch {
	case t.ns == "run" && t.name == "token":
		why += ": the agent must never see the run's token, so it goes only in exercise requests and verify values"
	case t.ns == "key":
		why += ": it names the key's variable, for the task's words"
	case t.ns == "facts":
		why += ": a fact's value is read only by reply_mentions, app_state and response"
	}
	return why
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// hasTemplate reports whether text holds a template (not counting "{{{{").
func hasTemplate(s string) bool {
	return strings.Contains(strings.ReplaceAll(s, "{{{{", ""), "{{")
}
