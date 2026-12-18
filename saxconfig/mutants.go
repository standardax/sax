package saxconfig

// Mutants of recorded references (spec §8.3.4) and the samples' coverage (§8.3.5). A mutant is a recorded
// reference's sample changed in memory so that one fact should no longer hold; it's graded as the sample's test is
// (the recorded judgments replayed, never a model call) and checked by whether that fact still holds. A fact a mutant
// leaves holding is a finding: the fact may not check what it says. Mutants test that facts check what they say,
// never that they say the right thing.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/verdict"
)

// The kinds of mutant.
const (
	MutantWitnesses = "witnesses"         // every event the fact matched, removed
	MutantToken     = "token"             // the run's token replaced: the exercise no longer correlates
	MutantAsAgent   = "exercise-as-agent" // the exercise's requests moved into the agent's own
	MutantSetup     = "setup-value"       // a value a setup step saved, replaced
	MutantValue     = "value"             // a value a fact's matcher reads, changed or removed
)

// maxMutants bounds the mutants graded for one sample, maxTotalMutants for every sample of a config.
const (
	maxMutants      = 200
	maxTotalMutants = 2000
)

// MutantFinding is a mutant that left a fact holding.
type MutantFinding struct {
	Case   string `json:"case"`
	Fact   string `json:"fact"`
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

// MutantReport is one recorded reference's mutants: how many were graded and failed their fact (killed), left it
// holding (survived: each a finding, or equivalent when another mutant of the same value failed it), and the ones
// that couldn't be built (unconstructible: an event sax can't remove from a sample, a not: true fact, which needs a
// matching event made up).
type MutantReport struct {
	Test            string          `json:"test"`
	Case            string          `json:"case"`
	Facts           int             `json:"facts"` // the facts its mutants aimed at
	Killed          int             `json:"killed"`
	Equivalent      int             `json:"equivalent"`
	Unconstructible int             `json:"unconstructible"`
	Findings        []MutantFinding `json:"findings,omitempty"`
	// Skipped: the config's mutants reached their cap before this sample's.
	Skipped bool `json:"skipped,omitempty"`
}

// Mutants builds and grades the mutants of every test whose record is a recorded reference (format 2, provenance
// reference) expecting pass, and passing (results from RunTests). Findings are warnings: a mutant's noise isn't
// measured yet.
func (c *Config) Mutants(results []TestResult) []MutantReport {
	failed := map[string]bool{}
	for _, r := range results {
		if len(r.Failures) > 0 {
			failed[r.Path] = true
		}
	}
	var out []MutantReport
	total := 0
	for _, tc := range c.tests {
		if tc.replay.recorded == nil || tc.state != verdict.StatePass || failed[tc.path] || len(tc.raw) == 0 {
			continue
		}
		if total >= maxTotalMutants {
			out = append(out, MutantReport{Test: tc.name, Case: tc.caseID, Skipped: true})
			continue
		}
		r, n := c.mutantsOf(tc)
		total += n
		out = append(out, r)
	}
	return out
}

// target is a fact a mutant aims at: an applied, deciding, code-checked require that held.
type target struct {
	key   string // assertionKey
	label string // its name, else its description
	a     verdict.Assertion
}

func assertionKey(a verdict.Assertion) string {
	return a.Kind + "\x00" + a.Name + "\x00" + a.Description + "\x00" + strings.Join(a.Group, "/") + "\x00" + strings.Join(a.Branch, "/")
}

// mutantsOf grades tc's sample, then its mutants.
func (c *Config) mutantsOf(tc testCase) (MutantReport, int) {
	rep := MutantReport{Test: tc.name, Case: tc.caseID}
	base, err := c.gradeSample(tc.raw, tc.caseID, tc.wording, tc.harness)
	if err != nil {
		rep.Unconstructible++
		return rep, 0
	}
	notFacts := c.notFacts(tc.caseID)
	var targets []target
	for _, a := range base.Assertions {
		if !a.Applied || !a.Decides() || a.Judged() || a.Undecided {
			continue
		}
		label := a.Name
		if label == "" {
			label = a.Description
		}
		switch {
		case a.Kind == "never":
			if notFacts[a.Name] {
				rep.Unconstructible++ // a not: true fact: its mutant would need a matching event made up
			}
		case a.Holds:
			targets = append(targets, target{key: assertionKey(a), label: label, a: a})
		}
	}
	var doc map[string]any
	if err := decodeNumbers(tc.raw, &doc); err != nil {
		rep.Unconstructible++
		return rep, 0
	}
	rep.Facts = len(targets)
	m := &mutating{c: c, tc: tc, doc: doc, targets: targets, rep: &rep}
	m.witnesses()
	m.token()
	m.asAgent()
	m.setupValues()
	m.values()
	return rep, m.graded
}

// mutating is one sample's mutants being graded.
type mutating struct {
	c       *Config
	tc      testCase
	doc     map[string]any
	targets []target
	rep     *MutantReport
	graded  int
}

// holds grades a mutant and reports which targets still hold, by key; ok false past maxMutants or when the mutant
// doesn't read.
func (m *mutating) holds(mut map[string]any) (map[string]bool, bool) {
	if m.graded >= maxMutants {
		return nil, false
	}
	m.graded++
	b, err := encodeJSON(mut)
	if err != nil {
		return nil, false
	}
	run, err := m.c.gradeSample(b, m.tc.caseID, m.tc.wording, m.tc.harness)
	if err != nil {
		return nil, false
	}
	out := map[string]bool{}
	for _, a := range run.Assertions {
		if a.Applied && a.Holds {
			out[assertionKey(a)] = true
		}
	}
	return out, true
}

func (m *mutating) find(t target, kind, detail string) {
	m.rep.Findings = append(m.rep.Findings, MutantFinding{Case: m.tc.caseID, Fact: t.label, Kind: kind, Detail: detail})
}

// witnesses: every event a fact matched, removed; it must no longer hold.
func (m *mutating) witnesses() {
	for _, t := range m.targets {
		evs := eventsOf(t.a)
		mut, ok := withoutEvents(m.doc, evs)
		if !ok || len(evs) == 0 {
			m.rep.Unconstructible++
			continue
		}
		h, ok := m.holds(mut)
		switch {
		case !ok:
			m.rep.Unconstructible++
		case h[t.key]:
			m.find(t, MutantWitnesses, "it still holds with every event it matched removed")
		default:
			m.rep.Killed++
		}
	}
}

// token: another run's token; no proving fact may hold (the exercise's input no longer ties to what the app did).
func (m *mutating) token() {
	tok, _ := m.doc["run_token"].(string)
	if tok == "" {
		return
	}
	mut := cloneJSON(m.doc)
	mut["run_token"] = otherValue(tok) // never the run's own
	h, ok := m.holds(mut)
	if !ok {
		m.rep.Unconstructible++
		return
	}
	m.rep.countCase(m.targets, h, func(t target) bool { return t.a.Proves }, func(t target) {
		m.find(t, MutantToken, "it still proves with another run's token in place of this one's")
	})
}

// asAgent: the exercise's requests as the agent's own; no proving fact may hold on them.
func (m *mutating) asAgent() {
	ex, _ := m.doc["exercise"].(map[string]any)
	reqs, _ := ex["requests"].([]any)
	if len(reqs) == 0 {
		return
	}
	mut := cloneJSON(m.doc)
	mex := mut["exercise"].(map[string]any)
	moved := cloneJSON(map[string]any{"r": reqs})["r"].([]any)
	delete(mex, "requests")
	agent, _ := mut["requests"].([]any)
	for _, q := range moved {
		if qm, ok := q.(map[string]any); ok {
			delete(qm, "phase")
			qm["source"] = "shell"
			agent = append(agent, qm)
		}
	}
	mut["requests"] = agent
	h, ok := m.holds(mut)
	if !ok {
		m.rep.Unconstructible++
		return
	}
	// Aimed at the facts the exercise's requests prove: a vendor-state read or the app's answers don't change with who
	// sent them.
	m.rep.countCase(m.targets, h, func(t target) bool { return t.a.Proves && hasKind(eventsOf(t.a), "exercise_request") }, func(t target) {
		m.find(t, MutantAsAgent, "it still proves when the exercise's requests are the agent's own")
	})
}

// setupValues: a value a setup step saved, replaced; a fact whose matched events hold the value must no longer hold.
func (m *mutating) setupValues() {
	st, _ := m.doc["state"].(map[string]any)
	for _, k := range sortedKeys(st) {
		v, _ := st[k].(string)
		if len(v) < 4 {
			continue
		}
		var reads []target
		for _, t := range m.targets {
			if eventsSent(m.doc, eventsOf(t.a), v) {
				reads = append(reads, t)
			}
		}
		if len(reads) == 0 {
			continue
		}
		mut := cloneJSON(m.doc)
		mut["state"].(map[string]any)[k] = otherValue(v)
		h, ok := m.holds(mut)
		if !ok {
			m.rep.Unconstructible++
			continue
		}
		for _, t := range reads {
			if h[t.key] {
				m.find(t, MutantSetup, fmt.Sprintf("it still holds with setup's %s replaced by another value", k))
			} else {
				m.rep.Killed++
			}
		}
	}
}

// values: each value a fact's matchers read, changed or removed in every event it matched at once (a retried
// request matches twice); some change must fail it. A control (the bodies re-encoded, nothing changed) that already
// fails the fact makes the path one that couldn't be built.
func (m *mutating) values() {
	paths := m.c.matcherPaths(m.tc.caseID)
	for _, t := range m.targets {
		ps := paths[t.a.Name]
		if t.a.Name == "" || len(ps) == 0 {
			continue
		}
		evs := eventsOf(t.a)
		for _, p := range ps {
			control, variants := valueMutants(m.doc, evs, p)
			if control == nil || len(variants) == 0 {
				continue
			}
			if h, ok := m.holds(control); !ok || !h[t.key] {
				m.rep.Unconstructible++
				continue
			}
			killed, graded := 0, 0
			for _, mut := range variants {
				h, ok := m.holds(mut)
				if !ok {
					break
				}
				graded++
				if !h[t.key] {
					killed++
				}
			}
			switch {
			case killed == 0 && graded < len(variants):
				m.rep.Unconstructible++ // past the cap, or a variant that didn't read: never a finding
			case killed == 0:
				m.find(t, MutantValue, fmt.Sprintf("no change to the %s's %s fails it", p.part, p.path))
			default:
				m.rep.Killed++
				m.rep.Equivalent += graded - killed
			}
		}
	}
}

// countCase checks a case-level mutant: every target picked that still holds is a finding, each other a kill.
func (r *MutantReport) countCase(ts []target, h map[string]bool, pick func(target) bool, finding func(target)) {
	for _, t := range ts {
		if !pick(t) {
			continue
		}
		if h[t.key] {
			finding(t)
		} else {
			r.Killed++
		}
	}
}

// gradeSample grades the sample b of caseID under wording as its test does: the recorded judgments replayed.
func (c *Config) gradeSample(b []byte, caseID, wording string, harness ...string) (verdict.Run, error) {
	cs, ok := c.cases[caseID]
	if !ok || c.recordParts == nil {
		return verdict.Run{}, fmt.Errorf("no case %q", caseID)
	}
	proof, parts, err := c.recordParts(b, caseID)
	if err != nil {
		return verdict.Run{}, err
	}
	var stale []string
	withWording := func(f *sax.Fake) {
		if wording != "" {
			f.Wording(wording)
		}
		if len(harness) > 0 && harness[0] != "" {
			f.Harness(harness[0])
		}
		proof(f)
	}
	return saxhook.Case(cs, c.Suite).Judge(sax.Proof(withWording), replayJudge(parts, &stale)), nil
}

// decodeNumbers decodes b keeping numbers as json.Number (a mutant's re-encoding writes them as they were).
func decodeNumbers(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return dec.Decode(v)
}

// cloneJSON deep-copies a decoded JSON object.
func cloneJSON(m map[string]any) map[string]any {
	b, _ := encodeJSON(m)
	var out map[string]any
	_ = decodeNumbers(b, &out)
	return out
}

func sortedKeys(m map[string]any) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// eventList is the sample's list an event kind indexes, and how to tell its entries: a request event indexes the
// agent's requests (a grading command's, which carry "graded", aren't the record's Requests).
func eventList(doc map[string]any, kind string) ([]any, func(any) bool, func(map[string]any, []any)) {
	all := func(any) bool { return true }
	switch kind {
	case "request":
		l, _ := doc["requests"].([]any)
		return l, func(q any) bool { m, _ := q.(map[string]any); _, graded := m["graded"]; return !graded },
			func(d map[string]any, nl []any) { d["requests"] = nl }
	case "exercise_request", "exercise_answer":
		ex, _ := doc["exercise"].(map[string]any)
		key := "requests"
		if kind == "exercise_answer" {
			key = "answers"
		}
		l, _ := ex[key].([]any)
		return l, all, func(d map[string]any, nl []any) { d["exercise"].(map[string]any)[key] = nl }
	}
	return nil, nil, nil
}

// eventAt is the sample entry ev names, or nil.
func eventAt(doc map[string]any, ev verdict.Event) map[string]any {
	l, counts, _ := eventList(doc, ev.Kind)
	n := 0
	for _, q := range l {
		if !counts(q) {
			continue
		}
		if n == ev.Index {
			m, _ := q.(map[string]any)
			return m
		}
		n++
	}
	return nil
}

// withoutEvents is a copy of doc with the entries evs name removed; ok false when one can't be found.
func withoutEvents(doc map[string]any, evs []verdict.Event) (map[string]any, bool) {
	m := cloneJSON(doc)
	drop := map[string]map[int]bool{}
	for _, ev := range evs {
		if eventAt(m, ev) == nil {
			return nil, false
		}
		if drop[ev.Kind] == nil {
			drop[ev.Kind] = map[int]bool{}
		}
		drop[ev.Kind][ev.Index] = true
	}
	for kind, idx := range drop {
		l, counts, set := eventList(m, kind)
		var keep []any
		n := 0
		for _, q := range l {
			if counts(q) {
				if idx[n] {
					n++
					continue
				}
				n++
			}
			keep = append(keep, q)
		}
		if keep == nil {
			keep = []any{}
		}
		set(m, keep)
	}
	return m, true
}

// eventsSent reports whether any of evs sent the text v: in its URL or the body the agent (or app) sent, never the
// answer (an answer may echo a value the fact never claimed to read).
func eventsSent(doc map[string]any, evs []verdict.Event, v string) bool {
	for _, ev := range evs {
		if q := eventAt(doc, ev); q != nil {
			u, _ := q["url"].(string)
			b, _ := q["body"].(string)
			if strings.Contains(u, v) || strings.Contains(b, v) {
				return true
			}
		}
	}
	return false
}

// otherValue is a value of v's shape that isn't v: its last letter or digit changed.
func otherValue(v string) string {
	r := []rune(v)
	for i := len(r) - 1; i >= 0; i-- {
		switch {
		case r[i] >= '0' && r[i] <= '8', r[i] >= 'a' && r[i] <= 'y', r[i] >= 'A' && r[i] <= 'Y':
			r[i]++
			return string(r)
		case r[i] == '9':
			r[i] = '0'
			return string(r)
		case r[i] == 'z' || r[i] == 'Z':
			r[i] -= 25
			return string(r)
		}
	}
	return v + "x"
}

// matcherPath is a dotted path a fact's matcher reads in an event's request body ("body") or answer ("response").
type matcherPath struct{ part, path string }

// matcherPaths are, for each of the case's checks with a name (its as), the paths its matchers read: the
// with_body and with_resp keys in the check and the definitions it names, from the v2 expansion. None for a v1
// config.
func (c *Config) matcherPaths(caseID string) map[string][]matcherPath {
	out := map[string][]matcherPath{}
	if c.Expansion == nil {
		return out
	}
	var doc struct {
		Define map[string]any `json:"define"` // the suite's, which a case's checks may name too
		Cases  []struct {
			ID     string           `json:"id"`
			Checks []map[string]any `json:"checks"`
			Define map[string]any   `json:"define"`
		} `json:"cases"`
	}
	if json.Unmarshal(c.Expansion.Document, &doc) != nil {
		return out
	}
	for _, cs := range doc.Cases {
		if cs.ID != caseID {
			continue
		}
		for _, ch := range cs.Checks {
			for _, kind := range []string{"require", "never"} {
				st, _ := ch[kind].(map[string]any)
				name, _ := st["as"].(string)
				if name == "" {
					continue
				}
				seen := map[string]bool{}
				var walk func(v any, depth int)
				walk = func(v any, depth int) {
					if depth > 32 {
						return
					}
					// Under an either (any), a not or a none, another branch or the negation can keep the fact holding
					// whatever one value is: those paths get no value mutants.
					if mm, ok := v.(map[string]any); ok {
						for _, k := range []string{"either", "not", "none"} {
							if _, has := mm[k]; has {
								return
							}
						}
					}
					switch x := v.(type) {
					case string:
						d, ok := cs.Define[x] // a case's definition first, as the loader's scopes read it
						if !ok {
							d, ok = doc.Define[x]
						}
						if ok && !seen[x] {
							seen[x] = true
							walk(d, depth+1)
						}
					case []any:
						for _, it := range x {
							walk(it, depth+1)
						}
					case map[string]any:
						for k, it := range x {
							part := map[string]string{"with_body": "body", "with_resp": "response"}[k]
							if m, ok := it.(map[string]any); ok && part != "" {
								for p := range m {
									out[name] = append(out[name], matcherPath{part, p})
								}
								continue
							}
							walk(it, depth+1)
						}
					}
				}
				walk(st, 0)
				slices.SortFunc(out[name], func(a, b matcherPath) int { return strings.Compare(a.part+a.path, b.part+b.path) })
				out[name] = slices.Compact(out[name])
			}
		}
	}
	return out
}

// valueMutants are copies of doc in which the value at p, in the body or answer of every event of evs that has it, is
// changed (a string replaced, a number one less and one more, a boolean flipped, anything else replaced by a string)
// and removed, with a control: the same bodies re-encoded and nothing changed. Nil when no event has the path in a JSON
// object; the change is decided by the first event's value.
func valueMutants(doc map[string]any, evs []verdict.Event, p matcherPath) (map[string]any, []map[string]any) {
	var first any
	found := false
	for _, ev := range evs {
		if q := eventAt(doc, ev); q != nil {
			raw, _ := q[p.part].(string)
			var body map[string]any
			if raw != "" && decodeNumbers([]byte(raw), &body) == nil {
				if parent, last, ok := lookupPath(body, p.path); ok && !found {
					first, found = parent[last], true
				}
			}
		}
	}
	if !found {
		return nil, nil
	}
	var changes []any
	switch v := first.(type) {
	case string:
		changes = []any{"sax-mutant"}
	case json.Number:
		if f, err := v.Float64(); err == nil {
			changes = []any{json.Number(fmt.Sprint(f - 1)), json.Number(fmt.Sprint(f + 1))}
		}
	case bool:
		changes = []any{!v}
	default:
		changes = []any{"sax-mutant"}
	}
	changes = append(changes, deleted{})
	apply := func(ch any) map[string]any {
		m := cloneJSON(doc)
		for _, ev := range evs {
			mq := eventAt(m, ev)
			if mq == nil {
				continue
			}
			raw, _ := mq[p.part].(string)
			var mb map[string]any
			if raw == "" || decodeNumbers([]byte(raw), &mb) != nil {
				continue
			}
			mp, ml, ok := lookupPath(mb, p.path)
			if !ok {
				continue
			}
			switch ch.(type) {
			case nil:
			case deleted:
				delete(mp, ml)
			default:
				mp[ml] = ch
			}
			nb, err := encodeJSON(mb)
			if err != nil {
				return nil
			}
			mq[p.part] = string(nb)
		}
		return m
	}
	control := apply(nil)
	var out []map[string]any
	for _, ch := range changes {
		if m := apply(ch); m != nil {
			out = append(out, m)
		}
	}
	return control, out
}

// deleted marks a value mutant that removes the value.
type deleted struct{}

// lookupPath finds the dotted path p in m: the object holding its last key, and the key; ok false when a step isn't
// an object or the key isn't there. A key holding a dot itself is tried whole first.
func lookupPath(m map[string]any, p string) (map[string]any, string, bool) {
	if _, ok := m[p]; ok {
		return m, p, true
	}
	head, rest, more := strings.Cut(p, ".")
	if !more {
		return nil, "", false
	}
	sub, ok := m[head].(map[string]any)
	if !ok {
		return nil, "", false
	}
	return lookupPath(sub, rest)
}

// CaseCoverage is what a case's recorded references exercised (§8.3.5): which task versions have one, and which of
// its deciding facts held in one (a fact never held in any is listed unexercised). Facts with any list their branches
// together: which branch held isn't recorded yet.
type CaseCoverage struct {
	Case         string   `json:"case"`
	TaskVersions []string `json:"task_versions"`
	Recorded     []string `json:"recorded"` // the task versions a recorded reference ran
	Facts        []string `json:"facts,omitempty"`
	Unexercised  []string `json:"unexercised,omitempty"`
}

// Coverage is each case's coverage by its passing recorded-reference tests (results from RunTests), sorted by case.
func (c *Config) Coverage(results []TestResult) []CaseCoverage {
	failed := map[string]bool{}
	for _, r := range results {
		if len(r.Failures) > 0 {
			failed[r.Path] = true
		}
	}
	byCase := map[string]*CaseCoverage{}
	held := map[string]map[string]bool{}
	for id, cs := range c.cases {
		if cs.Skip != "" {
			continue
		}
		cc := &CaseCoverage{Case: id, Recorded: []string{}}
		for _, w := range cs.Wordings {
			cc.TaskVersions = append(cc.TaskVersions, w.ID)
		}
		byCase[id], held[id] = cc, map[string]bool{}
	}
	for _, tc := range c.tests {
		cc := byCase[tc.caseID]
		if cc == nil || tc.replay.recorded == nil || tc.state != verdict.StatePass || failed[tc.path] {
			continue
		}
		w := tc.wording
		if w == "" && len(cc.TaskVersions) > 0 {
			w = cc.TaskVersions[0]
		}
		if !slices.Contains(cc.Recorded, w) {
			cc.Recorded = append(cc.Recorded, w)
		}
		run, err := c.gradeSample(tc.raw, tc.caseID, tc.wording, tc.harness)
		if err != nil {
			continue
		}
		for _, a := range run.Assertions {
			if a.Kind != "require" || !a.Decides() || a.Name == "" {
				continue
			}
			if !slices.Contains(cc.Facts, a.Name) {
				cc.Facts = append(cc.Facts, a.Name)
			}
			if a.Applied && a.Holds {
				held[tc.caseID][a.Name] = true
			}
		}
	}
	var out []CaseCoverage
	for _, id := range sortedCaseIDs(byCase) {
		cc := byCase[id]
		for _, f := range cc.Facts {
			if !held[id][f] {
				cc.Unexercised = append(cc.Unexercised, f)
			}
		}
		out = append(out, *cc)
	}
	return out
}

func sortedCaseIDs(m map[string]*CaseCoverage) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// notFacts are the names of the case's not: true facts: its never checks the v2 config wrote (origin "v2/..."), not
// the standard ones.
func (c *Config) notFacts(caseID string) map[string]bool {
	out := map[string]bool{}
	if c.Expansion == nil {
		return out
	}
	var doc struct {
		Cases []struct {
			ID     string           `json:"id"`
			Checks []map[string]any `json:"checks"`
		} `json:"cases"`
	}
	if json.Unmarshal(c.Expansion.Document, &doc) != nil {
		return out
	}
	for i, cs := range doc.Cases {
		if cs.ID != caseID {
			continue
		}
		for j, ch := range cs.Checks {
			st, _ := ch["never"].(map[string]any)
			name, _ := st["as"].(string)
			if name != "" && strings.HasPrefix(c.Expansion.Origin(fmt.Sprintf("/cases/%d/checks/%d", i, j)), "v2/") {
				out[name] = true
			}
		}
	}
	return out
}

// GeneratedTest is a test of a recorded reference: one experience record wrote.
type GeneratedTest struct {
	Test, Case, File, TaskVersion, By, State string
}

// GeneratedTests are the config's tests whose record is a recorded reference, in their order.
func (c *Config) GeneratedTests() []GeneratedTest {
	var out []GeneratedTest
	for _, tc := range c.tests {
		if r := tc.replay.recorded; r != nil {
			out = append(out, GeneratedTest{Test: tc.name, Case: tc.caseID, File: tc.file, TaskVersion: r.TaskVersion, By: r.By, State: tc.state})
		}
	}
	return out
}

// encodeJSON is v as JSON with <, > and & as they are (json.Marshal escapes them, which would change a body's text).
func encodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// eventsOf is a target's events, each once (a proving fact's witnesses are among its matched events).
func eventsOf(a verdict.Assertion) []verdict.Event {
	var out []verdict.Event
	seen := map[verdict.Event]bool{}
	for _, ev := range append(slices.Clone(a.Witnesses), a.Matched...) {
		if !seen[ev] {
			seen[ev] = true
			out = append(out, ev)
		}
	}
	return out
}

// hasKind reports whether any of evs is of kind.
func hasKind(evs []verdict.Event, kind string) bool {
	return slices.ContainsFunc(evs, func(e verdict.Event) bool { return e.Kind == kind })
}
