package measure

import (
	"regexp"
	"strconv"
	"strings"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/textfmt"
)

// The checklist's row names. A row shows the suite's name for an assertion where it gave one
// (Assertion.As), and otherwise its recorded description, on one line, with sax's own wording of a
// grading or command check taken off:
//
//   - a grading or command check, `grading "g" reported the check "X" ok`: X;
//   - `grading "g" passed`: g passed; `the command `c` passed`: c passed;
//   - a Custom label, `label (custom: review the code)`: the label;
//   - a never assertion reads "never: …", so a passing row never reads as the forbidden thing.
//
// A name fits the column the table gives labels (cut with an ellipsis), and no two rows of a block
// read the same: rows that do get a number. The full description stays in report -v, the manifest
// and -json.

var (
	checkDescRE = regexp.MustCompile(`^(?:grading "(?:[^"\\]|\\.)*"|the command ` + "`[^`]*`" + `) reported the check ("(?:[^"\\]|\\.)*") ok$`)
	gradePassRE = regexp.MustCompile(`^grading ("(?:[^"\\]|\\.)*") passed$`)
	cmdPassRE   = regexp.MustCompile("^the command `([^`]*)` passed$")
)

// blockNames names a block's assertion rows, in order: row i's name fits widths[i] columns, and
// no two names are the same.
func blockNames(as []assertionReport, widths []int, ell string) []string {
	names := make([]string, len(as))
	for i, a := range as {
		names[i] = a.Name
		if names[i] == "" {
			names[i] = shortName(a)
		} else if a.Kind == "never" && statesTheEvent(names[i]) {
			// A config's not: fact is named for what mustn't happen ("the agent attempted POST /x"):
			// say so, as shortName does.
			names[i] = "never: " + names[i]
		}
		names[i] = clip(names[i], widths[i], ell)
	}
	// Names that read the same get a number (again, should a numbered name meet one that already
	// read that way).
	for round := 0; round < 4; round++ {
		sets := collisionSets(names)
		if len(sets) == 0 {
			break
		}
		for _, set := range sets {
			for k, i := range set {
				suffix := " (" + strconv.Itoa(k+1) + ")"
				names[i] = clip(names[i], max(1, widths[i]-width(suffix)), ell) + suffix
			}
		}
	}
	return names
}

// collisionSets are the indexes of names that are the same, each set in order.
func collisionSets(names []string) [][]int {
	at := map[string][]int{}
	var order []string
	for i, n := range names {
		if _, ok := at[n]; !ok {
			order = append(order, n)
		}
		at[n] = append(at[n], i)
	}
	var out [][]int
	for _, n := range order {
		if len(at[n]) > 1 {
			out = append(out, at[n])
		}
	}
	return out
}

// eventNames are how a config's facts name what happened (internal/configv2's generated names): on a never
// check, such a name is what mustn't happen.
var eventNames = []string{"the agent attempted ", "the agent added ", "the agent called ", "the agent read ",
	"the app called ", "the app answered ", "the reply says ", "the reply mentions "}

// statesTheEvent reports whether name is one of eventNames' forms.
func statesTheEvent(name string) bool {
	for _, p := range eventNames {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// shortName is an assertion's name when the suite gave none: its description on one line, a
// grading or command check's or a Custom assertion's own name (plainName) in its place, and
// "never: " before it for a never assertion.
func shortName(a assertionReport) string {
	n := strings.Join(strings.Fields(a.Description), " ")
	if p, ok := plainName(n); ok {
		n = p
	}
	if a.Kind == "never" {
		return "never: " + n
	}
	return n
}

// plainName is the name of a grading check, a grading command, a command or a Custom assertion,
// from its description d; ok false for any other.
func plainName(d string) (string, bool) {
	if m := checkDescRE.FindStringSubmatch(d); m != nil {
		return unquote(m[1]), true
	}
	if m := gradePassRE.FindStringSubmatch(d); m != nil {
		return unquote(m[1]) + " passed", true
	}
	if m := cmdPassRE.FindStringSubmatch(d); m != nil {
		return m[1] + " passed", true
	}
	if l, ok := strings.CutSuffix(d, " (custom: review the code)"); ok {
		return l, true
	}
	return "", false
}

func unquote(q string) string {
	if s, err := strconv.Unquote(q); err == nil {
		return s
	}
	return strings.Trim(q, `"`)
}

// clip shortens s to n columns, ending in ell when cut.
func clip(s string, n int, ell string) string {
	if width(s) <= n {
		return s
	}
	keep := max(1, n-width(ell))
	w := 0
	cut := 0
	for i, r := range s {
		if w+textfmt.RuneWidth(r) > keep {
			cut = i
			break
		}
		w += textfmt.RuneWidth(r)
	}
	return strings.TrimRight(s[:cut], " ,;") + ell
}

// harnessName is a harness as the checklist's columns name it.
func harnessName(h string) string { return harnessapi.Of(h).Title }

// modelName is a model ID as a person reads it (textfmt.ModelName): "claude-sonnet-5-5" is
// "Sonnet 5.5".
func modelName(m string) string { return textfmt.ModelName(m) }

// NameRow is an assertion to name as the checklist names its rows: Kind ("require", "never"),
// Description, the suite's Name (Assertion.As, "" for none) and Source ("code", "judged").
type NameRow struct {
	Kind, Description, Name, Source string
}

// RowNames names a block's assertion rows as the report's checklist does (blockNames): the
// suite's name where it gave one, else its description (shortName); row i fits widths[i]
// columns, cut with an ellipsis (ASCII "..." when ascii), and no two names are the same. The
// manifest uses it so its rows read as the report's.
func RowNames(rows []NameRow, widths []int, ascii bool) []string {
	as := make([]assertionReport, len(rows))
	for i, r := range rows {
		as[i] = assertionReport{Kind: r.Kind, Description: r.Description, Name: r.Name, Source: r.Source}
	}
	return blockNames(as, widths, textfmt.For(ascii).Ellipsis)
}

// Width is s's display width in a terminal (emoji and wide characters take two columns).
func Width(s string) int { return width(s) }
