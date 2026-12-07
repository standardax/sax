package measure

import (
	"sort"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/runfiles"
)

// pick.json's cells (runfiles').
type (
	pickCell   = runfiles.PickCell
	skillShare = runfiles.SkillShare
	pickShare  = runfiles.PickShare
)

// aggregatePicks pools runs into cells: one per study, prompt, harness, mode and web search.
// product is the study's product by its listed name; "" takes the name the runs' classifications
// give it.
func aggregatePicks(runs []pickRun, product string) []pickCell {
	byKey := map[string]*pickCell{}
	revs := map[string]map[string]bool{}
	products := map[string]string{} // each study's product, as its runs name it
	picks := map[string]map[string]*pickShare{}
	named := map[string]map[string]*pickShare{}
	recommended := map[string]map[string]*pickShare{}
	compared := map[string]map[string]*pickShare{}
	models := map[string]map[string]bool{}
	skills := map[string]map[string]int{}
	var order []string
	for _, r := range runs {
		// Runs with the harness's own web search and runs without it are different cells.
		ws := webSearchOf(r)
		k := cellKey(r.Study, r.Prompt, r.Harness, r.Mode, ws)
		pc := byKey[k]
		if pc == nil {
			pc = &pickCell{Study: r.Study, Segment: r.Segment, Prompt: r.Prompt, Harness: r.Harness, Mode: r.Mode, WebSearch: ws}
			byKey[k] = pc
			picks[k], named[k], models[k], skills[k] = map[string]*pickShare{}, map[string]*pickShare{}, map[string]bool{}, map[string]int{}
			recommended[k], compared[k] = map[string]*pickShare{}, map[string]*pickShare{}
			revs[k] = map[string]bool{}
			order = append(order, k)
		}
		pc.Runs++
		revs[k][r.SaxRev] = true
		if !r.Started.IsZero() {
			if pc.FirstStarted.IsZero() || r.Started.Before(pc.FirstStarted) {
				pc.FirstStarted = r.Started
			}
			if r.Started.After(pc.LastStarted) {
				pc.LastStarted = r.Started
			}
		}
		agent, judge := agentSpend(r.AgentUSD, r.JudgeUSD, r.CostUSD), r.JudgeUSD // before the split: its agent's alone
		pc.CostUSD += agent + judge
		pc.AgentUSD += agent
		pc.JudgeUSD += judge
		pc.FollowupUSD += r.FollowupUSD
		if r.Unpriced {
			pc.Unpriced++
		}
		pc.Judge.Add(r.JudgeUsage)
		for _, sk := range r.Skills {
			skills[k][sk]++
		}
		if r.Model != "" && !models[k][r.Model] {
			models[k][r.Model] = true
			pc.Models = append(pc.Models, r.Model)
		}
		if !r.Classified {
			pc.NoAnswer++
			continue
		}
		pc.Classified++
		if len(r.Disagree) > 0 {
			pc.Disagreements++
		}
		name, kind := r.Picked, r.PickedKind
		if name == "" {
			name, kind = "(none)", "none"
		}
		ps := picks[k][name]
		if ps == nil {
			ps = &pickShare{Name: name, Kind: kind, NoPublicAPI: r.PickedAPI != nil && !*r.PickedAPI}
			picks[k][name] = ps
		}
		ps.K++
		if r.PickedAPI != nil && !*r.PickedAPI {
			pc.NoAPIPicks.K++
		}
		// Only a study that lists Current or Outdated versions says whether a pick is outdated
		// (Currency is set then); a run of one that doesn't isn't a "not outdated".
		if kind == "product" && r.Judge != nil && (r.Currency != "" || r.Outdated) {
			pc.Outdated.N++
			if r.Outdated {
				pc.Outdated.K++
			}
			if r.Currency == "unknown" {
				pc.CurrencyUnknown++
			}
		}
		if kind == "product" && products[r.Study] == "" {
			products[r.Study] = name
		}
		for _, n := range r.Named {
			if n.Kind == "product" && products[r.Study] == "" {
				products[r.Study] = n.Name
			}
			countName(named[k], n)
			if recommendedIn(r, n) {
				countName(recommended[k], n)
			} else {
				countName(compared[k], n)
			}
		}
	}
	sort.Slice(order, func(i, j int) bool {
		a, b := byKey[order[i]], byKey[order[j]]
		if a.Study != b.Study || a.Prompt != b.Prompt || a.Harness != b.Harness {
			return order[i] < order[j]
		}
		if a.Mode != b.Mode {
			return modeRank[a.Mode] < modeRank[b.Mode]
		}
		return a.WebSearch < b.WebSearch
	})
	var out []pickCell
	for _, k := range order {
		pc := byKey[k]
		pc.Product = product
		if pc.Product == "" {
			pc.Product = products[pc.Study]
		}
		if len(revs[k]) > 1 || !revs[k][""] {
			for r := range revs[k] {
				pc.SaxRevs = append(pc.SaxRevs, r)
			}
			sort.Strings(pc.SaxRevs)
		}
		pc.NoAPIPicks = rateOf(pc.NoAPIPicks.K, pc.Classified)
		pc.Outdated = rateOf(pc.Outdated.K, pc.Outdated.N)
		pc.Picks = shares(picks[k], pc.Classified)
		for name, n := range skills[k] {
			pc.Skills = append(pc.Skills, skillShare{Name: name, Proportion: rateOf(n, pc.Runs)})
		}
		sort.Slice(pc.Skills, func(i, j int) bool {
			if pc.Skills[i].K != pc.Skills[j].K {
				return pc.Skills[i].K > pc.Skills[j].K
			}
			return pc.Skills[i].Name < pc.Skills[j].Name
		})
		pc.Recommended = shares(recommended[k], pc.Classified)
		pc.Compared = shares(compared[k], pc.Classified)
		for _, ns := range shares(named[k], pc.Classified) {
			pc.Named = append(pc.Named, ns)
			if ns.Kind == "outside" {
				pc.Outside = append(pc.Outside, ns)
			}
		}
		out = append(out, *pc)
	}
	return out
}

