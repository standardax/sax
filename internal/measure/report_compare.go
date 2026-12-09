package measure

// What changed between two sets of runs of the same cases: fix's baseline and candidate arms
// ("What changed", first in fix's report and in fix.json's changes), and report -compare's two
// run folders. Each row is the passes in both and the difference, with its Newcombe-Wilson 95%
// interval (in the JSON); the direction is the difference's sign, and "settled" says the interval
// leaves out 0.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/textfmt"
)

// deltas are the rows of what changed between base and cand: Passed first, then every assertion
// that applied in either (deciding, then advising), in base's order with cand's new ones after.
func deltas(bPass, cPass rate, base, cand []assertionReport) []AssertionDelta {
	out := []AssertionDelta{delta(AssertionDelta{Kind: "passed", Description: "the run passed"}, bPass, cPass)}
	byKey := map[string]assertionReport{}
	for _, a := range cand {
		byKey[assertionKey(a)] = a
	}
	seen := map[string]bool{}
	for _, a := range base {
		k := assertionKey(a)
		seen[k] = true
		c := byKey[k]
		out = append(out, delta(rowOf(a), a.Pass, c.Pass))
	}
	for _, a := range cand {
		if !seen[assertionKey(a)] {
			out = append(out, delta(rowOf(a), rate{}, a.Pass))
		}
	}
	return out
}

// withRoles is deciding then advising, each with its role.
func withRoles(deciding, advising []assertionReport) []assertionReport {
	var out []assertionReport
	for _, a := range deciding {
		a.role = "decides"
		out = append(out, a)
	}
	for _, a := range advising {
		a.role = "advises"
		out = append(out, a)
	}
	return out
}

func rowOf(a assertionReport) AssertionDelta {
	return AssertionDelta{ID: a.ID, Kind: a.Kind, Description: a.Description, Name: a.Name, Group: a.Group, Role: a.role}
}

func delta(d AssertionDelta, b, c rate) AssertionDelta {
	d.Base, d.Cand = b, c
	d.Delta = newcombe(c.K, c.N, b.K, b.N)
	switch {
	case b.N == 0 && c.N == 0:
		d.Direction = "same"
		d.Delta = fixDiff{Lo: -1, Hi: 1}
	case b.N == 0:
		d.Direction = "new"
		d.Delta = fixDiff{Lo: -1, Hi: 1}
	case c.N == 0:
		d.Direction = "gone"
		d.Delta = fixDiff{Lo: -1, Hi: 1}
	case d.Delta.Estimate > 0:
		d.Direction = "up"
	case d.Delta.Estimate < 0:
		d.Direction = "down"
	default:
		d.Direction = "same"
	}
	d.Settled = b.N > 0 && c.N > 0 && (d.Delta.Lo > 0 || d.Delta.Hi < 0)
	return d
}

// printChanges prints the rows that changed (Passed always), and how many didn't: each row's
// passes in both, k/n → k/n. With verdicts (report -compare: independent runs) each says up or
// down when the difference's Newcombe-Wilson 95% interval leaves out 0, else no clear change;
// fix's rows give the counts only (its verdict is its paired e-value, below them).
func printChanges(w io.Writer, rows []AssertionDelta, g textfmt.Glyphs, verdicts bool) {
	same := 0
	for i, d := range rows {
		if i > 0 && d.Direction == "same" {
			same++
			continue
		}
		label := "Passed"
		if d.Kind != "passed" {
			label = shortLabel(d, g.Ellipsis)
		}
		var line string
		switch {
		case d.Base.N == 0 && d.Cand.N == 0: // only Passed, which is always printed: other such rows are "same"
			line = fmt.Sprintf("  %s: no runs %s no runs", label, g.Arrow)
		case d.Direction == "new":
			line = fmt.Sprintf("  %s: %s %s %s (candidate only)", label, g.None, g.Arrow, rateShort(d.Cand))
		case d.Direction == "gone":
			line = fmt.Sprintf("  %s: %s %s %s (base only)", label, rateShort(d.Base), g.Arrow, g.None)
		default:
			line = fmt.Sprintf("  %s: %s %s %s", label, rateShort(d.Base), g.Arrow, rateShort(d.Cand))
			if verdicts {
				// A direction is said only when the interval leaves out 0; otherwise the counts are
				// noise as far as these runs can tell.
				say := "no clear change"
				switch {
				case d.Direction == "same":
					say = "no change"
				case d.Settled:
					say = d.Direction
				}
				line += ", " + say
			}
		}
		fmt.Fprintln(w, line)
	}
	if same > 0 {
		fmt.Fprintf(w, "  %s unchanged\n", textfmt.Plural(same, "assertion"))
	}
}

