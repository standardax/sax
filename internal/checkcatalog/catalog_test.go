package checkcatalog

import (
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// Every check has what a report prints and sorts by, and the catalog's order keeps each stage's
// checks together, the stages in report order.
func TestEveryCheckComplete(t *testing.T) {
	seen := map[string]bool{}
	last := -1
	for _, c := range All {
		if c.ID == "" || c.Name == "" {
			t.Errorf("%+v: no ID or name", c)
		}
		if seen[c.ID] {
			t.Errorf("%s: listed twice", c.ID)
		}
		seen[c.ID] = true
		st := slices.Index(Stages, c.Stage)
		switch {
		case st < 0:
			t.Errorf("%s: stage %q isn't one of %v", c.ID, c.Stage, Stages)
		case st < last:
			t.Errorf("%s: stage %s after a later stage's checks", c.ID, c.Stage)
		}
		last = max(last, st)
		if len(c.Sources) == 0 {
			t.Errorf("%s: no source", c.ID)
		}
		for _, s := range c.Sources {
			if !slices.Contains([]string{SourceProbe, SourceAgents, SourcePick, SourceGate}, s) {
				t.Errorf("%s: unknown source %q", c.ID, s)
			}
		}
		if c.Kind != Hard && c.Kind != Finding && c.Kind != Fact && c.Kind != Standard {
			t.Errorf("%s: kind %q", c.ID, c.Kind)
		}
		if c.Kind == Standard && (len(c.Refs) == 0 || !slices.Equal(c.Sources, []string{SourceProbe})) {
			t.Errorf("%s: a published-standards check is the probe's alone and answers a requirement (%v, %v)", c.ID, c.Sources, c.Refs)
		}
		if c.Kind == Hard && !slices.Equal(c.Sources, []string{SourceProbe}) {
			t.Errorf("%s: a hard blocker is the probe's alone, not %v's", c.ID, c.Sources)
		}
		if got, ok := Lookup(c.ID); !ok || got.Name != c.Name {
			t.Errorf("Lookup(%q) = %+v, %v", c.ID, got, ok)
		}
	}
	if len(All) != 61 {
		t.Errorf("%d checks; the report lists 61 (50, env-precheck, account-preflight, agent-runs and 8 published-standards checks): update this count with the docs", len(All))
	}
	if _, ok := Lookup("no-such-check"); ok {
		t.Error("Lookup found a check that doesn't exist")
	}
}

// Every Ref names a known standard with an ID of its form, and no check names one twice. One
// outside requirement may map to several checks (robots.txt and the network layer both answer
// AgentReady's AR-FIND-01).
func TestRefsWellFormed(t *testing.T) {
	n := 0
	for _, c := range All {
		seen := map[Ref]bool{}
		for _, r := range c.Refs {
			n++
			if !ValidRef(r) {
				t.Errorf("%s: %s %q isn't a known standard's ID", c.ID, r.Standard, r.ID)
			}
			if seen[r] {
				t.Errorf("%s: %s %s listed twice", c.ID, r.Standard, r.ID)
			}
			seen[r] = true
		}
	}
	if n == 0 {
		t.Error("no check answers an outside requirement")
	}
	for _, r := range []Ref{{Standard: "agentready", ID: "AR-READ-1"}, {Standard: "agentready", ID: "ar-read-01"}, {Standard: "other", ID: "AR-READ-01"}, {Standard: "ietf", ID: "RFC0"}, {Standard: "ietf", ID: "rfc9727"}, {}} {
		if ValidRef(r) {
			t.Errorf("%+v reads as valid", r)
		}
	}
}

// The catalog's IDs are what docs/check/checks.md's tables list (its "Not in v1" section aside),
// and each row's Answers cell names the check's refs.
func TestChecksDocMatchesCatalog(t *testing.T) {
	b, err := os.ReadFile("../../docs/check/checks.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	if i := strings.Index(doc, "\n## Not in v1"); i >= 0 {
		doc = doc[:i]
	} else {
		t.Fatal("checks.md has no \"Not in v1\" section")
	}
	row := regexp.MustCompile("(?m)^\\| `([^`]+)` \\|(.*)\\|$")
	answers := map[string]string{}
	for _, m := range row.FindAllStringSubmatch(doc, -1) {
		if _, dup := answers[m[1]]; dup {
			t.Errorf("checks.md lists %s twice", m[1])
		}
		cells := strings.Split(m[2], "|")
		answers[m[1]] = strings.TrimSpace(cells[len(cells)-1])
	}
	for _, c := range All {
		got, ok := answers[c.ID]
		if !ok {
			t.Errorf("checks.md has no row for %s", c.ID)
			continue
		}
		var want []string
		for _, r := range c.Refs {
			want = append(want, "`"+r.ID+"`")
		}
		if w := strings.Join(want, ", "); got != w && !(w == "" && got == "") {
			t.Errorf("checks.md: %s answers %q; the catalog says %q", c.ID, got, w)
		}
		delete(answers, c.ID)
	}
	var extra []string
	for id := range answers {
		extra = append(extra, id)
	}
	sort.Strings(extra)
	for _, id := range extra {
		t.Errorf("checks.md lists %s, which isn't in the catalog", id)
	}
}

// docs/check/standards.md names every outside requirement the catalog maps, with each check that
// answers it, and no mapped requirement the catalog doesn't have.
func TestStandardsDocMatchesCatalog(t *testing.T) {
	b, err := os.ReadFile("../../docs/check/standards.md")
	if err != nil {
		t.Fatal(err)
	}
	// Every standard's table of covered requirements: from its header to the next paragraph.
	var doc string
	for rest := string(b); ; {
		i := strings.Index(rest, "| ID | Level | sax checks |")
		if i < 0 {
			break
		}
		rest = rest[i:]
		j := strings.Index(rest, "\n\n")
		if j < 0 {
			j = len(rest)
		}
		doc += rest[:j] + "\n"
		rest = rest[j:]
	}
	if doc == "" {
		t.Fatal("standards.md has no table of covered requirements")
	}
	// A mapped requirement's row: | `AR-FIND-01` | MUST | `robots_purpose`, `blocking_layer` | …
	row := regexp.MustCompile("(?m)^\\| `(AR-[A-Z]+-[0-9]+|RFC[0-9]+)` \\| [A-Z]+ \\| ([^|]*) \\|")
	want := map[string][]string{}
	for _, c := range All {
		for _, r := range c.Refs {
			want[r.ID] = append(want[r.ID], "`"+c.ID+"`")
		}
	}
	got := map[string]string{}
	for _, m := range row.FindAllStringSubmatch(doc, -1) {
		got[m[1]] = strings.TrimSpace(m[2])
	}
	for id, checks := range want {
		if g, ok := got[id]; !ok {
			t.Errorf("standards.md doesn't list %s", id)
		} else if w := strings.Join(checks, ", "); g != w {
			t.Errorf("standards.md: %s is answered by %q; the catalog says %q", id, g, w)
		}
	}
	for id := range got {
		if _, ok := want[id]; !ok {
			t.Errorf("standards.md maps %s, which no check in the catalog answers", id)
		}
	}
	if !strings.Contains(string(b), "CC BY 4.0") {
		t.Error("standards.md doesn't carry AgentReady's attribution (CC BY 4.0)")
	}
}

// Every check says why it matters in one plain sentence: one line, at most 140 bytes, a period at
// the end, and none of the catalog's IDs, which a reader of the summary's brief never sees.
func TestWhyItMatters(t *testing.T) {
	for _, c := range All {
		w := c.WhyItMatters
		switch {
		case w == "":
			t.Errorf("%s: no WhyItMatters", c.ID)
		case strings.ContainsAny(w, "\n\r\t`"):
			t.Errorf("%s: WhyItMatters isn't one plain line: %q", c.ID, w)
		case len(w) > 140:
			t.Errorf("%s: WhyItMatters is %d bytes, over 140", c.ID, len(w))
		case !strings.HasSuffix(w, "."):
			t.Errorf("%s: WhyItMatters doesn't end in a period: %q", c.ID, w)
		}
		for _, o := range All {
			if strings.ContainsAny(o.ID, "-_") && strings.Contains(w, o.ID) {
				t.Errorf("%s: WhyItMatters names the check ID %s", c.ID, o.ID)
			}
		}
		if l, ok := Lookup(c.ID); !ok || l.WhyItMatters != w {
			t.Errorf("%s: Lookup doesn't return its WhyItMatters", c.ID)
		}
	}
}
