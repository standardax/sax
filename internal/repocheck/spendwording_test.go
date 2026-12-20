package repocheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// retiredSpendWording are sentences that were true before the proxy metered the harness's model
// calls from any process in the sandbox (docs/guarantees.md, "The harness's spend"): -max-usd
// counted only what each harness reported, and another process's calls with its key counted
// nowhere. Each is false now.
var retiredSpendWording = []string{
	"counts nowhere",
	"never the model calls another process",
	"counts only what each harness reports",
	"spends uncounted when a process other than its CLI",
	"calls made outside its CLI count nowhere",
}

// TestNoRetiredSpendWording: no doc, skill, help topic or context7 rule says the cap misses the
// harness's model calls made outside its CLI (S2-SA7-6). The flags' help is checked through
// docs/run/flags.md, which is generated from it.
func TestNoRetiredSpendWording(t *testing.T) {
	chdirRoot(t)
	topics, err := filepath.Glob("internal/authoring/*/*.md")
	if err != nil || len(topics) == 0 {
		t.Fatalf("no help topics found (%v)", err)
	}
	files := append(append(docFiles(t), topics...), "context7.json")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		// Docs wrap their lines: compare with every run of white space as one space.
		text := strings.Join(strings.Fields(string(b)), " ")
		for _, w := range retiredSpendWording {
			if strings.Contains(text, w) {
				t.Errorf("%s says %q: the proxy meters the harness's model calls from any process in the sandbox (docs/guarantees.md, \"The harness's spend\")", f, w)
			}
		}
	}
	// context7's cap rule names Cursor, whose model calls the proxy doesn't meter.
	b, err := os.ReadFile("context7.json")
	if err != nil {
		t.Fatal(err)
	}
	if text := string(b); strings.Count(text, "as the proxy meters them") > strings.Count(text, "Cursor's as Cursor reports them") {
		t.Error("context7.json says the cap counts calls as the proxy meters them without saying Cursor's count as Cursor reports them")
	}
}
