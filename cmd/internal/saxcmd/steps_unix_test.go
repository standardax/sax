//go:build unix

package saxcmd

import (
	"context"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/standardax/sax/checkconfig"
)

// Each mode's harnesses run cheapest first by their estimate, so a harness whose runs cost many
// times the others' runs after them and can't spend -max-usd before they start; ties keep the
// order given, and the pick study still runs last.
func TestExpensiveHarnessRunsLast(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	scratch, runDir := t.TempDir(), t.TempDir()
	fakeChild(t, scratch, 0)
	t.Setenv("GEMINI_API_KEY", "z")
	o := options{config: examplePath, runDir: runDir, harness: "agy,claude-code,codex", n: 1, maxUSD: 1000, yes: true}
	agentRuns(context.Background(), c, o, modeKeyless, nil, newBuilder(c, modeKeyless), io.Discard)
	var order []string
	for _, a := range stepArgs(t, scratch) {
		f := strings.Fields(a)
		for i := range f[:len(f)-1] {
			if f[i] == "-harness" {
				order = append(order, f[i+1])
			}
		}
	}
	if want := []string{"claude-code", "codex", "agy", "agy,claude-code,codex"}; !slices.Equal(order, want) {
		t.Errorf("steps ran for %v, want %v", order, want)
	}
}

// limits.parallel lowers -parallel for every step, the pick study's too, and never raises it.
func TestLimitsParallelLowersParallel(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ flag, limit, want int }{{4, 2, 2}, {1, 2, 1}, {3, 0, 3}} {
		c.Limits = &checkconfig.LimitsConf{Parallel: tc.limit}
		scratch, runDir := t.TempDir(), t.TempDir()
		fakeChild(t, scratch, 0)
		o := options{config: examplePath, runDir: runDir, harness: "claude-code", n: 1, maxUSD: 1000, yes: true, parallel: tc.flag}
		agentRuns(context.Background(), c, o, modeKeyless, nil, newBuilder(c, modeKeyless), io.Discard)
		args := stepArgs(t, scratch)
		if len(args) < 2 {
			t.Fatalf("steps %v", args)
		}
		for _, a := range args {
			if !strings.Contains(a, " -parallel "+strconv.Itoa(tc.want)+" ") {
				t.Errorf("-parallel %d, limits.parallel %d: step %q, want -parallel %d", tc.flag, tc.limit, a, tc.want)
			}
		}
	}
}

// credential.key_prefix is kept as written by every run's placeholder, whatever its case or
// separator; a keyed run's placeholder is otherwise shaped like the real key (no example), so it
// keeps its length, and a keyless run's like the stand-in.
func TestKeyPrefixKeptByThePlaceholder(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	c.Credential.Example, c.Credential.KeyPrefix = "", "EZTK"
	keyed, keyless := c.credential(modeKeyed), c.credential(modeKeyless)
	if keyed.PlaceholderPrefix["key"] != "EZTK" || keyed.PlaceholderLike["key"] != "" {
		t.Errorf("keyed: prefix %q, like %q", keyed.PlaceholderPrefix["key"], keyed.PlaceholderLike["key"])
	}
	if keyless.PlaceholderPrefix["key"] != "EZTK" || !strings.HasPrefix(keyless.PlaceholderLike["key"], "EZTK") {
		t.Errorf("keyless: prefix %q, like %q", keyless.PlaceholderPrefix["key"], keyless.PlaceholderLike["key"])
	}
	// An example still shapes a keyed run's placeholder.
	c.Credential.Example = "EZTK" + strings.Repeat("a1", 16)
	if k := c.credential(modeKeyed); k.PlaceholderLike["key"] != c.Credential.Example {
		t.Errorf("keyed with an example: like %q", k.PlaceholderLike["key"])
	}
}
