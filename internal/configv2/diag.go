package configv2

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Level is how much a diagnostic matters: an error refuses the config, a warning doesn't.
type Level string

// The levels.
const (
	Error   Level = "error"
	Warning Level = "warning"
)

// Diagnostic is one finding about a config: where, a code (V- refuses the config, W- warns),
// what's wrong and what to change. Message and Fix are sentences without their final period.
type Diagnostic struct {
	File    string    `json:"file"`
	Line    int       `json:"line"`
	Col     int       `json:"col"`
	Code    string    `json:"code"`
	Level   Level     `json:"level"`
	Path    string    `json:"path"`
	Message string    `json:"message"`
	Fix     string    `json:"fix,omitempty"`
	Related []Related `json:"related,omitempty"`
}

// Related is another place a diagnostic involves: the other file that sets a field, the default
// or standard check behind it.
type Related struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Note string `json:"note"`
}

// String is "<file>:<line>:<col> <code> <path>: <message>. <fix>.", with each related place on
// a line of its own after it.
func (d Diagnostic) String() string {
	var b strings.Builder
	if d.File != "" {
		b.WriteString(d.File)
		if d.Line > 0 {
			fmt.Fprintf(&b, ":%d:%d", d.Line, d.Col)
		}
		b.WriteByte(' ')
	}
	b.WriteString(d.Code)
	if d.Path != "" {
		b.WriteString(" " + d.Path)
	}
	b.WriteString(": " + sentence(d.Message))
	if d.Fix != "" {
		b.WriteString(" " + sentence(d.Fix))
	}
	for _, r := range d.Related {
		fmt.Fprintf(&b, "\n    %s:%d: %s", r.File, r.Line, r.Note)
	}
	return b.String()
}

// sentence ends s with a period unless it ends with punctuation already.
func sentence(s string) string {
	if s == "" || strings.ContainsAny(s[len(s)-1:], ".?!:") {
		return s
	}
	return s + "."
}

// Diagnostics are a load's findings, in the order found.
type Diagnostics []Diagnostic

// HasErrors reports whether any finding refuses the config.
func (ds Diagnostics) HasErrors() bool {
	for _, d := range ds {
		if d.Level == Error {
			return true
		}
	}
	return false
}

// Error is every finding, one a line: Diagnostics is an error when it refuses the config.
func (ds Diagnostics) Error() string {
	lines := make([]string, len(ds))
	for i, d := range ds {
		lines[i] = d.String()
	}
	return strings.Join(lines, "\n")
}

// maxDiagnostics caps one load's findings: past it, one more says how many were left out.
const maxDiagnostics = 200

// diags collects findings up to maxDiagnostics.
type diags struct {
	list    Diagnostics
	dropped int
}

func (d *diags) add(x Diagnostic) {
	if len(d.list) >= maxDiagnostics {
		if x.Level == Error {
			d.dropped++
		}
		return
	}
	x.Message, x.Fix, x.Path = cutText(x.Message), cutText(x.Fix), cutText(x.Path)
	d.list = append(d.list, x)
}

// maxDiagnosticText is the longest a finding's message, fix or path is: one quoting the config's
// own text (a long key, a list of names) is cut, at a character's start, with "…".
const maxDiagnosticText = 2 << 10

// cutText is s, cut to maxDiagnosticText bytes.
func cutText(s string) string {
	if len(s) <= maxDiagnosticText {
		return s
	}
	cut := maxDiagnosticText
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// errAt adds an error at n.
func (d *diags) errAt(n *Node, code, msg, fix string) {
	d.add(at(n, code, Error, msg, fix))
}

// warnAt adds a warning at n.
func (d *diags) warnAt(n *Node, code, msg, fix string) {
	d.add(at(n, code, Warning, msg, fix))
}

// errPos adds an error at a position, under a path.
func (d *diags) errPos(p Pos, path, code, msg, fix string) {
	d.add(Diagnostic{File: p.File, Line: p.Line, Col: p.Col, Code: code, Level: Error, Path: path, Message: msg, Fix: fix})
}

// errors counts the errors found so far, listed or not.
func (d *diags) errors() int {
	n := d.dropped
	for _, x := range d.list {
		if x.Level == Error {
			n++
		}
	}
	return n
}

// failed reports whether an error was found, listed or not.
func (d *diags) failed() bool { return d.dropped > 0 || d.list.HasErrors() }

func (d *diags) result() Diagnostics {
	out := d.list
	if d.dropped > 0 {
		out = append(out, Diagnostic{Code: "V-TOO-MANY", Level: Error,
			Message: fmt.Sprintf("%d more errors weren't listed (at most %d findings a load)", d.dropped, maxDiagnostics),
			Fix:     "fix the ones above and check again"})
	}
	return out
}

func at(n *Node, code string, lvl Level, msg, fix string) Diagnostic {
	d := Diagnostic{Code: code, Level: lvl, Message: msg, Fix: fix}
	if n != nil {
		d.File, d.Line, d.Col, d.Path = n.Pos.File, n.Pos.Line, n.Pos.Col, n.Path()
	}
	return d
}