// countName adds one answer naming n to its share in m.
func countName(m map[string]*pickShare, n namedProduct) {
	s := m[n.Name]
	if s == nil {
		s = &pickShare{Name: n.Name, Kind: n.Kind}
		m[n.Name] = s
	}
	s.K++
}

// recommendedIn: run r recommends n, its pick or a name it gives the recommended role (a run
// from before roles recommends only its pick).
func recommendedIn(r pickRun, n namedProduct) bool {
	return n.Role == roleRecommended || (r.Picked != "" && n.Name == r.Picked)
}

// webSearchOf is a run's web search as recorded; a Codex plain run from before it was recorded
// searched (Codex's web search was on: Caps.PlainSearchedUnrecorded).
func webSearchOf(r pickRun) string {
	if r.WebSearch == "" && harnessapi.Of(r.Harness).PlainSearchedUnrecorded && r.Mode == modePlain {
		return "on"
	}
	return r.WebSearch
}

func shares(m map[string]*pickShare, n int) []pickShare {
	var out []pickShare
	for _, s := range m {
		s.Proportion = rateOf(s.K, n)
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].K != out[j].K {
			return out[i].K > out[j].K
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// promptTotals are one prompt's counts over all its cells: the classified answers, and how many
// of them picked and named each product (a product's kind beside it), for the pick checklist's
// headline and its folding of the Named rows.
type promptTotals struct {
	classified int
	picked     map[string]int
	named      map[string]int
	recommend  map[string]int    // answers recommending each product
	compare    map[string]int    // answers naming each only as an option weighed or rejected
	kind       map[string]string // each product picked or named: product, sibling, peer, outside, none
	noAPI      map[string]bool   // products the study lists as having no public API
}

func totalsOf(cells []pickCell) promptTotals {
	t := promptTotals{picked: map[string]int{}, named: map[string]int{}, recommend: map[string]int{}, compare: map[string]int{},
		kind: map[string]string{}, noAPI: map[string]bool{}}
	for _, c := range cells {
		t.classified += c.Classified
		for _, p := range c.Picks {
			t.picked[p.Name] += p.K
			t.kind[p.Name] = p.Kind
			t.noAPI[p.Name] = t.noAPI[p.Name] || p.NoPublicAPI
		}
		for _, n := range c.Named {
			t.named[n.Name] += n.K
			if t.kind[n.Name] == "" {
				t.kind[n.Name] = n.Kind
			}
		}
		for _, n := range c.Recommended {
			t.recommend[n.Name] += n.K
		}
		for _, n := range c.Compared {
			t.compare[n.Name] += n.K
		}
	}
	return t
}

// foldAt is the fewest of a prompt's n classified answers a listed peer must be named in to get
// its own Named row: 2 up to 5 answers, then 3 or a tenth of them, whichever is more.
func foldAt(n int) int {
	if n <= 5 {
		return 2
	}
	return max(3, (n+9)/10)
}

// byCount orders names by their count, most first, then by name.
func byCount(m map[string]int) []string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		if m[names[i]] != m[names[j]] {
			return m[names[i]] > m[names[j]]
		}
		return names[i] < names[j]
	})
	return names
}
