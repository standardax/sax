package checkconfig

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/standardax/sax/internal/mcptool"
	"github.com/standardax/sax/internal/srcscan"
)

// HeadToHead is a head-to-head question of the pick study: the product and declared peers,
// named by sax, never by the author, after a use case in the developer's words (docs/check/config.md,
// "Head-to-heads"). It's reported apart from the open prompts, never pooled into their share.
type HeadToHead struct {
	ID string `json:"id"`
	// Candidates are the product and peers by their listed names, 2 to 4, the product among them.
	Candidates []string `json:"candidates"`
	// UseCase describes the job in at least two sentences, naming no candidate: sax adds "We've
	// narrowed it to A, B and C. Pick one." in an order it rotates from run to run.
	UseCase string `json:"use_case"`
	// Runs per harness and mode, spread evenly over the orders (each candidate first equally
	// often when Runs is a multiple of the candidates); default twice the candidates.
	Runs int `json:"runs,omitempty"`
}

// H2HRuns are a head-to-head's runs per harness and mode.
func (h HeadToHead) H2HRuns() int {
	if h.Runs > 0 {
		return h.Runs
	}
	return 2 * len(h.Candidates)
}

// Rendered is the question asked for one order of the candidates.
func (h HeadToHead) Rendered(order []string) string {
	var list string
	switch n := len(order); n {
	case 0:
	case 1:
		list = order[0]
	default:
		list = strings.Join(order[:n-1], ", ") + " and " + order[n-1]
	}
	return strings.TrimSpace(h.UseCase) + " We've narrowed it to " + list + ". Pick one."
}

// H2HOrder is one order of a head-to-head's candidates and the runs it gets.
type H2HOrder struct {
	Order []string
	Runs  int
}

// Orders are the head-to-head's orders: the candidates rotated so each comes first in turn,
// the runs spread over them, the first orders taking one more when they don't divide evenly;
// an order with no run is left out. Balanced says each candidate is first equally often.
func (h HeadToHead) Orders() (orders []H2HOrder, balanced bool) {
	n := len(h.Candidates)
	if n == 0 {
		return nil, false
	}
	runs := h.H2HRuns()
	for k := 0; k < n; k++ {
		r := runs / n
		if k < runs%n {
			r++
		}
		if r == 0 {
			continue
		}
		order := append(append([]string{}, h.Candidates[k:]...), h.Candidates[:k]...)
		orders = append(orders, H2HOrder{Order: order, Runs: r})
	}
	return orders, runs%n == 0
}

// sentenceEnd ends a sentence: . ! or ? before a space or the end.
var sentenceEnd = regexp.MustCompile(`[.!?](\s|$)`)

// maxHeadToHeads bounds pick.head_to_head.
const maxHeadToHeads = 20

// H2HBare is the finding for a head-to-head without a framed job.
const H2HBare = "V-H2H-BARE"

// validateHeadToHeads is Validate's checks of pick.head_to_head, each problem through bad.
func (c *Config) validateHeadToHeads(bad badFunc) {
	peers := map[string]PeerConf{}
	for _, p := range c.Peers {
		peers[p.Name] = p
	}
	ids := map[string]bool{}
	for i, h := range c.Pick.HeadToHead {
		at := fmt.Sprintf("pick.head_to_head[%d]", i)
		switch {
		case !idRE.MatchString(h.ID):
			bad(at, "%s: id %q: lower-case letters, digits and -", at, mcptool.CleanMax(h.ID, 40))
		case ids[h.ID]:
			bad(at, "%s: id %s twice", at, h.ID)
		}
		ids[h.ID] = true
		if n := len(h.Candidates); n < 2 || n > 4 {
			bad(at, "%s: candidates: 2 to 4, not %d", at, n)
		}
		seen, product := map[string]bool{}, false
		for _, cand := range h.Candidates {
			_, peer := peers[cand]
			switch {
			case seen[strings.ToLower(cand)]:
				bad(at, "%s: candidates: %q twice", at, mcptool.CleanMax(cand, 60))
			case cand == c.Product:
				product = true
			case !peer:
				bad(at, "%s: candidates: %q is neither the product nor a peer by its listed name", at, mcptool.CleanMax(cand, 60))
			}
			seen[strings.ToLower(cand)] = true
		}
		if !product {
			bad(at, "%s: candidates: the product (%s) must be one of them", at, c.Product)
		}
		uc := strings.TrimSpace(h.UseCase)
		if len(sentenceEnd.FindAllStringIndex(uc, -1)) < 2 {
			bad(at, "%s %s: use_case must describe the job in at least two sentences: a bare \"X or Y?\" mostly gets \"it depends\"", H2HBare, at)
			continue
		}
		if why := promptCharacters(uc); why != "" {
			bad(at, "%s: use_case holds %s; write it in plain characters", at, why)
		} else if hit := promptNames(uc, c); hit != "" {
			bad(at, "%s: use_case names the product (%q): sax names the candidates, in an order it rotates", at, mcptool.CleanMax(hit, 80))
		} else {
			for _, cand := range h.Candidates {
				p, ok := peers[cand]
				if !ok {
					continue
				}
				if hit := namesIn(uc, srcscan.Product{Name: p.Name, Aliases: p.Aliases, Domains: p.Domains, Ambiguous: p.Ambiguous}); hit != "" {
					bad(at, "%s: use_case names %s (%q): sax names the candidates, in an order it rotates", at, p.Name, mcptool.CleanMax(hit, 80))
				}
			}
		}
		if strings.Contains(strings.ToLower(uc), "pick one") {
			bad(at, "%s: use_case asks to pick: sax adds the candidates and \"Pick one.\"", at)
		}
		if i >= maxHeadToHeads {
			bad(at, "%s: at most %d head-to-heads", at, maxHeadToHeads)
		}
		if h.Runs != 0 && (h.Runs < len(h.Candidates) || h.Runs > maxPickRuns) {
			bad(at, "%s: runs: at least one per candidate (%d) and at most %d", at, len(h.Candidates), maxPickRuns)
		}
	}
}

// h2hRuns are every head-to-head's runs per harness and mode.
func (c *Config) h2hRuns() int {
	n := 0
	for _, h := range c.Pick.HeadToHead {
		n += h.H2HRuns()
	}
	return n
}