// shortLabel is a row's name as the checklist shows it: the suite's (Assertion.As), else one
// derived from the description, under its t.Run groups.
func shortLabel(d AssertionDelta, ell string) string {
	s := d.Name
	if s == "" {
		s = shortName(assertionReport{Kind: d.Kind, Description: d.Description})
	}
	if len(d.Group) > 0 {
		s = strings.Join(d.Group, " / ") + ": " + s
	}
	return clip(s, 70, ell)
}

func rateShort(r rate) string {
	if r.N == 0 {
		return "no runs"
	}
	return fmt.Sprintf("%d/%d", r.K, r.N)
}

// comparison is report -compare's JSON: each case and harness both folders ran, and what ran in
// one only.
type comparison struct {
	SchemaVersion int             `json:"schema_version"` // OutputVersion
	Base          string          `json:"base"`
	Cand          string          `json:"candidate"`
	Groups        []comparedGroup `json:"groups"`
	Only          []onlyInOne     `json:"only_in_one,omitempty"`
	Note          string          `json:"note"`
}

// onlyInOne is a group and harness only one folder's runs hold.
type onlyInOne struct {
	Group   string `json:"group"`
	Harness string `json:"harness"`
	In      string `json:"in"` // "base" or "candidate"
}

type comparedGroup struct {
	Group   string           `json:"group"`
	Harness string           `json:"harness"`
	Changes []AssertionDelta `json:"changes"`
}

const compareNote = "The intervals are Newcombe-Wilson 95% intervals for the difference of independent runs; " +
	"for a candidate's effect measured on paired runs with a stopping rule, use fix."

// compareTextNote is the text's note under the rows (compareNote is the JSON's, which carries the
// intervals).
const compareTextNote = "Up or down: the difference's Newcombe-Wilson 95% interval, for independent runs, leaves out 0. " +
	"For a candidate's effect measured on paired runs with a stopping rule, use fix."

// RunCompare is report -compare: the runs in base and in cand (a folder each), grouped as report
// groups them, and what changed in each case and harness both ran.
func RunCompare(ctx context.Context, w io.Writer, s Suite, st store.Store, base, cand string, o ReportOptions) error {
	if err := s.CheckGroup(o.GroupBy); err != nil {
		return err
	}
	load := func(d string) (report, error) {
		runs, _, err := loadRunsFrom(ctx, st, []string{d}, s.Labels())
		if err != nil {
			return report{}, err
		}
		return buildReport(runs, nil, o.GroupBy), nil
	}
	b, err := load(base)
	if err != nil {
		return err
	}
	c, err := load(cand)
	if err != nil {
		return err
	}
	out := comparison{SchemaVersion: OutputVersion, Base: base, Cand: cand, Groups: []comparedGroup{}, Note: compareNote}
	inCand := map[string]groupReport{}
	for _, g := range c.Groups {
		inCand[g.Group+" "+g.Harness] = g
	}
	seen := map[string]bool{}
	for _, bg := range b.Groups {
		k := bg.Group + " " + bg.Harness
		seen[k] = true
		cg, ok := inCand[k]
		if !ok {
			out.Only = append(out.Only, onlyInOne{Group: bg.Group, Harness: bg.Harness, In: "base"})
			continue
		}
		out.Groups = append(out.Groups, comparedGroup{Group: bg.Group, Harness: bg.Harness,
			Changes: deltas(bg.Pass, cg.Pass, withRoles(bg.Deciding, bg.Advising), withRoles(cg.Deciding, cg.Advising))})
	}
	for _, cg := range c.Groups {
		if k := cg.Group + " " + cg.Harness; !seen[k] {
			out.Only = append(out.Only, onlyInOne{Group: cg.Group, Harness: cg.Harness, In: "candidate"})
		}
	}
	if o.JSON {
		bs, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(w, string(bs))
		return err
	}
	g := textfmt.For(o.ASCII)
	say(w, fmt.Sprintf("Compared: %s (base) %s %s (candidate)", base, g.Arrow, cand))
	if len(out.Groups) == 0 {
		fmt.Fprintln(w, "no case and harness ran in both")
	}
	for _, cg := range out.Groups {
		fmt.Fprintln(w)
		say(w, cg.Group+" on "+harnessName(cg.Harness))
		printChanges(w, cg.Changes, g, true)
	}
	if len(out.Only) > 0 {
		fmt.Fprintln(w)
		only := slices.Clone(out.Only) // each group and harness once (a report's groups are unique)
		slices.SortFunc(only, func(a, b onlyInOne) int {
			return strings.Compare(a.Group+" "+a.Harness, b.Group+" "+b.Harness)
		})
		for _, o := range only {
			fmt.Fprintf(w, "only in the %s: %s %s\n", o.In, o.Group, o.Harness)
		}
	}
	fmt.Fprintln(w)
	say(w, compareTextNote)
	return nil
}
