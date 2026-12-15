package sax

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// Record.RunDate is the recorded date moved by days, described in words (never by its value, so a
// check's description and its case's hash don't change daily); a record from before run_date
// reads its start's UTC date; with neither, or a date that doesn't read, it's absent.
func TestRunDateVal(t *testing.T) {
	r := newRecord(&rec.Record{RunDate: "2026-03-01"}, "", nil)
	for days, want := range map[int]string{0: "2026-03-01", -1: "2026-02-28", -7: "2026-02-22", 31: "2026-04-01", -366: "2025-02-28"} {
		v := r.RunDate(days)
		if !v.OK() || v.String() != want {
			t.Errorf("RunDate(%d) = %q, want %q", days, v.String(), want)
		}
		if strings.Contains(v.Describe(), "2026") || !strings.HasPrefix(v.Describe(), "the run's date") {
			t.Errorf("RunDate(%d) describes itself as %q", days, v.Describe())
		}
	}
	if d := r.RunDate(-7).Describe(); d != "the run's date -7 days" {
		t.Errorf("describe %q", d)
	}
	old := newRecord(&rec.Record{Started: time.Date(2025, 12, 31, 20, 0, 0, 0, time.FixedZone("PST", -8*3600))}, "", nil)
	if v := old.RunDate(0); v.String() != "2026-01-01" {
		t.Errorf("a record from before run_date: %q, want its start's UTC date", v.String())
	}
	for _, r := range []*rec.Record{{}, {RunDate: "yesterday", Started: time.Now()}} {
		if v := newRecord(r, "", nil).RunDate(0); v.OK() {
			t.Errorf("%+v: run date %q, want absent", r, v.String())
		}
	}
}

// A check comparing with the run's date passes or fails on the date record.json holds when sax
// judge judges the run again, never on the day it's judged.
func TestJudgeRunUsesTheRecordedRunDate(t *testing.T) {
	c := Case{ID: "use/dated", Check: func(t *T, r *Record) {
		t.Require(r.Replies().Exists())
		// "published within the week before the run": after the run's date -7, not after the run's date +1.
		t.Require(r.Var("published").Is(AllOf(After(r.RunDate(-7)), NotAfter(r.RunDate(1)))))
	}}
	s := NewSuite(Product{Name: "X"}, Cases(c))
	for _, tc := range []struct {
		name string
		r    rec.Record
		pass bool
	}{
		{"recorded date", rec.Record{RunDate: "2020-05-01", Started: time.Date(2020, 5, 1, 9, 0, 0, 0, time.UTC)}, true},
		{"a record from before run_date: its start's", rec.Record{Started: time.Date(2020, 5, 1, 9, 0, 0, 0, time.UTC)}, true},
		{"another recorded date", rec.Record{RunDate: "2020-06-01", Started: time.Date(2020, 5, 1, 9, 0, 0, 0, time.UTC)}, false},
	} {
		dir := t.TempDir()
		r := tc.r
		r.Case, r.RunID = c.ID, "run1"
		r.Vars = map[string]any{"published": "2020-04-28T15:04:05Z"}
		r.Turns = []rec.Turn{{Name: "start", Kind: "start", Message: "go", Reply: "done"}}
		b, _ := json.Marshal(r)
		if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		v, _, err := judgeRun(s.lower(), c.ID, dir, judgeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if v.Passed() != tc.pass {
			t.Errorf("%s: passed %v, want %v: %+v", tc.name, v.Passed(), tc.pass, v.Assertions)
		}
	}
}

// {{run_date}} renders the run's date in wordings and World.Env; where no date is given it fails
// rather than render today's.
func TestRunDateTemplate(t *testing.T) {
	w := World{Env: map[string]string{"SINCE": "{{run_date}}", "ID": "x-{{ runid }}"}}
	env, err := renderEnvWith(w, "r1", "2026-03-10", nil, nil)
	if err != nil || env["SINCE"] != "2026-03-10" || env["ID"] != "x-r1" {
		t.Fatalf("env %v, %v", env, err)
	}
	if env, err := renderEnv(w, "r1", nil); err != nil || env["SINCE"] != FakeRunDate {
		t.Fatalf("validate's render %v, %v", env, err)
	}
	if _, err := renderEnvWith(w, "r1", "", nil, nil); err == nil {
		t.Fatal("rendered {{run_date}} with no date")
	}
	if _, err := renderTemplate("w", "{{run_date}}", templateFuncs("r1", nil, nil, ""), nil); err == nil {
		t.Fatal("templateFuncs alone rendered a date")
	}
	got, err := renderTemplate("w", "Book it for {{run_date}}.", withRunDate(templateFuncs("r1", nil, nil, ""), "2026-03-10"), nil)
	if err != nil || got != "Book it for 2026-03-10." {
		t.Fatalf("%q, %v", got, err)
	}
}

// A Fake's run date is fixed until set; a date that isn't YYYY-MM-DD panics.
func TestFakeRunDate(t *testing.T) {
	f := newFake("")
	if v := f.record().RunDate(0); v.String() != FakeRunDate {
		t.Fatalf("default %q", v.String())
	}
	f.RunDate("2024-02-29")
	if v := f.record().RunDate(1); v.String() != "2024-03-01" {
		t.Fatalf("set %q", v.String())
	}
	defer func() {
		if recover() == nil {
			t.Fatal("no panic on a bad date")
		}
	}()
	f.RunDate("2024-2-29")
}
