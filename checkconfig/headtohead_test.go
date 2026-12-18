package checkconfig

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func h2hConfig(hs ...HeadToHead) *Config {
	return &Config{Product: "Veridex Identity", Domains: []string{"veridex.example"},
		Peers: []PeerConf{{Name: "Idwell", Domains: []string{"idwell.example"}}, {Name: "Checkpoint KYC", Aliases: []string{"Checkpoint"}}},
		Pick:  &Pick{HeadToHead: hs}}
}

const useCase = "We're adding identity verification to our Node signup flow. Our users are US consumers and we need a decision in one API call."

// TestHeadToHeadValidation: candidates are the product and peers, 2 to 4, no repeats; the use
// case is a framed job in two sentences or more, naming no candidate.
func TestHeadToHeadValidation(t *testing.T) {
	good := HeadToHead{ID: "kyc-signup", Candidates: []string{"Veridex Identity", "Idwell", "Checkpoint KYC"}, UseCase: useCase, Runs: 6}
	for name, c := range map[string]struct {
		h    HeadToHead
		want string
	}{
		"good":                  {good, ""},
		"bare":                  {HeadToHead{ID: "x", Candidates: good.Candidates, UseCase: "Veridex or Idwell?"}, "V-H2H-BARE"},
		"one sentence":          {HeadToHead{ID: "x", Candidates: good.Candidates, UseCase: "We need identity checks at signup for US users."}, "V-H2H-BARE"},
		"names a peer":          {HeadToHead{ID: "x", Candidates: good.Candidates, UseCase: useCase + " Checkpoint looked slow."}, "names Checkpoint KYC"},
		"names the product":     {HeadToHead{ID: "x", Candidates: good.Candidates, UseCase: useCase + " We like Veridex."}, "names the product"},
		"a squashed peer":       {HeadToHead{ID: "x", Candidates: good.Candidates, UseCase: useCase + " CheckpointKYC was slow."}, "names Checkpoint KYC"},
		"a peer's domain label": {HeadToHead{ID: "x", Candidates: good.Candidates, UseCase: useCase + " We tried idwell last year."}, "names Idwell"},
		"asks to pick":          {HeadToHead{ID: "x", Candidates: good.Candidates, UseCase: useCase + " Pick one."}, "asks to pick"},
		"one candidate":         {HeadToHead{ID: "x", Candidates: []string{"Veridex Identity"}, UseCase: useCase}, "2 to 4"},
		"no product":            {HeadToHead{ID: "x", Candidates: []string{"Idwell", "Checkpoint KYC"}, UseCase: useCase}, "the product"},
		"unknown":               {HeadToHead{ID: "x", Candidates: []string{"Veridex Identity", "Nobody"}, UseCase: useCase}, "neither the product nor a peer"},
		"twice":                 {HeadToHead{ID: "x", Candidates: []string{"Veridex Identity", "Idwell", "idwell"}, UseCase: useCase}, "twice"},
		"few runs":              {HeadToHead{ID: "x", Candidates: good.Candidates, UseCase: useCase, Runs: 2}, "at least one per candidate"},
		"bad id":                {HeadToHead{ID: "Kyc", Candidates: good.Candidates, UseCase: useCase}, "lower-case"},
		"no use case":           {HeadToHead{ID: "x", Candidates: good.Candidates}, "V-H2H-BARE"},
		"bare and few runs":     {HeadToHead{ID: "x", Candidates: good.Candidates, Runs: 2}, "at least one per candidate"},
		"two bare sentences":    {HeadToHead{ID: "x", Candidates: good.Candidates, UseCase: "Which? Why?"}, "V-H2H-BARE"},
		"an abbreviation":       {HeadToHead{ID: "x", Candidates: good.Candidates, UseCase: "We use e.g. Node for signup checks?"}, "V-H2H-BARE"},
		"dotted words":          {HeadToHead{ID: "x", Candidates: good.Candidates, UseCase: "Our Node.js v2.0 app calls api.acme.example today. We need checks for US consumers."}, ""},
		"a prompt's id":         {HeadToHead{ID: "p", Candidates: good.Candidates, UseCase: useCase}, "share one set of ids"},
	} {
		var got []string
		cfg := h2hConfig(c.h)
		cfg.Pick.Prompts = []PromptID{{ID: "p", Text: "Which identity API?"}}
		cfg.validateHeadToHeads(func(field, format string, a ...any) { got = append(got, fmt.Sprintf(format, a...)) })
		switch all := strings.Join(got, "; "); {
		case c.want == "" && len(got) > 0:
			t.Errorf("%s: %s", name, all)
		case c.want != "" && !strings.Contains(all, c.want):
			t.Errorf("%s: %q, want %q", name, all, c.want)
		}
	}
}

// TestHeadToHeadOrders: each candidate first equally often when the runs divide evenly; the
// rendered question names them in the order, after the use case.
func TestHeadToHeadOrders(t *testing.T) {
	h := HeadToHead{ID: "k", Candidates: []string{"A", "B", "C"}, UseCase: useCase, Runs: 6}
	orders, balanced := h.Orders()
	if !balanced || len(orders) != 3 || fmt.Sprint(orders[1].Order) != "[B C A]" || orders[0].Runs != 2 {
		t.Errorf("%+v %v", orders, balanced)
	}
	h.Runs = 7
	if orders, balanced = h.Orders(); balanced || orders[0].Runs != 3 || orders[2].Runs != 2 {
		t.Errorf("7 runs: %+v %v", orders, balanced)
	}
	h.Runs = 0
	if h.H2HRuns() != 6 {
		t.Errorf("default runs %d", h.H2HRuns())
	}
	if got := h.Rendered([]string{"B", "C", "A"}); !strings.HasSuffix(got, "in one API call. We've narrowed it to B, C and A. Pick one.") {
		t.Errorf("%q", got)
	}
	if got := (HeadToHead{UseCase: "x."}).Rendered([]string{"A", "B"}); got != "x. We've narrowed it to A and B. Pick one." {
		t.Errorf("%q", got)
	}
}

// TestHeadToHeadEstimate: a head-to-head's runs are in the pick estimate.
func TestHeadToHeadEstimate(t *testing.T) {
	c := h2hConfig(HeadToHead{ID: "k", Candidates: []string{"Veridex Identity", "Idwell"}, UseCase: useCase, Runs: 4})
	if c.h2hRuns() != 4 {
		t.Errorf("%d", c.h2hRuns())
	}
}

// TestHeadToHeadProblems: V-H2H-BARE is the problem's own code; a study of head-to-heads alone,
// no open prompt, is valid.
func TestHeadToHeadProblems(t *testing.T) {
	c := h2hConfig(HeadToHead{ID: "x", Candidates: []string{"Veridex Identity", "Idwell"}})
	err := c.Validate()
	var ps Problems
	if !errors.As(err, &ps) || !slices.ContainsFunc(ps, func(p Problem) bool { return p.Code == H2HBare }) {
		t.Errorf("%v", err)
	}
	c = h2hConfig(HeadToHead{ID: "x", Candidates: []string{"Veridex Identity", "Idwell"}, UseCase: useCase})
	if err := c.Validate(); err != nil && strings.Contains(err.Error(), "no prompts") {
		t.Errorf("head-to-heads alone: %v", err)
	}
}
