package sax

import (
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/runner"
)

// A Drive that loops until the agent answers never ends on the dry run's empty replies: with no
// turn limit (or only asks), the dry run stops it and says so, rather than hanging manifest,
// validate, accept and run.
func TestDryRunStopsALoopingDrive(t *testing.T) {
	loops := map[string]func(*Session){
		"say": func(s *Session) {
			for s.Last().Text == "" {
				s.Say("continue")
			}
		},
		"ask": func(s *Session) {
			for s.Last().Text == "" {
				s.Ask("are you done?")
			}
		},
		"wait": func(s *Session) {
			for !s.Now().Holds(s.Now().Replies().Text(Contains("done")).Exists()) {
				s.Wait(time.Second)
			}
		},
	}
	for name, loop := range loops {
		c := Case{ID: "dry/loop", Drive: func(d *Driver) { loop(d.Start()) }}
		done := make(chan dryResult, 1)
		go func() { done <- dryRun(NewSuite(Product{}, Cases(c)), c, ".") }()
		var res dryResult
		select {
		case res = <-done:
		case <-time.After(30 * time.Second):
			t.Fatalf("%s: the dry run hangs", name)
		}
		if !strings.Contains(res.incomplete, "dry run: Drive sent more than") && !strings.Contains(res.incomplete, "dry run: Drive waited") {
			t.Errorf("%s: incomplete %q, want the dry run's turn bound", name, res.incomplete)
		}
	}
}

// A case with a Drive and no caps is a validate warning (not a finding); a capped one isn't.
func TestLimitsWarnings(t *testing.T) {
	drive := func(d *Driver) { d.Start() }
	s := NewSuite(Product{}, Cases(
		Case{ID: "uncapped", Drive: drive, Check: func(*T, *Record) {}},
		Case{ID: "capped", Drive: drive, Check: func(*T, *Record) {}, Limits: Limits{Turns: 3, USD: 1, Timeout: time.Minute}},
		Case{ID: "no-drive", Check: func(*T, *Record) {}},
	))
	w := limitsWarnings(s)
	if len(w) != 1 || !strings.HasPrefix(w[0], "uncapped: Limits sets no cap on spend (USD), time (Timeout), turns (Turns)") {
		t.Fatalf("warnings %q", w)
	}
	_, tw := toolChecks(s, t.TempDir(), "docker")
	if !strings.Contains(strings.Join(tw, "\n"), "uncapped: Limits sets no cap") {
		t.Fatalf("toolChecks warnings %q lack the Limits warning", tw)
	}
}

// Every handle a record syncs through has SyncLive, checked by the compiler rather than a type
// assertion on an any.
var (
	_ interface{ SyncLive() } = runner.Handle(nil)
	_ interface{ SyncLive() } = runner.GradeHandle(nil)
)
