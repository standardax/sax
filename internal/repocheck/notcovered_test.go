package repocheck

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// docs/guarantees.md's "Not covered, in one place" is an index of the sections' own gaps, so the
// two can't disagree:
//   - every section (but the threat model) whose text has a gap block (from its first paragraph
//     starting "**Not covered" to its end) has one item in the summary, in section order, the
//     item starting with a link to it, and the summary links no other section;
//   - a gap block holds no promise bullet after it, and no promise bullet holds an unquoted
//     "Not covered:" (a gap belongs in its section's block);
//   - a test a gap block names is one that pins the gap (its sentence says pins or pinned): a
//     test that proves a promise belongs in a promise's bullet, so a gap since closed can't sit
//     in "Not covered" citing the test that closed it.
func TestNotCoveredSummaryMatchesSections(t *testing.T) {
	chdirRoot(t)
	b, err := os.ReadFile("docs/guarantees.md")
	if err != nil {
		t.Fatal(err)
	}
	findings := notCoveredFindings(string(b))
	for _, f := range findings {
		t.Error(f)
	}
}

// notCoveredFindings are guarantees.md's disagreements between its summary and its sections.
func notCoveredFindings(text string) []string {
	var out []string
	type section struct{ title, body string }
	var sections []section
	for _, part := range strings.Split("\n"+text, "\n## ")[1:] {
		title, body, _ := strings.Cut(part, "\n")
		sections = append(sections, section{title, body})
	}
	// The summary: the numbered list right after "**Not covered, in one place.**".
	var summary []string
	const lead = "**Not covered, in one place.**"
	if i := strings.Index(text, lead); i < 0 {
		return []string{"guarantees.md has no \"Not covered, in one place\" summary"}
	} else {
		rest := text[i:]
		rest = rest[strings.Index(rest, "\n\n")+2:]
		item := regexp.MustCompile(`^[0-9]+\. `)
		for _, line := range strings.Split(rest, "\n") {
			switch {
			case item.MatchString(line):
				summary = append(summary, item.ReplaceAllString(line, ""))
			case strings.HasPrefix(line, "   ") && len(summary) > 0:
				summary[len(summary)-1] += " " + strings.TrimSpace(line)
			default:
				goto done
			}
		}
	done:
	}
	link := regexp.MustCompile(`^\[[^\]]+\]\(#([^)]+)\):`)
	var linked []string
	for _, s := range summary {
		m := link.FindStringSubmatch(s)
		if m == nil {
			out = append(out, "a summary item doesn't start with a link to its section: "+trim(s))
			continue
		}
		linked = append(linked, m[1])
	}
	var gapped []string
	pin := regexp.MustCompile(`(?i)\bpin(?:s|ned|ning)?\b`)
	testName := regexp.MustCompile("`(Test[A-Za-z0-9_]+)`")
	for _, s := range sections {
		if strings.HasPrefix(s.title, "Threat model") {
			continue
		}
		// Promise bullets hold no gap.
		for _, line := range strings.Split(s.body, "\n") {
			if strings.Contains(line, "Not covered:") && !strings.Contains(line, `"Not covered:"`) &&
				!strings.HasPrefix(line, "**Not covered") {
				if strings.HasPrefix(strings.TrimSpace(line), "- ") || strings.HasPrefix(line, "  ") {
					out = append(out, s.title+": a promise's bullet holds a gap (\"Not covered:\"); move it to the section's Not covered")
				}
			}
		}
		i := strings.Index(s.body, "\n**Not covered")
		if strings.HasPrefix(s.body, "**Not covered") {
			i = 0
		}
		if i < 0 {
			if strings.Contains(s.body, "**Not covered") {
				// The block is there but not at a paragraph's start: the pattern above missed it.
				out = append(out, s.title+": a Not covered block that doesn't start its own paragraph")
			}
			continue
		}
		gapped = append(gapped, slug(s.title))
		block := s.body[i:]
		if regexp.MustCompile(`(?m)^- `).MatchString(block) {
			out = append(out, s.title+": a promise bullet follows its Not covered block")
		}
		for _, sentence := range regexp.MustCompile(`[.;]\s`).Split(strings.Join(strings.Fields(block), " "), -1) {
			if testName.MatchString(sentence) && !pin.MatchString(sentence) {
				out = append(out, s.title+": a Not covered sentence names a test that doesn't pin a gap (a promise's test goes in its bullet): "+trim(sentence))
			}
		}
	}
	if !slices.Equal(linked, gapped) {
		out = append(out, "the summary's items link "+strings.Join(linked, ", ")+"; the sections with a Not covered block, in order, are "+strings.Join(gapped, ", "))
	}
	return out
}

func trim(s string) string {
	if len(s) > 120 {
		return s[:120] + "…"
	}
	return s
}

// The check itself, on made-up documents.
func TestNotCoveredFindings(t *testing.T) {
	doc := func(summary, sections string) string {
		return "# G\n\n## Threat model\n\n**Not covered, in one place.** The list.\n\n" + summary + "\n\n**Release bar.**\n\n" + sections
	}
	var many, manySummary strings.Builder
	for _, n := range []string{"a", "b", "c"} {
		many.WriteString("## " + n + "\n\n- A promise (`TestP`).\n\n**Not covered:** a gap (`TestG` pins it).\n\n")
		manySummary.WriteString("1. [" + n + "](#" + n + "): a gap.\n")
	}
	good := doc(strings.TrimSuffix(manySummary.String(), "\n"), many.String())
	if f := notCoveredFindings(good); len(f) != 0 {
		t.Fatalf("a good document: %v", f)
	}
	// No gaps left anywhere is a good document too: no floor on how many sections have one.
	if f := notCoveredFindings(doc("", "## a\n\n- A promise (`TestP`).\n")); len(f) != 0 {
		t.Errorf("a document with no gap left: %v", f)
	}
	for name, bad := range map[string]string{
		"a section missing from the summary": doc(strings.TrimSuffix(manySummary.String(), "1. [c](#c): a gap.\n"), many.String()),
		"a block the pattern misses":         strings.Replace(good, "\n\n**Not covered:** a gap (`TestG` pins it).\n\n## b", " **Not covered:** a gap (`TestG` pins it).\n\n## b", 1),
		"a closed gap citing its test":       strings.Replace(good, "a gap (`TestG` pins it)", "a gap. Now closed (`TestG`)", 1),
		"a gap in a bullet":                  strings.Replace(good, "- A promise (`TestP`).", "- A promise (`TestP`). Not covered: x.", 1),
		"a bullet after the gaps":            strings.Replace(good, "pins it).\n\n## b", "pins it).\n\n- Late (`TestL`).\n\n## b", 1),
		"an item with no link":               strings.Replace(good, "1. [a](#a): a gap.", "1. a: a gap.", 1),
	} {
		if f := notCoveredFindings(bad); len(f) == 0 {
			t.Errorf("%s: no finding", name)
		}
	}
}
