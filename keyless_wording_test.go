package sax

import (
	"context"
	"testing"

	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/suite"
)

// A wording's {{keyless}} is the run's mode: RunSpec's Driver renders the keyless branch in a
// keyless run (runner.Spec.Keyless) and the keyed one otherwise; the dry drive (saxtest.Drive)
// renders it keyless when its setup made the record keyless (Fake.Keyless).
func TestWordingByMode(t *testing.T) {
	acme := Credential{Name: "acme", Secrets: map[string]string{"key": "SAX_TEST_ACME_KEY"}, AgentEnv: map[string]string{"key": "ACME_API_KEY"}}
	c := Case{ID: "ops/send", World: World{Credentials: []Credential{acme}},
		Wordings: []Wording{{ID: "task", Text: `Send it. {{if keyless}}The key will be in {{env "acme"}}.{{else}}The key is in {{env "acme"}}.{{end}}`}},
		Drive:    func(d *Driver) { d.Start(Give(acme)) },
		Check:    func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}
	e := NewSuite(Product{}, Cases(c)).lower().Engine
	for _, keyless := range []bool{false, true} {
		_, hooks, err := e.RunSpec(suite.CaseRef{ID: c.ID}, runner.Spec{RunDir: t.TempDir(), SuiteDir: ".", Keyless: keyless}, suite.RunInput{Ctx: context.Background()})
		if err != nil {
			t.Fatal(err)
		}
		h := newDryHandle(c, "R", nil)
		hooks.Drive(h)
		want := "Send it. The key is in ACME_API_KEY."
		if keyless {
			want = "Send it. The key will be in ACME_API_KEY."
		}
		if len(h.rec.Turns) == 0 || h.rec.Turns[0].Message != want {
			t.Errorf("keyless %v: turns %+v, want %q", keyless, h.rec.Turns, want)
		}
	}
	for _, keyless := range []bool{false, true} {
		turns, incomplete := scriptedDrive(NewSuite(Product{}, Cases(c)), c, func(*Fake, string, string, string) string { return "ok" }, func(f *Fake) {
			if keyless {
				f.Keyless(acme)
			}
		})
		want := map[bool]string{false: "Send it. The key is in ACME_API_KEY.", true: "Send it. The key will be in ACME_API_KEY."}[keyless]
		if incomplete != "" || len(turns) == 0 || turns[0].Message != want {
			t.Errorf("dry keyless %v: %q %+v", keyless, incomplete, turns)
		}
	}
	// A wording whose {{if keyless}} was never rendered is refused as sax's own action.
	if a := unfilledAction("Send it. {{if keyless}}x{{else}}y{{end}}"); a != "{{if keyless}}" {
		t.Errorf("unfilled: %q", a)
	}
	if a := unfilledAction("{{ keyless }}"); a == "" {
		t.Errorf("unfilled {{ keyless }} not found")
	}
}
