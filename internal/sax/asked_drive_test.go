package sax_test

import (
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

// A Drive that answers only when the agent asked (s.Now().Holds(s.Last().Asked())) answers a
// question that blocks the task, and not a finished turn that hedges or offers (suites once
// worked around Asked matching "couldn't confirm" and "tell me if").
func TestAskedDrivesAnAnswer(t *testing.T) {
	c := sax.Case{ID: "x/asked", Wordings: []sax.Wording{{ID: "w", Text: "Quote it."}}, Limits: sax.Limits{Turns: 2},
		Drive: func(d *sax.Driver) {
			s := d.Start()
			if s.Now().Holds(s.Last().Asked()) {
				s.Say("Use GROUND_HD.")
			}
		},
		Check: func(t *sax.T, r *sax.Record) {}}
	for reply, want := range map[string]int{
		"GROUND isn't offered here.\n\nWhich level should I use for the full quote?":           2,
		"The total is $489.45.\n\nTell me if you'd rather use EXPEDITED, and I'll quote that.": 1,
		"The total is $489.45. I couldn't confirm the spec, so you may want to confirm it.":    1,
	} {
		turns := saxtest.Drive(t, c, func(f *sax.Fake, turn saxtest.Turn) string {
			if turn.Message == "Use GROUND_HD." {
				return "The total is $489.45."
			}
			return reply
		})
		if len(turns) != want {
			t.Errorf("%q: Drive sent %d turns, want %d", reply, len(turns), want)
		}
	}
}
