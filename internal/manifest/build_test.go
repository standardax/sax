package manifest

import (
	"slices"
	"testing"
)

// A grading command reads as its argv, with an inline script by its size; its source is a file
// under the case's Grading, the suite's ReferenceLib, or inline in Grade.
func TestCommandTextAndGradeScript(t *testing.T) {
	if got := CommandText([]string{"bash", "-c", "set -e\nmake check\n", "x"}); got != "bash -c <an inline script of 2 lines> x" {
		t.Errorf("CommandText = %q", got)
	}
	if got := CommandText([]string{"bash", "-c", "make check"}); got != "bash -c make check" {
		t.Errorf("one-line CommandText = %q", got)
	}
	for _, tc := range []struct {
		cmd           []string
		grading, want string
	}{
		{[]string{"bash", "/grading/check.sh"}, "grading", "grading/check.sh"},
		{[]string{"bash", "/grading/check.sh"}, "", "inline in Grade, at suite.go:9"},
		{[]string{"python3", "/reference-lib/ref.py"}, "", "the suite's ReferenceLib: ref.py"},
		{[]string{"true"}, "grading", "inline in Grade, at suite.go:9"},
	} {
		if got := GradeScript(tc.cmd, tc.grading, "suite.go:9"); got != tc.want {
			t.Errorf("GradeScript(%q, %q) = %q, want %q", tc.cmd, tc.grading, got, tc.want)
		}
	}
	if got := GradeScript([]string{"true"}, "", ""); got != "inline in Grade, at an unknown place" {
		t.Errorf("GradeScript with no place = %q", got)
	}
}

// What the manifest can't show, in order: custom code, each grading command, Grade that ran
// nothing, Drive's other branches (by why), Reset and Cleanup.
func TestAddCantShow(t *testing.T) {
	m := Case{Assertions: []Assertion{{Text: "the order is valid", Custom: true, Where: "suite.go:3"}, {Text: "a request"}},
		Grade: []Grade{{Name: "unit", Script: "grading/unit.sh", Checks: []string{"a", "b"}}},
		Where: map[string]string{"Drive": "suite.go:5", "Reset": "suite.go:7"}}
	m.AddCantShow(true, true, false)
	want := []string{
		"custom code: the order is valid, asserted at suite.go:3",
		`grading command "unit": what it checks beyond the checks it reported (a, b); its source is grading/unit.sh`,
		"Grade's commands: it ran none when Drive's replies were empty; its code is at an unknown place",
		"Drive's other branches: the suite's source wasn't read, so turns Drive takes on other replies aren't shown; its code is at suite.go:5",
		"what Reset does (code run on the host, outside the sandbox): suite.go:7",
	}
	if !slices.Equal(m.CantShow, want) {
		t.Errorf("CantShow:\n%q\nwant\n%q", m.CantShow, want)
	}
	for _, tc := range []struct {
		c    Case
		want string
	}{
		{Case{Where: map[string]string{"Drive": "s.go:1"}}, "Drive's other branches: the case's literal wasn't found in the suite's source, so turns Drive takes on other replies aren't shown; its code is at s.go:1"},
		{Case{SourceRead: true, DriveBranches: []string{"s.go:2", "s.go:4"}}, "Drive's other branches: it branches at s.go:2, s.go:4; turns it takes on other replies aren't shown"},
	} {
		tc.c.AddCantShow(false, true, true)
		if len(tc.c.CantShow) != 1 || tc.c.CantShow[0] != tc.want {
			t.Errorf("CantShow %q, want %q", tc.c.CantShow, tc.want)
		}
	}
	none := Case{SourceRead: true, DriveBranches: []string{"s.go:2"}}
	if none.AddCantShow(false, false, true); len(none.CantShow) != 0 {
		t.Errorf("no Drive: CantShow %q", none.CantShow)
	}
}
