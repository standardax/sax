package measure

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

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
// runs' records and the suite's registered secret formats for each cell's evidence (ev.product.Name plays
// aggregatePicks' product, unless ev.fromSuite).
func aggregatePicksWith(runs []pickRun, ev pickEvidenceIn) []pickCell {
	product := ev.product.Name
	if ev.fromSuite {
		product = ""
	}
	byKey := map[string]*cellAcc{}
	products := map[string]string{} // each study's product, as its runs name it
	var order []string
	outside := GroupOutside(runs)
	for _, r := range runs {
		// Runs with the harness's own web search and runs without it are different cells.
		ws := webSearchOf(r)
		k := cellKey(r.Study, r.Prompt, r.Harness, r.RunnerModel, r.Mode, ws)
		a := byKey[k]
		if a == nil {
			a = newCellAcc(pickCell{Study: r.Study, Segment: r.Segment, Prompt: r.Prompt, Harness: r.Harness, RunnerModel: r.RunnerModel, Mode: r.Mode, WebSearch: ws})
			byKey[k] = a
			order = append(order, k)
		}
		if p := a.add(r, outside); p != "" && products[r.Study] == "" {
			products[r.Study] = p
		}
	}
	sort.Slice(order, func(i, j int) bool {
		a, b := byKey[order[i]].pc, byKey[order[j]].pc
		if a.Study != b.Study || a.Prompt != b.Prompt || a.Harness != b.Harness || a.RunnerModel != b.RunnerModel {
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
	// variants and pickVariants are each outside group's names as given: named, and picked.
	variants, pickVariants map[string][]string
}

func newCellAcc(pc pickCell) *cellAcc {
	return &cellAcc{pc: pc, revs: map[string]bool{}, models: map[string]bool{}, picks: map[string]*pickShare{},
		named: map[string]*pickShare{}, recommended: map[string]*pickShare{}, compared: map[string]*pickShare{},
		skills: map[string]int{}, variants: map[string][]string{}, pickVariants: map[string][]string{}}
}

// add counts run r, its outside names grouped by outside; it returns the name it gives the
// study's product ("" when it names none).
func (a *cellAcc) add(r pickRun, outside OutsideGroups) (product string) {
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
	agent, judge := r.AgentUSD, r.JudgeUSD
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
	if !r.Classified || r.Incomplete != "" || runfiles.PickOf(r) == "unclassified" {
		pc.NoAnswer++ // a saved pick its fields contradict isn't a classified answer either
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
		name = groupOf(outside, r.Study, name, a.pickVariants)
	}
	// Keyed by kind and name: a product is counted by its kind, never by a name another pick
	// (an outside product named "(none)", say) might share.
	ps := a.picks[kind+"\x00"+name]
	if ps == nil {
		ps = &pickShare{Name: name, Kind: kind, NoPublicAPI: r.PickedAPI != nil && !*r.PickedAPI}
		a.picks[kind+"\x00"+name] = ps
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
	// Firmness is recorded only for a pick: a run from before it counts in neither.
	if r.Picked != "" && r.Firmness != "" {
		pc.Hedged.N++
		if r.Firmness == hedgedPick {
			pc.Hedged.K++
		}
		if r.Conditions != "" {
			pc.Conditional.K++
		}
	}
	if kind == "product" {
		product = name
	}
	a.addNamed(r, outside, name, kind)
	for _, n := range r.Named {
		if n.Kind == "product" && product == "" {
			product = n.Name
		}
	}
	return product
}

// addNamed counts the products r names, recommended or only compared: an outside group once,
// recommended when any of its names is or it's the pick (picked, of kind kind, grouped).
func (a *cellAcc) addNamed(r pickRun, outside OutsideGroups, picked, kind string) {
	groupRec := map[string]bool{}
	if kind == "outside" {
		groupRec[picked] = true
	}
	for _, n := range r.Named {
		if n.Kind == "outside" && recommendedIn(r, n) {
			groupRec[outside.Name(r.Study, n.Name)] = true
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
	if pc.Hedged.N > 0 {
		pc.Conditional = rateOf(pc.Conditional.K, pc.Hedged.N)
		pc.Hedged = rateOf(pc.Hedged.K, pc.Hedged.N)
	}
	// An outside share lists the names it pools when they aren't just its own.
	withVariants := func(ss []pickShare, vs map[string][]string) []pickShare {
		for i := range ss {
			if v := vs[ss[i].Name]; ss[i].Kind == "outside" && (len(v) > 1 || len(v) == 1 && v[0] != ss[i].Name) {
				ss[i].Variants = slices.Sorted(slices.Values(v))
			}
		}
		return ss
	}
	pc.Picks = withVariants(shares(a.picks, pc.Classified), a.pickVariants)
	for name, n := range a.skills {
		pc.Skills = append(pc.Skills, skillShare{Name: name, Proportion: rateOf(n, pc.Runs)})
	}
	sort.Slice(pc.Skills, func(i, j int) bool {
		if pc.Skills[i].K != pc.Skills[j].K {
			return pc.Skills[i].K > pc.Skills[j].K
		}
		return pc.Skills[i].Name < pc.Skills[j].Name
	})
	pc.Recommended = shares(a.recommended, pc.Classified)
	pc.Compared = shares(a.compared, pc.Classified)
	for _, ns := range withVariants(shares(a.named, pc.Classified), a.variants) {
		pc.Named = append(pc.Named, ns)
		if ns.Kind == "outside" {
			pc.Outside = append(pc.Outside, ns)
		}
	}
	return pc
}

// OutsideGroups is how a study's unlisted products (kind outside, picked or named in a classified
// answer) count: a name whose words start with another unlisted name's words ("Northwind AI
// Ops", "Northwind's AI Ops" after "Northwind"; any case, trailing punctuation and possessives
// aside) counts as the shortest such name, spelled as the answers most often spell it. A one-word
// name under 3 characters absorbs nothing, and names that only share a first word ("Northwind
// Logs", "Northwind AI Ops") stay apart. Listed products and siblings are never grouped.
type OutsideGroups struct {
	byStudy map[string]map[string]string // each study's names, by their words, to their group's name
}

// GroupOutside groups the outside names of runs' classified answers (OutsideGroups).
func GroupOutside(runs []Classification) OutsideGroups {
	spellings := map[string]map[string]map[string]int{} // study, words, spelling: answers
	add := func(study, n string) {
		key := outsideKey(n)
		if key == "" {
			return
		}
		if spellings[study] == nil {
			spellings[study] = map[string]map[string]int{}
		}
		if spellings[study][key] == nil {
			spellings[study][key] = map[string]int{}
		}
		spellings[study][key][strings.Join(strings.Fields(n), " ")]++
	}
	for _, r := range runs {
		if !r.Classified || r.Incomplete != "" {
			continue
		}
		if r.PickedKind == "outside" {
			add(r.Study, r.Picked)
		}
		for _, n := range r.Named {
			if n.Kind == "outside" {
				add(r.Study, n.Name)
			}
		}
	}
	g := OutsideGroups{byStudy: map[string]map[string]string{}}
	for study, keys := range spellings {
		spelled := map[string]string{} // each key's most frequent spelling, the least by < on a tie
		words := map[string][]string{}
		for key, sp := range keys {
			best := ""
			for s, n := range sp {
				if best == "" || n > sp[best] || n == sp[best] && s < best {
					best = s
				}
			}
			spelled[key], words[key] = best, strings.Fields(key)
		}
		m := map[string]string{}
		for key, w := range words {
			group, size := key, len(w)
			for other, ow := range words {
				if len(ow) == 1 && utf8.RuneCountInString(ow[0]) < 3 {
					continue // "AI", "Go": too short to stand for a vendor
				}
				if len(ow) < size && slices.Equal(w[:len(ow)], ow) || len(ow) == size && other < group && slices.Equal(w, ow) {
					group, size = other, len(ow)
				}
			}
			m[key] = spelled[group]
		}
		g.byStudy[study] = m
	}
	return g
}

// outsideKey is a name's words, lowercased, without trailing punctuation or a possessive.
func outsideKey(n string) string {
	var out []string
	for _, w := range strings.Fields(strings.ToLower(straightQuotes.Replace(n))) {
		w = strings.TrimRight(w, ",:;.!?")
		w = strings.TrimSuffix(w, "'s")
		if w != "" {
			out = append(out, w)
		}
	}
	return strings.Join(out, " ")
}

// Name is the name outside name n counts as in study.
func (g OutsideGroups) Name(study, n string) string {
	if name := g.byStudy[study][outsideKey(n)]; name != "" {
		return name
	}
	return n
}

// groupOf is g.Name, recording n among the group's names as given in variants.
func groupOf(g OutsideGroups, study, n string, variants map[string][]string) string {
	name := g.Name(study, n)
	if !slices.Contains(variants[name], n) {
		variants[name] = append(variants[name], n)
	}
	return name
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
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Kind < out[j].Kind // one name, two kinds: a fixed order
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
			vs := n.Variants
			if len(vs) == 0 && n.Kind == "outside" {
				vs = []string{n.Name}
			}
			for _, v := range vs {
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

// pickFileCells are pick.json's cells of runs (aggregatePicksWith), each with its prompt's hash
// (promptHashes): what pick and -reclassify write.
func pickFileCells(runs []pickRun, ev pickEvidenceIn) []pickCell {
	cells := aggregatePicksWith(runs, ev)
	promptHashes(cells, runs)
	return cells
}

// promptHashes sets each of pick.json's cells' PromptSHA256 from its runs' prompt as sent
// (Classification.Text): the hex SHA-256 of the one text they all sent, left empty when a run
// recorded none or two runs sent different words. Only pick.json carries it (pick and
// -reclassify set it); report's cells leave it out.
func promptHashes(cells []pickCell, runs []pickRun) {
	type seen struct {
		text  string
		mixed bool
	}
	by := map[string]*seen{}
	for _, r := range runs {
		k := cellKey(r.Study, r.Prompt, r.Harness, r.RunnerModel, r.Mode, webSearchOf(r))
		s := by[k]
		switch {
		case s == nil:
			by[k] = &seen{text: r.Text, mixed: r.Text == ""}
		case s.text != r.Text || r.Text == "":
			s.mixed = true
		}
	}
	for i := range cells {
		c := &cells[i]
		if s := by[cellKey(c.Study, c.Prompt, c.Harness, c.RunnerModel, c.Mode, c.WebSearch)]; s != nil && !s.mixed {
			sum := sha256.Sum256([]byte(s.text))
			c.PromptSHA256 = hex.EncodeToString(sum[:])
		}
	}
}
