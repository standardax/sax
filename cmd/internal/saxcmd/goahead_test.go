package saxcmd

import (
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/saxhook"
)

// A reply that asks gets the go-ahead turn only when the case's turn limit leaves one: with
// limits.turns 1 the run ends after its one turn and is judged on it, never incomplete for want of
// a turn sax-check's own Drive asked for.
func TestGoAheadOnlyWithATurnLeft(t *testing.T) {
	for _, c := range []struct {
		turns int
		want  []string
	}{
		{0, []string{"start", "go-ahead"}}, // the default, 2
		{2, []string{"start", "go-ahead"}},
		{1, []string{"start"}},
	} {
		cfg := crawlkit(t)
		if c.turns > 0 {
			cfg.Limits = &LimitsConf{Turns: c.turns}
		}
		tc := cfg.taskCase(cfg.Tasks[0], ".", ".", modeKeyless)
		turns, incomplete := saxhook.Case(tc, nil).Drive(func(*sax.Fake, string, string, string) string { return "Should I go ahead?" }, nil)
		if incomplete != "" {
			t.Errorf("turns %d: incomplete: %s", c.turns, incomplete)
		}
		var got []string
		for _, tr := range turns {
			got = append(got, tr.Name)
		}
		if len(got) != len(c.want) || got[0] != c.want[0] || len(got) > 1 && got[1] != c.want[1] {
			t.Errorf("turns %d: Drive played %q, want %q", c.turns, got, c.want)
		}
	}
}
