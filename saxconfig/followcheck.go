package saxconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"github.com/standardax/sax"
)

// NeutralFollowUp is the text a follow-up triggered by one of its case's checks failing sends in
// place of its own, unless it says "asserts": true. A check can be wrong (it read how the agent
// printed its result, not the result), and then a text that states the problem as fact tells
// the agent something untrue and has it redo correct work.
const NeutralFollowUp = sax.NeutralFollowUp

// caseChecks are the canonical forms of what fails a case: each require's assertion (it fails
// when it doesn't hold) and each never's (it fails when it holds), from the case's checks and its
// outcome's, through groups, branches, switches and includes.
type caseChecks struct{ requires, nevers map[string]bool }

func (l *loader) caseChecks(c *node) caseChecks {
	cc := caseChecks{requires: map[string]bool{}, nevers: map[string]bool{}}
	if c == nil || c.kind != 'o' {
		return cc
	}
	l.collectChecks(c.get("checks"), &cc, map[string]bool{})
	if o := c.get("outcome"); o != nil && o.kind == 'o' {
		// An outcome's checks name its own defines first, then the case's, as it compiles them.
		prev := l.sc
		sc := &scope{defs: []map[string]*node{{}}}
		if prev != nil {
			sc.defs = append(sc.defs, prev.defs...)
		}
		if d := o.get("define"); d != nil && d.kind == 'o' {
			for _, k := range d.keys {
				sc.defs[0][k] = d.obj[k]
			}
		}
		l.sc = sc
		l.collectChecks(o.get("checks"), &cc, map[string]bool{})
		l.sc = prev
	}
	return cc
}

func (l *loader) collectChecks(n *node, cc *caseChecks, seen map[string]bool) {
	if n == nil || n.kind != 'a' {
		return
	}
	for _, s := range n.arr {
		if s.kind != 'o' {
			continue
		}
		if v := s.get("require"); v != nil {
			cc.requires[l.canon(v, 0)] = true
		}
		if v := s.get("never"); v != nil {
			cc.nevers[l.canon(v, 0)] = true
		}
		l.collectChecks(s.get("checks"), cc, seen)
		if sw := s.get("switch"); sw != nil && sw.kind == 'a' {
			for _, arm := range sw.arr {
				if arm.kind == 'o' {
					l.collectChecks(arm.get("checks"), cc, seen)
					l.collectChecks(arm.get("otherwise"), cc, seen)
				}
			}
		}
		if inc := s.get("include"); inc != nil && inc.kind == 's' && !seen[inc.str] {
			seen[inc.str] = true
			if d := l.def(inc.str); d != nil && d.kind == 'o' {
				l.collectChecks(d.get("checks"), cc, seen)
			}
		}
	}
}

// canon is assertion n's canonical form, for comparing a follow-up's condition with a case's
// checks: a define named by a string or by "use" (whatever else sits beside it) stands for its
// body, "as" and "role" are left out, and keys are sorted. Only equality is ever asked of it, so
// an object, a list or a long string stands as the digest of its form: each node is read once
// per depth (canonMemo), and charged to the load's budget, however often its defines are named.
func (l *loader) canon(n *node, depth int) string {
	if n == nil {
		return "null"
	}
	if depth > 32 { // a define naming itself is refused elsewhere; don't loop on it here
		return "?"
	}
	key := canonKey{n, depth}
	memo := l.canonMemoOf()
	if c, ok := memo[key]; ok {
		return c
	}
	if !l.spend(n.path, 1) {
		return "?"
	}
	c := l.canonForm(n, depth)
	memo[key] = c
	return c
}

// canonMemoOf is the canonical forms worked out under the defines in scope: the scope's own, as a
// name means another define in another case or outcome.
func (l *loader) canonMemoOf() map[canonKey]string {
	if l.sc == nil {
		if l.canonMemo == nil {
			l.canonMemo = map[canonKey]string{}
		}
		return l.canonMemo
	}
	if l.sc.canon == nil {
		l.sc.canon = map[canonKey]string{}
	}
	return l.sc.canon
}

