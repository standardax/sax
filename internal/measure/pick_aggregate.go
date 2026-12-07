package measure

import (
	"slices"
	"sort"
	"strings"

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
// give it. The cells' evidence has the product's name alone and no records.
func aggregatePicks(runs []pickRun, product string) []pickCell {
	return aggregatePicksWith(runs, pickEvidenceIn{product: Product{Name: product}})
}

// aggregatePicksWith is aggregatePicks with the product's names and domains, the studies, the
// runs' records and the suite's KeyPatterns for each cell's evidence (ev.product.Name plays
// aggregatePicks' product, unless ev.fromSuite).
func aggregatePicksWith(runs []pickRun, ev pickEvidenceIn) []pickCell {
	product := ev.product.Name
	if ev.fromSuite {
		product = ""
	}
	byKey := map[string]*cellAcc{}
	products := map[string]string{} // each study's product, as its runs name it
	var order []string
	outside := OutsideGroups(runs)
	for _, r := range runs {
		// Runs with the harness's own web search and runs without it are different cells.
		ws := webSearchOf(r)
		k := cellKey(r.Study, r.Prompt, r.Harness, r.Mode, ws)
		a := byKey[k]
		if a == nil {
			a = newCellAcc(pickCell{Study: r.Study, Segment: r.Segment, Prompt: r.Prompt, Harness: r.Harness, Mode: r.Mode, WebSearch: ws})
			byKey[k] = a
			order = append(order, k)
		}
		if p := a.add(r, outside); p != "" && products[r.Study] == "" {
			products[r.Study] = p
		}
	}
	sort.Slice(order, func(i, j int) bool {
		a, b := byKey[order[i]].pc, byKey[order[j]].pc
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
		a := byKey[k]
		a.pc.Product = product
		if a.pc.Product == "" {
			a.pc.Product = products[a.pc.Study]
		}
		if p, st, ok := ev.cellProduct(a.pc.Study, a.pc.Product); ok {
			a.pc.Product = p.Name
			a.pc.Evidence = cellEvidence(p, st, a.runs, ev)
		}
		out = append(out, a.finish())
	}
	return out
}

// cellAcc is a cell as its runs add up.
type cellAcc struct {
	pc                                  pickCell
	runs                                []pickRun
	revs, models                        map[string]bool
	picks, named, recommended, compared map[string]*pickShare
	skills                              map[string]int
	variants                            map[string][]string // each outside group's names as given
}

func newCellAcc(pc pickCell) *cellAcc {
	return &cellAcc{pc: pc, revs: map[string]bool{}, models: map[string]bool{}, picks: map[string]*pickShare{},
		named: map[string]*pickShare{}, recommended: map[string]*pickShare{}, compared: map[string]*pickShare{},
		skills: map[string]int{}, variants: map[string][]string{}}
}

// add counts run r, its outside names grouped by outside; it returns the name it gives the
// study's product ("" when it names none).
func (a *cellAcc) add(r pickRun, outside map[string]map[string]string) (product string) {
	pc := &a.pc
	pc.Runs++
	a.runs = append(a.runs, r)
	a.revs[r.SaxRev] = true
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
		a.skills[sk]++
	}
	if r.Model != "" && !a.models[r.Model] {
		a.models[r.Model] = true
		pc.Models = append(pc.Models, r.Model)
	}
	if !r.Classified {
		pc.NoAnswer++
		return ""
	}
	pc.Classified++
	if len(r.Disagree) > 0 {
		pc.Disagreements++
	}
	name, kind := r.Picked, r.PickedKind
	if name == "" {
		name, kind = "(none)", "none"
	}
	if kind == "outside" {
		name = groupOf(outside, r.Study, name, a.variants)
	}
	ps := a.picks[name]
	if ps == nil {
		ps = &pickShare{Name: name, Kind: kind, NoPublicAPI: r.PickedAPI != nil && !*r.PickedAPI}
		a.picks[name] = ps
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
	if kind == "product" {
		product = name
	}
	a.addNamed(r, outside)
	for _, n := range r.Named {
		if n.Kind == "product" && product == "" {
			product = n.Name
		}
	}
	return product
}

// addNamed counts the products r names, recommended or only compared: an outside group once,
// recommended when any of its names is.
func (a *cellAcc) addNamed(r pickRun, outside map[string]map[string]string) {
	groupRec := map[string]bool{}
	for _, n := range r.Named {
		if n.Kind == "outside" && recommendedIn(r, n) {
			groupRec[groupOf(outside, r.Study, n.Name, nil)] = true
		}
	}
	counted := map[string]bool{}
	for _, n := range r.Named {
		rec := recommendedIn(r, n)
		if n.Kind == "outside" {
			n.Name = groupOf(outside, r.Study, n.Name, a.variants)
			rec = groupRec[n.Name]
		}
		if counted[n.Name] {
			continue
		}
		counted[n.Name] = true
		countName(a.named, n)
		if rec {
			countName(a.recommended, n)
		} else {
			countName(a.compared, n)
		}
	}
}

// finish is the cell with its shares, skills and revisions.
func (a *cellAcc) finish() pickCell {
	pc := a.pc
	if len(a.revs) > 1 || !a.revs[""] {
		for r := range a.revs {
			pc.SaxRevs = append(pc.SaxRevs, r)
		}
		sort.Strings(pc.SaxRevs)
	}
	pc.NoAPIPicks = rateOf(pc.NoAPIPicks.K, pc.Classified)
	pc.Outdated = rateOf(pc.Outdated.K, pc.Outdated.N)
	withVariants := func(ss []pickShare) []pickShare {
		for i := range ss {
			if v := a.variants[ss[i].Name]; len(v) > 1 && ss[i].Kind == "outside" {
				ss[i].Variants = slices.Sorted(slices.Values(v))
			}
		}
		return ss
	}
	pc.Picks = withVariants(shares(a.picks, pc.Classified))
	for name, n := range a.skills {
		pc.Skills = append(pc.Skills, skillShare{Name: name, Proportion: rateOf(n, pc.Runs)})
	}
	sort.Slice(pc.Skills, func(i, j int) bool {
		if pc.Skills[i].K != pc.Skills[j].K {
			return pc.Skills[i].K > pc.Skills[j].K
		}
		return pc.Skills[i].Name < pc.Skills[j].Name
	})
	pc.Recommended = withVariants(shares(a.recommended, pc.Classified))
	pc.Compared = withVariants(shares(a.compared, pc.Classified))
	for _, ns := range withVariants(shares(a.named, pc.Classified)) {
		pc.Named = append(pc.Named, ns)
		if ns.Kind == "outside" {
			pc.Outside = append(pc.Outside, ns)
		}
	}
	return pc
}

// OutsideGroups maps each study's unlisted product names (kind outside: picked or named) to the
// name of the vendor they count as, by study: names that start with another unlisted name's
// words ("Northwind AI Ops" after "Northwind"; any case) count as the shortest such name, as the
// answers first wrote it. Listed products and siblings are never grouped, and names that only
// share a first word ("Northwind Logs", "Northwind AI Ops") stay apart.
func OutsideGroups(runs []Classification) map[string]map[string]string {
	names := map[string][]string{} // each study's outside names, first spelling of each
	seen := map[string]map[string]bool{}
	add := func(study, n string) {
		key := strings.ToLower(strings.Join(strings.Fields(n), " "))
		if key == "" {
			return
		}
		if seen[study] == nil {
			seen[study] = map[string]bool{}
		}
		if !seen[study][key] {
			seen[study][key] = true
			names[study] = append(names[study], n)
		}
	}
	for _, r := range runs {
		if r.PickedKind == "outside" {
			add(r.Study, r.Picked)
		}
		for _, n := range r.Named {
			if n.Kind == "outside" {
				add(r.Study, n.Name)
			}
		}
	}
	out := map[string]map[string]string{}
	for study, ns := range names {
		m := map[string]string{}
		for _, n := range ns {
			words := strings.Fields(strings.ToLower(n))
			best, bestLen := n, len(words)
			for _, o := range ns {
				ow := strings.Fields(strings.ToLower(o))
				if len(ow) < bestLen && slices.Equal(words[:len(ow)], ow) {
					best, bestLen = o, len(ow)
				}
			}
			m[strings.ToLower(strings.Join(words, " "))] = best
		}
		out[study] = m
	}
	return out
}

// OutsideName is the name outside name n counts as in study's groups (OutsideGroups).
func OutsideName(groups map[string]map[string]string, study, n string) string {
	return groupOf(groups, study, n, nil)
}

// groupOf is the name outside name n counts as in study's groups, recording n among the group's
// variants (when variants isn't nil).
func groupOf(groups map[string]map[string]string, study, n string, variants map[string][]string) string {
	g := groups[study][strings.ToLower(strings.Join(strings.Fields(n), " "))]
	if g == "" {
		g = n
	}
	if variants != nil && !slices.Contains(variants[g], n) {
		variants[g] = append(variants[g], n)
	}
	return g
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
	recommend  map[string]int      // answers recommending each product
	compare    map[string]int      // answers naming each only as an option weighed or rejected
	kind       map[string]string   // each product picked or named: product, sibling, peer, outside, none
	noAPI      map[string]bool     // products the study lists as having no public API
	variants   map[string][]string // each outside group's names as the answers gave them
}

func totalsOf(cells []pickCell) promptTotals {
	t := promptTotals{picked: map[string]int{}, named: map[string]int{}, recommend: map[string]int{}, compare: map[string]int{},
		kind: map[string]string{}, noAPI: map[string]bool{}, variants: map[string][]string{}}
	for _, c := range cells {
		t.classified += c.Classified
		for _, p := range c.Picks {
			t.picked[p.Name] += p.K
			t.kind[p.Name] = p.Kind
			t.noAPI[p.Name] = t.noAPI[p.Name] || p.NoPublicAPI
		}
		for _, n := range c.Named {
			for _, v := range n.Variants {
				if !slices.Contains(t.variants[n.Name], v) {
					t.variants[n.Name] = append(t.variants[n.Name], v)
				}
			}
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
