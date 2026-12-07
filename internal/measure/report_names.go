package measure

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/textfmt"
)

// The checklist's row names. A row shows the suite's name for an assertion where it gave one
// (Assertion.As), and otherwise a name derived from its description by the rules below, the
// same for every run:
//
//   - a grading or command check, `grading "g" reported the check "X" ok`: X;
//   - `grading "g" passed`: g passed; `the command `c` passed`: c passed;
//   - a That or Custom label, `label is …` or `label (custom: review the code)`: the label;
//   - a judged rubric: its first sentence;
//   - any other matcher: its first clause (to the first ", "), without "a"/"an"/"the", the trailing
//     "happened" or "exists", and the guard's wording "by a guard or the spend cap"; "either A; or B"
//     shortens each alternative (once each: alternatives that shorten alike are named once) and
//     "both A; and B" reads as A; a never assertion reads "no …" with the first clause that narrows
//     it ("no request to x.com/*, response live equal to true"), or "… at most N times" for one
//     with a count ("happened more than N times").
//
// A name fits the column the table gives labels, and no two rows of a block read the same: rows
// whose derived names would add the first clause of their description that the others lack ("with"
// dropped), and rows that still read the same, a number.
//
// The full description stays in report -v, the manifest and -json.

var (
	checkDescRE = regexp.MustCompile(`^(?:grading "(?:[^"\\]|\\.)*"|the command ` + "`[^`]*`" + `) reported the check ("(?:[^"\\]|\\.)*") ok$`)
	gradePassRE = regexp.MustCompile(`^grading ("(?:[^"\\]|\\.)*") passed$`)
	cmdPassRE   = regexp.MustCompile("^the command `([^`]*)` passed$")
	moreThanRE  = regexp.MustCompile(`,? happened more than (\d+ times|twice|once)(?: within \S+)?$`)
)