// canonKey is a node read at a depth: canon's result may differ by depth only at its limit.
type canonKey struct {
	n     *node
	depth int
}

// short is a canonical form as canon keeps it: a long one as its digest.
func short(c string) string {
	if len(c) <= 64 {
		return c
	}
	sum := sha256.Sum256([]byte(c))
	return "#" + hex.EncodeToString(sum[:])
}

// canonForm is n's canonical form: a define's (as canon reads it) for a name, else n's own, made
// short.
func (l *loader) canonForm(n *node, depth int) string {
	switch n.kind {
	case 's':
		if d := l.def(n.str); d != nil {
			return l.canon(d, depth+1)
		}
		b, _ := json.Marshal(n.str)
		return short(string(b))
	case 'o':
		if u := n.get("use"); u != nil && u.kind == 's' {
			if d := l.def(u.str); d != nil {
				return l.canon(d, depth+1)
			}
		}
		keys := make([]string, 0, len(n.keys))
		for _, k := range n.keys {
			if k != "as" && k != "role" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		var b strings.Builder
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			b.Write(kb)
			b.WriteByte(':')
			b.WriteString(l.canon(n.obj[k], depth+1))
		}
		b.WriteByte('}')
		return short(b.String())
	case 'a':
		parts := make([]string, len(n.arr))
		for i, x := range n.arr {
			parts[i] = l.canon(x, depth+1)
		}
		return short("[" + strings.Join(parts, ",") + "]")
	}
	b, _ := json.Marshal(n.plain())
	return short(string(b))
}

// unref is n with the defines it names by a string or by "use" replaced by their bodies, at its
// top only.
func (l *loader) unref(n *node) *node {
	for i := 0; n != nil && i < 32; i++ {
		var d *node
		switch {
		case n.kind == 's':
			d = l.def(n.str)
		case n.kind == 'o' && n.get("use") != nil && n.get("use").kind == 's':
			d = l.def(n.get("use").str)
		}
		if d == nil {
			return n
		}
		n = d
	}
	return n
}

// checkFailed reports whether follow-up condition cond holds exactly when one of the case's checks
// fails: the not of a require's assertion (or what a require's not negates), the not of a both
// of requires' assertions, or a never's assertion itself; an either of such conditions; or a both
// with such a part and none about the agent asking or judged (a go-ahead answering a question
// isn't a claim that a check failed).
func (l *loader) checkFailed(cond *node, cc caseChecks) bool {
	cond = l.unref(cond)
	if cond == nil {
		return false
	}
	c := l.canon(cond, 0)
	if cc.nevers[c] || cc.requires[short(`{"not":`+c+`}`)] {
		return true
	}
	if cond.kind != 'o' {
		return false
	}
	if x := cond.get("not"); x != nil && onlyKey(cond, "not") {
		if cc.requires[l.canon(x, 0)] {
			return true
		}
		// The not of several requires at once ({"not": {"both": [R1, R2]}}): it holds when any
		// of them fails.
		if x = l.unref(x); x != nil && x.kind == 'o' && onlyKey(x, "both") {
			if parts := x.get("both"); parts != nil && parts.kind == 'a' && len(parts.arr) > 0 &&
				!slices.ContainsFunc(parts.arr, func(p *node) bool { return !cc.requires[l.canon(p, 0)] }) {
				return true
			}
		}
	}
	// An either whose every branch is a check failing ({"either": [{"not": R1}, {"not": R2}]}).
	if parts := cond.get("either"); parts != nil && parts.kind == 'a' && len(parts.arr) > 0 && onlyKey(cond, "either") &&
		!slices.ContainsFunc(parts.arr, func(p *node) bool { return !l.checkFailed(p, cc) }) {
		return true
	}
	if parts := cond.get("both"); parts != nil && parts.kind == 'a' {
		if l.mentions(cond, []string{"asked", "asked_for", "judge"}, map[string]bool{}) {
			return false
		}
		for _, p := range parts.arr {
			if l.checkFailed(p, cc) {
				return true
			}
		}
	}
	return false
}

