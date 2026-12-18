package cli

import (
	"flag"
	"slices"
	"testing"
)

// TestCommandFlagSet: every command's flag set is readable without running it, by its name, and
// is the one the command parses (a flag it takes, its arity); run's and pick's are named by the
// words a suite's binary takes them as (test, test pick), and test or a pillar name has none.
func TestCommandFlagSet(t *testing.T) {
	for _, name := range Commands() {
		fs, ok := CommandFlagSet(name)
		if !ok || fs == nil {
			t.Fatalf("CommandFlagSet(%q): none", name)
		}
		n := 0
		fs.VisitAll(func(*flag.Flag) { n++ })
		if n == 0 {
			t.Errorf("%s: no flags", name)
		}
	}
	if _, ok := CommandFlagSet("nope"); ok {
		t.Error("an unknown command has a flag set")
	}
	for _, name := range []string{"experience", "preference", "test"} {
		if _, ok := CommandFlagSet(name); ok {
			t.Errorf("CommandFlagSet(%q): has one", name)
		}
	}
	for name, words := range map[string]string{"run": "test", "pick": "test pick", "fix": "fix"} {
		if fs, _ := CommandFlagSet(name); fs.Name() != words {
			t.Errorf("CommandFlagSet(%q) is named %q, want %q", name, fs.Name(), words)
		}
	}
	isBool := func(fs *flag.FlagSet, name string) (bool, bool) {
		f := fs.Lookup(name)
		if f == nil {
			return false, false
		}
		b, ok := f.Value.(interface{ IsBoolFlag() bool })
		return ok && b.IsBoolFlag(), true
	}
	for _, c := range []struct {
		cmd, flag string
		boolean   bool
	}{
		{"run", "allow-live", true}, {"run", "keyless", true}, {"run", "estimate-only", true}, {"run", "run-dir", false},
		{"run", "max-usd", false}, {"run", "history", false}, {"run", "prices", false}, {"validate", "live", true},
		{"validate", "run-dir", false}, {"fix", "history", false}, {"fix", "base", false}, {"pick", "reclassify", true},
		{"pick", "study", false}, {"report", "json", true}, {"mcp-auth", "out", false}, {"mcp-auth", "no-browser", true},
	} {
		fs, _ := CommandFlagSet(c.cmd)
		b, found := isBool(fs, c.flag)
		if !found || b != c.boolean {
			t.Errorf("%s -%s: found %v, bool %v; want bool %v", c.cmd, c.flag, found, b, c.boolean)
		}
	}
	// Registering opens nothing: a flag set's -store or -locks value is only a string until the
	// command checks it.
	fs, _ := CommandFlagSet("run")
	if err := fs.Parse([]string{"-store", "gs://x/y", "-locks", "gs://x/z"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(Commands(), "mcp-auth") {
		t.Fatal("mcp-auth isn't a command")
	}
}
