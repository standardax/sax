package checkconfig

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"
)

// Validate refuses every pick study the pick step refuses, on the field at fault, so a refusal
// comes before any run spends: two prompts with one ID, a prompt of white space, an empty
// Outdated entry, an entry both Current and Outdated (also when they match alike), a peer named
// as the product or as another peer, and the built-in peer's name. Two faults on one entry are
// both reported.
func TestValidateRefusesWhatThePickStepRefuses(t *testing.T) {
	for _, c := range []struct {
		name, field, want string
		edit              func(*Config)
	}{
		{"duplicate prompt IDs", "pick.prompts[1]", `two prompts have the ID "invoice-extraction"`, func(c *Config) {
			c.Pick.Prompts = append(c.Pick.Prompts, PromptID{ID: "invoice-extraction", Text: "Which OCR service fits a Go backend? Pick one."})
		}},
		{"white-space text", "pick.prompts[0]", "a prompt needs an ID and text", func(c *Config) { c.Pick.Prompts[0].Text = " \t\n" }},
		{"an empty outdated entry", "pick.outdated[1]", "an Outdated entry is empty", func(c *Config) { c.Pick.Outdated = append(c.Pick.Outdated, " ") }},
		{"both lists", "pick.outdated[0]", `"Acme Extract v1" is both Current and Outdated`, func(c *Config) { c.Pick.Current = []string{"acme extract v1"} }},
		{"alike in both lists", "pick.outdated[0]", "it matches as the Current entry", func(c *Config) {
			c.Pick.Outdated = []string{"acme-extract-v1"}
			c.Pick.Current = []string{"acme_extract_v1"}
		}},
		{"a peer named as the product", "peers[0]", "is the product or a sibling, or listed twice", func(c *Config) { c.Peers[0].Name = "acme extract" }},
		{"two peers, one name", "peers[2]", "listed twice", func(c *Config) { c.Peers = append(c.Peers, PeerConf{Name: strings.ToUpper(c.Peers[0].Name)}) }},
		{"the built-in peer", "peers[0]", "is the built-in one", func(c *Config) { c.Peers[0].Name = "General LLM API" }},
		{"two faults on one prompt", "pick.prompts[1]", `two prompts have the ID "Invoice"`, func(c *Config) {
			c.Pick.Prompts = []PromptID{{ID: "Invoice", Text: "Which invoice parser should a Node app use?"}, {ID: "Invoice", Text: "Which PDF table parser suits Python?"}}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, err := Decode(example(t))
			if err != nil {
				t.Fatal(err)
			}
			c.edit(cfg)
			var ps Problems
			if !errors.As(cfg.Validate(), &ps) {
				t.Fatal("validated")
			}
			for _, p := range ps {
				if p.Field == c.field && strings.Contains(p.Message, c.want) && strings.HasPrefix(p.Message, p.Field+": ") {
					return
				}
			}
			t.Errorf("no %q on %s:\n%v", c.want, c.field, ps)
		})
	}
}

// What Validate already checks on a field isn't said twice: a peer without a name, an ambiguous
// peer with nothing to match it by.
func TestValidatePickProblemsOnce(t *testing.T) {
	cfg, err := Decode(example(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Peers = append(cfg.Peers, PeerConf{Name: " "}, PeerConf{Name: "Tidy", Ambiguous: true})
	var ps Problems
	if !errors.As(cfg.Validate(), &ps) {
		t.Fatal("validated")
	}
	n := map[string]int{}
	for _, p := range ps {
		n[p.Field]++
	}
	last := len(cfg.Peers) - 1
	for _, f := range []string{"peers[" + itoa(last-1) + "]", "peers[" + itoa(last) + "]"} {
		if n[f] != 1 {
			t.Errorf("%s: %d problems, want 1:\n%v", f, n[f], ps)
		}
	}
}

func itoa(i int) string { return strconv.Itoa(i) }

// The repo rule is one for pick.repo and tasks[].repo: relative to vendor.json's folder, no "..".
func TestRepoPathsOneRule(t *testing.T) {
	for _, c := range []struct {
		repo string
		ok   bool
	}{{"repo", true}, {"a..b", true}, {"./repo", true}, {"/abs", false}, {"../up", false}, {"a/../b", false}, {"..", false}, {`..\up`, false}, {`a\b`, false}, {"...", false}, {"a/.. /b", false}, {"a/./b", true}} {
		cfg, err := Decode(example(t))
		if err != nil {
			t.Fatal(err)
		}
		cfg.Pick.Repo, cfg.Tasks[0].Repo = c.repo, c.repo
		err = cfg.Validate()
		for _, f := range []string{"pick.repo", "tasks[0].repo"} {
			has := err != nil && strings.Contains(err.Error(), f+":")
			if has == c.ok {
				t.Errorf("%s %q: refused %v, want %v (%v)", f, c.repo, has, !c.ok, err)
			}
		}
	}
}

// Bounds a Go caller can pass that JSON can't: a limit of NaN or infinity is refused, and pick.runs
// over 1,000 too; the estimate's run counts never wrap, however large -n.
func TestValidateAndEstimateBounds(t *testing.T) {
	for _, usd := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		cfg, err := Decode(example(t))
		if err != nil {
			t.Fatal(err)
		}
		cfg.Limits.USD = usd
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "limits") {
			t.Errorf("limits.usd %v: %v", usd, err)
		}
		if l := cfg.RunLimits(); l.USD != 1.5 {
			t.Errorf("RunLimits with usd %v: %v, want the default", usd, l.USD)
		}
	}
	cfg, err := Decode(example(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Pick.Runs = 1001
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "pick.runs") {
		t.Errorf("pick.runs 1001: %v", err)
	}
	cfg.Pick.Runs = math.MaxInt / 2
	e := cfg.Estimate(EstimateInput{Harnesses: []string{"claude-code", "codex"}, Runs: math.MaxInt / 2, Modes: []string{ModeKeyless, ModeKeyed}, Pick: true})
	if e.TaskRuns < 0 || e.PickRuns < 0 || e.FromHistory < 0 {
		t.Errorf("wrapped: %+v", e)
	}
	for _, l := range e.Lines {
		if l.TaskRuns < 0 || l.PickRuns < 0 {
			t.Errorf("a line wrapped: %+v", l)
		}
	}
}
