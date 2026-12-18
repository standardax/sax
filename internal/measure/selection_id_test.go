package measure

import (
	"flag"
	"fmt"
	"strings"
	"testing"
)

// TestSelectByID: -id picks cases by ID (repeatable; any matches), a skipped one still skipped,
// and an ID no case has is a warning.
func TestSelectByID(t *testing.T) {
	s := Suite{Cases: []CaseMeta{{ID: "a"}, {ID: "b"}, {ID: "c", Skip: "not now"}}}
	var sel Selection
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	sel.Flags(fs)
	sel.AllFlag(fs)
	if err := fs.Parse([]string{"-id", "a", "-id", "c", "-id", "zz"}); err != nil {
		t.Fatal(err)
	}
	ch, err := s.Choose(sel)
	if err != nil || fmt.Sprint(ch.Run) != "[0]" || fmt.Sprint(ch.Skipped) != "[2]" || !strings.Contains(strings.Join(ch.Warnings, ";"), "-id zz matches no case") {
		t.Errorf("%+v %v", ch, err)
	}
	if sel.Empty() {
		t.Error("an -id selection is empty")
	}
	var all Selection
	fs = flag.NewFlagSet("run", flag.ContinueOnError)
	all.Flags(fs)
	all.AllFlag(fs)
	fs.Parse([]string{"-all", "-id", "a"})
	if _, err := s.Choose(all); err == nil {
		t.Error("-all with -id")
	}
}
