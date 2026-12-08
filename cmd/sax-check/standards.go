package main

// Selecting the outside standards whose published-standards checks run (-standards, vendor.json's
// "standards"; docs/check/standards.md), and the report's fold of their rows.

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/textfmt"
)

// standardsFlag is -standards: a comma-separated list of standards, "all" or "none", and whether
// it was given at all (an empty value given is refused, never read as absent).
type standardsFlag struct {
	set   bool
	names []string
}

func (f *standardsFlag) String() string {
	if f == nil || !f.set {
		return ""
	}
	return strings.Join(f.names, ",")
}

// Set parses the flag's value: "all", "none", or known standards' names, each once.
func (f *standardsFlag) Set(v string) error {
	f.set = true
	switch strings.TrimSpace(v) {
	case "all":
		f.names = checkcatalog.Standards()
		return nil
	case "none":
		f.names = []string{}
		return nil
	}
	var names []string
	for _, n := range strings.Split(v, ",") {
		n = strings.TrimSpace(n)
		switch {
		case n == "all" || n == "none":
			return fmt.Errorf("%q goes alone, not with other names", n)
		case n == "":
			return errors.New("an empty name: give " + knownStandards() + ", all or none")
		}
		names = append(names, n)
	}
	if err := checkStandards(names); err != nil {
		return err
	}
	f.names = names
	return nil
}

// knownStandards are the standards' names, for messages: "agentready, ietf".
func knownStandards() string { return strings.Join(checkcatalog.Standards(), ", ") }

// checkStandards refuses an unknown or repeated standard's name.
func checkStandards(names []string) error {
	known := checkcatalog.Standards()
	for i, n := range names {
		if !slices.Contains(known, n) {
			return fmt.Errorf("unknown standard %q: give %s", n, knownStandards())
		}
		if slices.Contains(names[:i], n) {
			return fmt.Errorf("%q named twice", n)
		}
	}
	return nil
}

// selectedStandards are the standards whose checks run: -standards when given, else
// vendor.json's "standards" when present ([] for none), else all of them.
func selectedStandards(f standardsFlag, c *Config) []string {
	switch {
	case f.set:
		return f.names
	case c.Standards != nil:
		return *c.Standards
	}
	return checkcatalog.Standards()
}

// isStandard reports whether a check is a published-standards check.
func isStandard(id string) bool {
	c, ok := checkcatalog.Lookup(id)
	return ok && c.Kind == checkcatalog.Standard
}

// agentReadyCredit is the report footer's attribution when AgentReady's requirements are shown.
const agentReadyCredit = "AgentReady requirements: agentready-org/standard spec 2.0.1, CC BY 4.0 (docs/check/standards.md)"

// The fold's buckets, in its line's order.
var foldBuckets = []struct{ key, word string }{
	{probe.ObservedFound, "found"}, {probe.ObservedInvalid, "invalid"}, {probe.ObservedNotFound, "not found"}, {resNotTested, "not tested"},
	{resNotConfigured, "not configured"},
}

// writeStandards writes the published-standards checks' fold, after the stages: one line counting
// them, then only the rows whose document exists and doesn't parse; -v lists every row with its
// requirements and evidence. It reports whether an AgentReady requirement was shown (the footer
// then credits AgentReady).
func writeStandards(w io.Writer, r *Report, flat []Finding, g textfmt.Glyphs, verbose bool) (agentReady bool) {
	var rows []CheckResult
	n := map[string]int{}
	for _, c := range r.Checks {
		if !c.Standard {
			continue
		}
		rows = append(rows, c)
		key := c.Observed
		switch {
		case c.Result == resNotConfigured:
			key = resNotConfigured
		case c.Result == resNotTested || key == "":
			key = resNotTested
		}
		n[key]++
		if cc, ok := checkcatalog.Lookup(c.Check); ok {
			for _, ref := range cc.Refs {
				agentReady = agentReady || ref.Standard == checkcatalog.AgentReady
			}
		}
	}
	if len(rows) == 0 {
		return false
	}
	var parts []string
	for _, bk := range foldBuckets {
		if n[bk.key] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n[bk.key], bk.word))
		}
	}
	more := "; -v lists them"
	if verbose {
		more = ""
	}
	fmt.Fprintln(w)
	textfmt.Say(w, fmt.Sprintf("Also checked: published standards (%d): %s%s", len(rows), strings.Join(parts, ", "), more))
	for _, c := range rows {
		if !verbose && c.Observed != probe.ObservedInvalid {
			continue
		}
		mark := g.Info
		if c.Result != resInfo {
			mark = g.None
		}
		var refs []string
		if cc, ok := checkcatalog.Lookup(c.Check); ok {
			name := strings.ReplaceAll(c.Name, " ", "")
			for _, ref := range cc.Refs {
				if !strings.Contains(name, ref.ID) { // "(RFC 9727)" already names RFC9727
					refs = append(refs, ref.ID)
				}
			}
		}
		label := c.Name
		if len(refs) > 0 {
			label += " (" + strings.Join(refs, ", ") + ")"
		}
		state := strings.ReplaceAll(cmp.Or(c.Observed, c.Result, resNotTested), "_", " ")
		fmt.Fprintln(w, textfmt.Clip("  "+textfmt.Mark(mark)+" "+label+": "+state, textfmt.LineWidth, g.Ellipsis))
		if !verbose {
			detailLine(w, c.Detail, g)
			continue
		}
		verboseLines(w, c, r, flat, g, false)
	}
	return agentReady
}
