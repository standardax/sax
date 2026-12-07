package sax

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/saxlock"
)

// A sax.lock that doesn't parse (a newer sax's field, bad JSON) stops judge, accept, pick,
// pick -reclassify and validate -judges, rather than silently judging with the defaults.
func TestCorruptLockStopsJudging(t *testing.T) {
	suiteDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(suiteDir, saxlock.Name), []byte(`{"judge": {"provider": "openai"}, "from_the_future": 1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c := Case{ID: "x/y", Summary: "s", Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	run := writeAcceptRun(t, "x/y", "r1", true, "")
	if _, _, err := judgeRun(s.lower(), "x/y", run, judgeOptions{SuiteDir: suiteDir}); err == nil || !strings.Contains(err.Error(), saxlock.Name) {
		t.Errorf("judge: %v", err)
	}
	if _, err := runPicks(context.Background(), io.Discard, s.lower(), pickOptions{RunDir: t.TempDir(), SuiteDir: suiteDir}); err == nil || !strings.Contains(err.Error(), saxlock.Name) {
		t.Errorf("pick: %v", err)
	}
	if _, err := reclassifyPicks(context.Background(), io.Discard, s.lower(), pickOptions{Reclassify: t.TempDir(), SuiteDir: suiteDir}); err == nil || !strings.Contains(err.Error(), saxlock.Name) {
		t.Errorf("pick -reclassify: %v", err)
	}
	old := os.Args
	t.Cleanup(func() { os.Args = old })
	os.Args = []string{"suite", "validate", "-judges", "-suite-dir", suiteDir}
	if code := Main(s); code != 2 {
		t.Errorf("validate -judges: exit %d", code)
	}
}

// judge reads record.json as package results does: a newer sax's file, or a null one, is refused.
func TestJudgeRefusesANewerRecord(t *testing.T) {
	c := Case{ID: "x/y", Summary: "s", Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	for _, body := range []string{`{"schema_version": 999, "case": "x/y"}`, `null`} {
		run := writeAcceptRun(t, "x/y", "r1", true, "")
		if err := os.WriteFile(filepath.Join(run, "record.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := judgeRun(s.lower(), "x/y", run, judgeOptions{SuiteDir: t.TempDir()}); err == nil {
			t.Errorf("%s: judged", body)
		}
	}
}

// A lock with a field this sax doesn't know says it may be a newer sax's; writing leaves no
// temporary file behind.
