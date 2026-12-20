package saxcmd

import (
	"slices"
	"strings"
	"testing"
)

// TestDryRunDanglingFlagRefused: a valued flag left with no value at the end of a --dry-run line
// would take the -estimate-only the lowering appends as its value, turning the dry run into a paid
// run: the line is refused instead.
func TestDryRunDanglingFlagRefused(t *testing.T) {
	for _, line := range [][]string{
		{"test", "use", "--case", "x", "--dry-run", "--run-dir"},
		{"test", "use", "--dry-run", "--case", "x", "-harness"},
		{"test", "--dry-run", "--run-dir"},
		{"fix", "c1", "--pages", "m", "--dry-run", "--run-dir"},
	} {
		tr, err := aliasLowering.translate(line)
		if err == nil || !strings.Contains(err.Error(), "needs a value") {
			t.Errorf("%v: got args %q, err %v; want a refusal", line, tr.args, err)
		}
	}
	tr, err := aliasLowering.translate([]string{"test", "use", "--case", "x", "--dry-run", "--run-dir", "d"})
	if err != nil || !tr.estimateOnly || tr.args[len(tr.args)-1] != "-estimate-only" {
		t.Errorf("a well-formed --dry-run: args %q, estimateOnly %v, err %v", tr.args, tr.estimateOnly, err)
	}
}

// TestCheckDryRun: whatever the lowering made, a --dry-run line runs only if its operation, as
// its own parse reads it, is estimate-only.
func TestCheckDryRun(t *testing.T) {
	if err := checkDryRun(op{opCheck, []string{"-config", "v.json", "-run-dir", "-estimate-only"}}); err == nil {
		t.Error("an operation whose -estimate-only is a flag's value ran")
	}
	if err := checkDryRun(op{opCheck, []string{"-config", "v.json", "-estimate-only=false"}}); err == nil {
		t.Error("-estimate-only=false ran under --dry-run")
	}
	if err := checkDryRun(op{opCheck, []string{"-config", "v.json", "-estimate-only"}}); err != nil {
		t.Errorf("an estimate: %v", err)
	}
}

// TestExplicitFalseIsOff: a bool flag given =false is off wherever a mode is chosen from the line:
// fix keeps its mandatory cap (U-NEEDS-CAP) with --estimate-only=false, and validate --live=false
// is offline.
func TestExplicitFalseIsOff(t *testing.T) {
	for _, line := range [][]string{
		{"fix", "c1", "--pages", "m", "--estimate-only=false"},
		{"fix", "c1", "--pages", "m", "--estimate-only=false", "--yes"},
	} {
		tr, err := aliasLowering.translate(line)
		if err != nil || tr.contract != contractFix || len(tr.capEstimate) == 0 {
			t.Errorf("%v: contract %q, capEstimate %q, err %v; want fix's cap gate", line, tr.contract, tr.capEstimate, err)
		}
	}
	// A flag's value spelled like a flag is the value, as fix's parse reads it: the gate still holds.
	for _, line := range [][]string{
		{"fix", "c1", "--pages", "m", "-run-dir", "--estimate-only"},
		{"fix", "c1", "--pages", "m", "-run-dir", "--max-usd"},
	} {
		tr, err := aliasLowering.translate(line)
		if err != nil || tr.contract != contractFix || len(tr.capEstimate) == 0 {
			t.Errorf("%v: contract %q, capEstimate %q, err %v; want fix's cap gate", line, tr.contract, tr.capEstimate, err)
		}
	}
	if _, err := aliasLowering.translate([]string{"test", "use", "-h", "--run-dir"}); err != nil {
		t.Errorf("help with a dangling flag: %v", err)
	}
	// A -h that is a flag's value is no help: the dangling flag is still refused.
	if _, err := aliasLowering.translate([]string{"test", "use", "--dry-run", "--case", "-h", "--run-dir"}); err == nil {
		t.Error("a -h taken as --case's value let a dangling flag through")
	}
	if tr, err := aliasLowering.translate([]string{"fix", "c1", "--pages", "m", "--estimate-only"}); err != nil || tr.contract != "" {
		t.Errorf("an estimate needs no cap: contract %q, err %v", tr.contract, err)
	}
	for _, c := range []struct {
		args []string
		want bool
	}{
		{[]string{"--live"}, true}, {[]string{"--live=false"}, false}, {[]string{"--live=true"}, true},
		{[]string{"--live", "--live=false"}, false}, {[]string{"--live=bogus"}, false}, {[]string{"--judges"}, false},
	} {
		if got := lineOn(c.args, "live"); got != c.want {
			t.Errorf("lineOn(%q, live) = %v, want %v", c.args, got, c.want)
		}
	}
	if k := consentLineKey([]string{"validate", "--autofix=false"}); k != contractValidate {
		t.Errorf("validate --autofix=false: %q, want the offline validate", k)
	}
	if tr, err := aliasLowering.translate([]string{"validate", "--live=false", "--judges"}); err != nil || !slices.Equal(tr.args[:2], []string{"experience", "validate"}) {
		t.Errorf("validate --live=false --judges: %q, %v", tr.args, err)
	}
}