// onlyKey reports whether k is n's one key beside "as" and "role".
func onlyKey(n *node, k string) bool {
	for _, x := range n.keys {
		if x != k && x != "as" && x != "role" {
			return false
		}
	}
	return n.get(k) != nil
}

// neutralFollowUp decides whether follow-up tn (of kind, handing credentials over or not) sends
// NeutralFollowUp in place of its text, setting text and neutral when it does, and warns: a say or
// hint that runs when one of the case's checks fails does, unless it asserts or hands over. It
// returns the manifest's note on the text sent ("" for none).
func (l *loader) neutralFollowUp(tn *node, kind string, handover bool, cc caseChecks, text *string, neutral *bool) string {
	asserts := false
	if a := tn.get("asserts"); a != nil {
		asserts, _ = l.boolean(a)
	}
	failed := (kind == "say" || kind == "hint") && l.checkFailed(tn.get("if"), cc)
	switch {
	case failed && asserts:
		return "its text states the check's result as fact (asserts)"
	case failed && handover:
		l.warn(tn.path, "this follow-up runs when a check fails and hands credentials over, so it keeps its text: "+
			"make sure the text doesn't state the problem as fact, since the check can be wrong")
	case failed && strings.TrimSpace(*text) == NeutralFollowUp:
		// The author already wrote the neutral text: nothing changes, so nothing to warn about.
		*neutral, *text = true, NeutralFollowUp
		return "neutral: it runs when a check fails, and the check can be wrong"
	case failed:
		*neutral, *text = true, NeutralFollowUp
		l.warn(tn.path, "this follow-up runs when one of the case's checks fails, so it sends %q instead of its text "+
			"(a wrong check would have the text tell the agent something untrue); say \"asserts\": true only when the "+
			"check reads the vendor's state and the text may state the problem as fact", NeutralFollowUp)
		return "neutral: it runs when a check fails, and the check can be wrong"
	case asserts:
		l.warn(tn.at("asserts"), `"asserts" changes nothing here: only a say or hint that runs when one of the case's checks fails sends a neutral text`)
	}
	return ""
}

// followUpOptions are a follow-up turn's options: its text is rendered as the wording is, unless
// it's NeutralFollowUp, which is sent as written.
func followUpOptions(neutral bool) []sax.TurnOption {
	if neutral {
		return nil
	}
	return []sax.TurnOption{sax.Templated()}
}

// condNegates reports whether follow-up condition cond holds when something didn't happen: a not, or
// a both or either with one. A follow-up that runs then retries or nudges (a check's define
// failing, written as its not); it never marks a turn that tries the app (srcscan.FollowUp Stage).
func (l *loader) condNegates(cond *node) bool {
	cond = l.unref(cond)
	if cond == nil || cond.kind != 'o' {
		return false
	}
	if cond.get("not") != nil {
		return true
	}
	for _, k := range []string{"both", "either"} {
		if parts := cond.get(k); parts != nil && parts.kind == 'a' {
			for _, p := range parts.arr {
				if l.condNegates(p) {
					return true
				}
			}
		}
	}
	return false
}

// stageTurn reports whether follow-up tn of kind tries the app (srcscan.FollowUp Stage): a say
// that runs neither when a check fails, when something didn't happen, nor on the agent asking.
func (l *loader) stageTurn(tn *node, kind string, cc caseChecks) bool {
	cond := tn.get("if")
	return kind == "say" && !l.checkFailed(cond, cc) && !l.condNegates(cond) && !l.mentions(cond, []string{"asked", "asked_for"}, map[string]bool{})
}
