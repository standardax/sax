package saxcmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sax-check suite refuses a run, fix or pick whose -prices needs -confirm-prices before it builds
// the suite or states a live-key notice, with the command's own notice; what the command would
// accept, and other commands, pass through.
func TestSuitePricesRefusedFirst(t *testing.T) {
	p := filepath.Join(t.TempDir(), "p.json")
	if err := os.WriteFile(p, []byte(`{"gpt-mini-x": {"input": 1, "output": 2}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := suitePrices(parseCommand("run", []string{"-prices", p, "-max-usd", "2"}), &stderr); code != 2 || !strings.Contains(stderr.String(), "CUSTOM PRICE NOTICE") {
		t.Errorf("unconfirmed: exit %d, %q", code, stderr.String())
	}
	for _, tc := range []struct {
		cmd  string
		args []string
	}{
		{"run", []string{"-prices", p, "-estimate-only"}},
		{"validate", []string{"-prices", p}},
		{"run", []string{"-case", "x"}},
		{"run", []string{"-prices", filepath.Join(t.TempDir(), "missing.json")}},
	} {
		stderr.Reset()
		if code := suitePrices(parseCommand(tc.cmd, tc.args), &stderr); code != 0 || stderr.Len() != 0 {
			t.Errorf("%s %v: exit %d, %q", tc.cmd, tc.args, code, stderr.String())
		}
	}
	stderr.Reset()
	if code := suitePrices(parseCommand("run", []string{"-prices", p, "-prices", p}), &stderr); code != 2 {
		t.Errorf("-prices twice: exit %d", code)
	}
}
