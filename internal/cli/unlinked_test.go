package cli

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/suite"
)

// captured is what f printed to stdout and stderr, and its result.
func captured(t *testing.T, f func() int) (code int, stdout, stderr string) {
	t.Helper()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	outc, errc := make(chan string), make(chan string)
	go func() { b, _ := io.ReadAll(outR); outc <- string(b) }()
	go func() { b, _ := io.ReadAll(errR); errc <- string(b) }()
	code = f()
	os.Stdout, os.Stderr = oldOut, oldErr
	outW.Close()
	errW.Close()
	return code, <-outc, <-errc
}

// Every command taking -store, -locks, -judge-provider, -judge-escalate or -inbox refuses what only an unlinked
// integration provides, before doing anything, with the import line that links it (exit 2).
func TestUnlinkedFlagsNameTheirImport(t *testing.T) {
	flags := []struct{ flag, value, pkg string }{
		{"store", "gs://bkt/prefix", "gcp"},
		{"locks", "gs://bkt/prefix", "gcp"},
		{"judge-provider", "jev", "jev"},
		{"judge-escalate", "jev,threshold=0.9", "jev"},
		{"inbox", "mailtrap", "mailtrap"},
	}
	taken := map[string]int{}
	for _, c := range commands {
		_, help, _ := captured(t, func() int { return Main([]string{c.name, "-h"}, &suite.Suite{}) })
		for _, f := range flags {
			if !strings.Contains(help, "  -"+f.flag+" ") {
				continue
			}
			taken[f.flag]++
			code, _, stderr := captured(t, func() int { return Main([]string{c.name, "-" + f.flag, f.value}, &suite.Suite{}) })
			want := "sax: -" + f.flag + ": "
			imp := `add import _ "github.com/standardax/sax/integrations/` + f.pkg + `"`
			if code != 2 || !strings.Contains(stderr, want) || !strings.Contains(stderr, imp) {
				t.Errorf("%s -%s %s: exit %d, stderr %q", c.name, f.flag, f.value, code, stderr)
			}
		}
	}
	for _, f := range flags {
		if taken[f.flag] == 0 {
			t.Errorf("no command takes -%s: is the help read right?", f.flag)
		}
	}
	t.Logf("commands per flag: %v", taken)
}

// report and manifest have no -ascii: NO_COLOR or TERM=dumb is how their output goes plain.
func TestNoASCIIFlag(t *testing.T) {
	for _, cmd := range []string{"report", "manifest"} {
		code, _, stderr := captured(t, func() int { return Main([]string{cmd, "-ascii"}, &suite.Suite{}) })
		if code != 2 || !strings.Contains(stderr, "flag provided but not defined: -ascii") {
			t.Errorf("%s -ascii: exit %d: %s", cmd, code, stderr)
		}
	}
}
