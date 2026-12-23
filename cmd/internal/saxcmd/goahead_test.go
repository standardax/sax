package saxcmd

import (
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checkconfig"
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

// A task that needs no key (key_optional, or its own hint for the mode emptied with a prompt that
// never names the key's variable) gets a go-ahead that says nothing of a key; any other task's
// speaks of the key, by mode.
func TestGoAheadNamesNoKeyWhereNoneIsNeeded(t *testing.T) {
	const (
		plain   = "Go ahead with what I asked, and only that."
		keyless = "Go ahead with the key in its variable; if Crawlkit refuses it, leave the code ready and tell me how to run it."
		keyed   = "Yes, go ahead with the key you have."
	)
	none, own := "", "The key isn't active yet: leave the code ready."
	for _, c := range []struct {
		name           string
		edit           func(*Config, *Task)
		keyless, keyed string
	}{
		{"needs the key", func(*Config, *Task) {}, keyless, keyed},
		{"its own hints", func(_ *Config, k *Task) { k.KeylessHint, k.KeyHint = &own, &own }, keyless, keyed},
		{"key_optional", func(_ *Config, k *Task) { k.KeyOptional = true }, plain, plain},
		{"both hints emptied", func(_ *Config, k *Task) { k.KeylessHint, k.KeyHint = &none, &none }, plain, plain},
		{"over the config's hint", func(c *Config, k *Task) {
			c.Wording, k.KeylessHint = &checkconfig.WordingConf{KeylessHint: &own}, &none
		}, plain, keyed},
		{"the keyless hint emptied", func(_ *Config, k *Task) { k.KeylessHint = &none }, plain, keyed},
		{"hints emptied, the prompt naming the key", func(_ *Config, k *Task) {
			k.KeylessHint, k.KeyHint, k.Prompt = &none, &none, "Call the API with the key in CRAWLKIT_API_KEY."
		}, keyless, keyed},
		{"hints emptied, the prompt naming another variable", func(_ *Config, k *Task) {
			k.KeylessHint, k.KeyHint, k.Prompt = &none, &none, "Print the names set in .env, OTHER_CRAWLKIT_API_KEY among them."
		}, plain, plain},
		{"hints emptied, the key's variable unnamed", func(c *Config, k *Task) {
			c.Credential.Env, k.KeylessHint, k.KeyHint = "", &none, &none
		}, plain, plain},
		{"the config's hints emptied", func(c *Config, _ *Task) {
			c.Wording = &checkconfig.WordingConf{KeylessHint: &none, KeyHint: &none}
		}, keyless, keyed},
	} {
		for mode, want := range map[string]string{modeKeyless: c.keyless, modeKeyed: c.keyed} {
			cfg := crawlkit(t)
			c.edit(cfg, &cfg.Tasks[0])
			turns, incomplete := saxhook.Case(cfg.taskCase(cfg.Tasks[0], ".", ".", mode), nil).Drive(
				func(*sax.Fake, string, string, string) string { return "Here's the plan. Should I go ahead?" }, nil)
			if incomplete != "" || len(turns) != 2 || turns[1].Name != "go-ahead" {
				t.Errorf("%s, %s: turns %+v, incomplete %q", c.name, mode, turns, incomplete)
				continue
			}
			if got := turns[1].Message; got != want {
				t.Errorf("%s, %s: the go-ahead %q, want %q", c.name, mode, got, want)
			}
		}
	}
}
