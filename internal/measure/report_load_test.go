package measure

import (
	"os"
	"strings"
	"path/filepath"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/verdict"
)

// A reloaded run's cost is unknown when its record says so (AgentUnpriced), whatever its notes
// say: Cursor's no-token turns and a turn that didn't report its spend name no price, and a
// no-price note without AgentUnpriced doesn't make it unknown.
func TestReportRunReadsAgentUnpriced(t *testing.T) {
	v := &verdict.Run{Notes: []string{"cursor: turn start ended before its spend was reported: the run's cost is unknown"}}
	if r := newReportRun("", nil, v, &rec.Record{AgentUnpriced: "Auto"}, nil); !r.Unpriced {
		t.Error("a record with AgentUnpriced reads as priced")
	}
	if r := newReportRun("", nil, v, &rec.Record{HarnessUnmetered: 1}, nil); !r.Unpriced {
		t.Error("a record with a model call the proxy couldn't meter reads as priced")
	}
	if r := newReportRun("", nil, v, &rec.Record{}, nil); r.Unpriced {
		t.Error("a record without AgentUnpriced reads as unpriced from a note that names no price")
	}
	noted := &verdict.Run{Notes: []string{"no price for model gpt-x: the run's cost is left at $0"}}
	if r := newReportRun("", nil, noted, &rec.Record{}, nil); r.Unpriced {
		t.Error("a record without AgentUnpriced reads as unpriced from its notes")
	}
}

// An incomplete run with no verdict.json (never judged) counts as incomplete with its record's
// reason, not as one that couldn't be made; a complete one without it is an error.
func TestReportRunWithoutVerdict(t *testing.T) {
	root := t.TempDir()
	writeRun(t, filepath.Join(root, "a", "0"), rec.Record{Case: "a", Harness: rec.Harness{Name: "codex"}, Incomplete: "interrupted"}, nil)
	writeRun(t, filepath.Join(root, "a", "1"), rec.Record{Case: "a", Harness: rec.Harness{Name: "codex"}}, nil)
	runs, _, err := loadRuns([]string{root}, nil)
	if err != nil || len(runs) != 2 {
		t.Fatalf("%d runs, %v", len(runs), err)
	}
	if runs[0].Error != "" || runs[0].Incomplete != "interrupted" {
		t.Errorf("incomplete run: %+v", runs[0])
	}
	if runs[1].Error != "no verdict.json" {
		t.Errorf("complete run without a verdict: %+v", runs[1])
	}
}

// Folders given to report that overlap (a study and one of its subfolders, the same folder twice
// or by another path) count each run once, case runs and pick runs alike, in a walk's order.
func TestReportOverlappingFoldersCountOnce(t *testing.T) {
	root := t.TempDir()
	v := &verdict.Run{}
	writeRun(t, filepath.Join(root, "a", "0"), rec.Record{Case: "a", Harness: rec.Harness{Name: "codex"}}, v)
	writeRun(t, filepath.Join(root, "b", "0"), rec.Record{Case: "b", Harness: rec.Harness{Name: "codex"}}, v)
	const cl = `{"schema_version":4,"study":"s","prompt":"p","harness":"memory","mode":"memory","classified":true}`
	if err := os.MkdirAll(filepath.Join(root, "s", "p", "memory", "0"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "s", "p", "memory", "0", "classification.json"), []byte(cl), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	for _, dirs := range [][]string{
		{root, filepath.Join(root, "a")},
		{filepath.Join(root, "a"), root},
		{root, root + string(filepath.Separator)},
		{".", root, "a/0", "./s/p"},
	} {
		runs, picks, err := loadRuns(dirs, nil)
		if err != nil || len(runs) != 2 || len(picks) != 1 {
			t.Errorf("%v: %d runs, %d pick runs, %v", dirs, len(runs), len(picks), err)
		}
	}
	if got := uniqueFolders(store.Local{}, []string{root, root + "/", ".", "a"}); len(got) != 2 {
		t.Errorf("unique folders %v", got)
	}
}

// A run whose record says the proxy blocked the harness's traffic gets one warning line (stderr's
// "sax: warning:", which --format json carries in its warnings); one with none gets nothing.
func TestWarnHarnessBlocked(t *testing.T) {
	var b strings.Builder
	WarnHarnessBlocked(&b, "runs/x", &rec.Record{HarnessBlocked: &rec.HarnessBlocked{Refused: map[string]int{"provider tool": 1},
		ProviderTools: map[string]int{"openai:web_search": 1}, Unmetered: 2}})
	if got := b.String(); got != "sax: warning: the proxy blocked the harness's traffic in run runs/x: 1 refused (provider tool), 1 declaring provider tool openai:web_search, 2 unmetered (its notes say more)\n" {
		t.Errorf("warning %q", got)
	}
	b.Reset()
	WarnHarnessBlocked(&b, "runs/y", &rec.Record{})
	WarnHarnessBlocked(&b, "runs/z", nil)
	if b.Len() != 0 {
		t.Errorf("warned %q", b.String())
	}
}
