package main

// The text report (report.txt, and stdout without -json).

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode"
)

// textGlyphs are the text report's marks and separators: emoji and typographic ones, or ASCII
// (plainTerminal), as report's checklist chooses.
type textGlyphs struct {
	pass, fail, untested, dot, dash string
	plain                           bool // ASCII: marks are padded to three columns, [x]'s width
}

func glyphsFor(plain bool) textGlyphs {
	if plain {
		return textGlyphs{pass: "[x]", fail: "[ ]", untested: "-", dot: "|", dash: "-", plain: true}
	}
	return textGlyphs{pass: "✅", fail: "❌", untested: "– ", dot: "·", dash: "—"}
}

// plainTerminal is whether the environment asks for plain text: NO_COLOR set, or TERM=dumb (as
// sax's report reads it: measure.PlainTerminal).
func plainTerminal() bool { return os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" }

// mark is a status's mark in the text report, every mark the same width.
func mark(status string, g textGlyphs) string {
	m := g.dot
	switch status {
	case stPass:
		m = g.pass
	case stAgents, stOurs:
		m = g.fail
	case stUnsettled:
		m = "?"
	case stUntested:
		m = strings.TrimSpace(g.untested)
	}
	return g.pad(m)
}

// pad widens a mark to its column: two (an emoji is two wide), three in ASCII.
func (g textGlyphs) pad(m string) string {
	if m == g.pass || m == g.fail {
		return m
	}
	if g.plain {
		return fmt.Sprintf("%-3s", m)
	}
	return fmt.Sprintf("%-2s", m)
}

// writeText renders the report for a person (report.txt): writeTextPlain with its emoji.
func writeText(out io.Writer, r *Report) error { return writeTextPlain(out, r, false) }

// writeTextPlain renders the report for a person: facts first, each row with its status, counts
// per harness and evidence; ASCII marks when plain. Every text it prints is one line (oneLine): a
// run's request path or an agent's file name can't forge a row. It returns the write's error.
func writeTextPlain(out io.Writer, r *Report, plain bool) error {
	g := glyphsFor(plain)
	w := &bytes.Buffer{}
	fmt.Fprintf(w, "sax check %s %s (%s) %s %s\n", g.dash, oneLine(r.Product), r.Mode, g.dot, r.Date)
	var runs []string
	for _, rc := range r.Runs {
		s := fmt.Sprintf("%s: %s %d", oneLine(rc.Task), oneLine(harnessName(rc.Harness)), rc.Runs)
		if rc.Incomplete > 0 {
			s += fmt.Sprintf(" (+%d incomplete)", rc.Incomplete)
		}
		runs = append(runs, s)
	}
	if len(runs) == 0 {
		runs = []string{"no agent runs"}
	}
	fmt.Fprintf(w, "Runs: %s %s probe: %d requests %s spend: $%.2f (agents $%.2f, judge $%.2f) %s folder %s\n",
		strings.Join(runs, "; "), g.dot, r.Probe, g.dot, r.Spend.Agents+r.Spend.Judge, r.Spend.Agents, r.Spend.Judge, g.dot, oneLine(r.RunDir))
	for _, wn := range r.Warnings {
		fmt.Fprintf(w, "warning: %s\n", oneLine(wn))
	}
	if len(r.Gate) > 0 {
		// Passing checks are counted in one line; a failure or warning is listed with its detail.
		passed := 0
		for _, c := range r.Gate {
			if c.Status == "pass" {
				passed++
			}
		}
		fmt.Fprintf(w, "\nenv-precheck: %d of %d passed\n", passed, len(r.Gate))
		for _, c := range r.Gate {
			if c.Status == "pass" {
				continue
			}
			m := g.pad("?") // a status this text doesn't know
			switch c.Status {
			case "fail":
				m = g.fail
			case "warn":
				m = g.pad("!")
			}
			fmt.Fprintf(w, "  %s %-28s %s\n", m, oneLine(c.Name), oneLine(c.Detail))
		}
	}
	for _, s := range r.Stages {
		fmt.Fprintf(w, "\n%s %s %s\n", s.Name, g.dash, oneLine(s.Summary))
		for _, f := range s.Findings {
			line := fmt.Sprintf("  %s %-26s %s: %s", mark(f.Status, g), oneLine(f.Check), f.Status, oneLine(f.Text))
			if len(f.Counts) > 0 {
				var cs []string
				for _, c := range f.Counts {
					cs = append(cs, fmt.Sprintf("%s %d/%d", countName(c), c.K, c.N))
				}
				line += " [" + strings.Join(cs, ", ") + "]"
			}
			fmt.Fprintln(w, line)
			if len(f.Evidence) > 0 {
				fmt.Fprintf(w, "      evidence: %s\n", oneLine(strings.Join(firstN(f.Evidence, 6), ", ")))
			}
		}
	}
	if len(r.Peers) > 0 {
		fmt.Fprintln(w, "\nPeers (static probe, facts for comparison only)")
		for _, p := range r.Peers {
			if p.Skipped != "" {
				fmt.Fprintf(w, "  %s: skipped: %s\n", oneLine(p.Name), oneLine(p.Skipped))
				continue
			}
			for _, x := range p.Results {
				fmt.Fprintf(w, "  %s %s %-22s %s: %s\n", oneLine(p.Name), g.dot, oneLine(x.Check), x.Status, oneLine(x.Summary))
			}
		}
	}
	fmt.Fprintln(w, "\nStatuses: Agents hit this = 2+ runs of one harness or 2+ task-and-harness cells; Our checks found = a probe's hard blocker; Not settled = seen once or ambiguous; Fact = context, never a defect.")
	_, err := out.Write(w.Bytes())
	return err
}

// oneLine is s with every control character (a newline, a carriage return, an escape) shown
// escaped, so a text from a run stays on its row.
func oneLine(s string) string {
	if !strings.ContainsFunc(s, unicode.IsControl) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