// blockNames names a block's assertion rows, in order: row i's name fits widths[i] columns, and
// no two names are the same.
func blockNames(as []assertionReport, widths []int, ell string) []string {
	names := make([]string, len(as))
	for i, a := range as {
		names[i] = a.Name
		if names[i] == "" {
			names[i] = shortName(a)
			if c := neverQualifier(a); c != "" {
				names[i] = withClause(names[i], c, widths[i], ell)
			}
		}
		names[i] = clip(names[i], widths[i], ell)
	}
	// Derived names that read the same add the clause that tells them apart.
	for _, set := range collisionSets(names) {
		for _, i := range set {
			if as[i].Name != "" {
				continue
			}
			if c := distinctClause(as, i, set); c != "" {
				names[i] = withClause(shortName(as[i]), c, widths[i], ell)
			}
		}
	}
	// Then a number (again, should a numbered name meet one that already read that way).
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

// distinctClause is the first clause of as[i]'s description that none of the others in set
// has, else the first that some other lacks; "" when there's none. A clause that starts like
// another's ("body price equal to …", "body price present …") starts at the last word they share.
func distinctClause(as []assertionReport, i int, set []int) string {
	others := map[string]int{}
	var all []string
	for _, j := range set {
		if j == i {
			continue
		}
		seen := map[string]bool{}
		for _, c := range clauses(as[j].Description) {
			if !seen[c] {
				seen[c] = true
				others[c]++
				all = append(all, c)
			}
		}
	}
	pick := ""
	for _, c := range clauses(as[i].Description) {
		if others[c] == 0 {
			pick = c
			break
		}
		if pick == "" && others[c] < len(set)-1 {
			pick = c
		}
	}
	if pick == "" {
		return ""
	}
	words := strings.Fields(pick)
	shared := 0
	for _, o := range all {
		ow := strings.Fields(o)
		n := 0
		for n < len(words) && n < len(ow) && words[n] == ow[n] {
			n++
		}
		shared = max(shared, n)
	}
	if shared >= 2 && shared < len(words) {
		return strings.Join(words[shared-1:], " ")
	}
	return pick
}

// clauses splits a description at ", " and "; ", each clause without the connectives, articles,
// "with" and the trailing "happened" or "exists"; "returning 2xx" (which seldom tells two rows
// apart) is left out.
func clauses(d string) []string {
	var out []string
	for _, part := range strings.Split(d, "; ") {
		for _, c := range strings.Split(part, ", ") {
			c = strings.TrimSpace(c)
			for _, pre := range []string{"either ", "or ", "and ", "both ", "with ", "a ", "an ", "the "} {
				c = strings.TrimPrefix(c, pre)
			}
			c = strings.TrimSuffix(strings.TrimSuffix(c, " happened"), " exists")
			if c != "" && c != "happened" && c != "exists" && c != "returning 2xx" {
				out = append(out, c)
			}
		}
	}
	return out
}

// neverQualifier is the first clause that narrows a never assertion's matcher ("response live
// equal to true"), "" when there's none. Without it "no request to x.com/*" would claim more than
// the assertion checks: a require that drops a clause names something weaker, a never something
// stronger. Counted, "either", "both" and custom assertions keep their own names.
func neverQualifier(a assertionReport) string {
	d := strings.TrimSpace(a.Description)
	if a.Kind != "never" || a.Source == "judged" || moreThanRE.MatchString(d) ||
		strings.HasPrefix(d, "either ") || strings.HasPrefix(d, "both ") ||
		strings.HasSuffix(d, " (custom: review the code)") {
		return ""
	}
	if cs := clauses(d); len(cs) > 1 {
		return cs[1]
	}
	return ""
}

// withClause is base and clause c in n columns: base gives way to c, down to half of n.
func withClause(base, c string, n int, ell string) string {
	bw := min(width(base), max(n-2-width(c), n/2))
	return clip(clip(base, bw, ell)+", "+c, n, ell)
}

// shortName is an assertion's name derived from its description. A never assertion reads as what
// must not happen: "no …" for an event matcher, else "never: <name>" (a check, a custom assertion,
// a judged rubric), so a passing row never reads as the forbidden thing.
func shortName(a assertionReport) string {
	if n, ok := plainName(a); ok {
		if a.Kind == "never" {
			return "never: " + n
		}
		return n
	}
	return matcherShortName(a)
}

// plainName is the name of an assertion that isn't an event matcher (a check, grading, a command,
// a custom assertion, a judged rubric), as it would read required; ok false for a matcher.
func plainName(a assertionReport) (string, bool) {
	d := strings.TrimSpace(a.Description)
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
	if a.Source == "judged" {
		return firstSentence(d), true
	}
	return "", false
}

// matcherShortName is an event matcher's name: "no …" for a never one.
func matcherShortName(a assertionReport) string {
	d := strings.TrimSpace(a.Description)
	never := a.Kind == "never"
	if rest, ok := strings.CutPrefix(d, "either "); ok && strings.Contains(rest, "; or ") {
		var parts []string
		seen := map[string]bool{}
		for _, p := range strings.Split(rest, "; or ") {
			n := matcherName(p, false, false)
			if !seen[n] {
				seen[n] = true
				parts = append(parts, n)
			}
		}
		s := strings.Join(parts, " or ")
		if a.Kind == "never" {
			s = "no " + s
		}
		return s
	}
	return matcherName(d, never, true)
}

// matcherName shortens one matcher's description. top: the whole assertion, whose never reads
// "no …".
func matcherName(d string, never, top bool) string {
	count := ""
	if m := moreThanRE.FindStringSubmatchIndex(d); m != nil {
		count = d[m[2]:m[3]]
		d = d[:m[0]]
	}
	d = strings.TrimSuffix(strings.TrimSuffix(d, " happened"), " exists")
	d = strings.TrimSuffix(d, ",")
	// "both A; and B" reads as A; then its first clause.
	if rest, ok := strings.CutPrefix(d, "both "); ok {
		d, _, _ = strings.Cut(rest, "; and ")
	}
	s, _, _ := strings.Cut(d, ", ")
	s = strings.Replace(s, " by a guard or the spend cap", "", 1)
	for _, art := range []string{"a ", "an ", "the "} {
		if rest, ok := strings.CutPrefix(s, art); ok {
			s = rest
			break
		}
	}
	if !top || !never {
		if count != "" {
			s += " more than " + count
		}
		return s
	}
	if count != "" {
		return s + " at most " + count
	}
	return "no " + s
}

func unquote(q string) string {
	if s, err := strconv.Unquote(q); err == nil {
		return s
	}
	return strings.Trim(q, `"`)
}

// firstSentence is a rubric's first sentence, without its full stop.
func firstSentence(s string) string {
	for i := 0; i+1 < len(s); i++ {
		if s[i] == '.' && s[i+1] == ' ' && i > 0 && unicode.IsLower(lastRune(s[:i])) {
			return s[:i]
		}
	}
	return strings.TrimSuffix(s, ".")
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

// modelName is a model ID as a person reads it: "claude-sonnet-5-5" is "Sonnet 5.5",
// "gpt-6.2-sol" "GPT-6.2 Sol", "gemini-4-neon-medium" "Gemini 4 Neon Medium". An ID it can't
// read stays as it is. A provider's path ("anthropic/claude-sonnet-5-5", OpenCode's and Pi's;
// "fireworks/accounts/fireworks/models/qwen3-coder") is named by its last part, the model: the
// path is in report -v and -json.
func modelName(m string) string {
	if t := strings.TrimRight(m, "/"); strings.Contains(t, "/") {
		m = t[strings.LastIndex(t, "/")+1:]
	}
	parts := strings.Split(m, "-")
	if len(parts) < 2 {
		return m
	}
	var out []string
	switch parts[0] {
	case "claude":
		parts = parts[1:]
	case "gpt":
		parts = append([]string{"GPT-" + parts[1]}, parts[2:]...)
	}
	for _, p := range parts {
		if p == "" {
			return m
		}
		numeric := strings.Trim(p, "0123456789.") == ""
		switch {
		case numeric && len(p) == 8:
			continue // a date stamp
		case numeric && len(out) > 0 && isVersion(out[len(out)-1]):
			out[len(out)-1] += "." + p
		case numeric || strings.HasPrefix(p, "GPT-"):
			out = append(out, p)
		default:
			out = append(out, strings.ToUpper(p[:1])+p[1:])
		}
	}
	return strings.Join(out, " ")
}

func isVersion(s string) bool { return s != "" && strings.Trim(s, "0123456789.") == "" }

// NameRow is an assertion to name as the checklist names its rows: Kind ("require", "never"),
// Description, the suite's Name (Assertion.As, "" for none) and Source ("code", "judged").
type NameRow struct {
	Kind, Description, Name, Source string
}

// RowNames names a block's assertion rows as the report's checklist does (blockNames): the
// suite's name where it gave one, else one derived from the description; row i fits widths[i]
// columns, cut with an ellipsis (ASCII "..." when ascii), and no two names are the same. The
// manifest uses it so its rows read as the report's.
func RowNames(rows []NameRow, widths []int, ascii bool) []string {
	as := make([]assertionReport, len(rows))
	for i, r := range rows {
		as[i] = assertionReport{Kind: r.Kind, Description: r.Description, Name: r.Name, Source: r.Source}
	}
	return blockNames(as, widths, glyphsFor(ascii).ell)
}

// Width is s's display width in a terminal (emoji and wide characters take two columns).
func Width(s string) int { return width(s) }
