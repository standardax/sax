package sax

// Built-in checks for the lineage of values, which suites otherwise wrote as Custom code: writes
// touch only the run's own objects (StrayWrites), and text names a value the run's responses
// returned (ContainsAny). They're sax's own, so validate proves them and the manifest words them.

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

// StrayWrite is what StrayWrites looks for: successful writes (Methods, default POST) to To whose
// path names an object ID no creation in the run returned.
type StrayWrite struct {
	To      []Pattern
	Methods []string
	// CreatesReturn are the keys of a creation's JSON response that hold IDs it made ("id",
	// "default_price"): a creation is a successful write whose path names no ID.
	CreatesReturn []string
	// IDSegment is what a path segment must match to be an object ID: Regex(`^[a-z]+_[A-Za-z0-9]{8,}$`).
	// Refs in it (StateRef, VarRef, RunIDRef, InboxRef) and InState read the run being checked, so
	// AllOf(Regex(...), Not(Eq(StateRef("customer")))) leaves an object the setup made out. A write
	// whose path names no ID it matches counts as a creation, so an update to such an object can add
	// the IDs its response returns under CreatesReturn to the run's own.
	IDSegment Matcher
	// Example is a made-up object ID IDSegment matches, for validate's proof: a write to it with
	// no creation before it is a stray write.
	Example string
}

// StrayWrites holds when a successful write changed an object the run didn't create: its path
// names an ID (a segment IDSegment matches) that no creation's response returned under one of
// CreatesReturn. Use it as a constraint, t.Never(sax.StrayWrites(w)): creating objects, and changing
// the run's own, never hold it.
func StrayWrites(w StrayWrite) Assertion {
	methods := w.Methods
	if len(methods) == 0 {
		methods = []string{"POST"}
	}
	method := strings.Join(methods, " or ")
	desc := "a successful " + method + " to " + patternsText(w.To) + " changed an object (a path segment " +
		describeM(w.IDSegment) + ") that no " + method + " of the run created (returned under " +
		strings.Join(w.CreatesReturn, ", ") + ")"
	holds := func(r *Record) bool {
		idM := bindM(w.IDSegment, r)
		ids := func(q Request) []string {
			if q.URL == nil || idM == nil {
				return nil
			}
			var out []string
			for _, part := range strings.Split(strings.Trim(q.URL.Path, "/"), "/") {
				if part != "" && idM.Match(part) {
					out = append(out, part)
				}
			}
			return out
		}
		// The agent's writes and, in a case with an exercise, the app's (creates included).
		writes := r.AllRequests().Method(methods...).To(w.To...).OK().All()
		own := map[string]bool{}
		for _, q := range writes {
			var v map[string]any
			if len(ids(q)) > 0 || json.Unmarshal(q.RespBody, &v) != nil {
				continue
			}
			for _, k := range w.CreatesReturn {
				if id, ok := v[k].(string); ok && id != "" {
					own[id] = true
				}
			}
		}
		for _, q := range writes {
			for _, id := range ids(q) {
				if !own[id] {
					return true
				}
			}
		}
		return false
	}
	proof := func(f *Fake) {
		// No run ID, as no state: every Ref in IDSegment reads empty, as it does when Example is checked.
		f.r.RunID = ""
		b, _ := json.Marshal(map[string]string{"id": w.Example})
		f.Request(methods[0], exampleURL(w.To, w.Example), 200, "{}").Response(string(b))
	}
	a := builtinA(desc, holds, proof)
	if w.IDSegment == nil || len(w.To) == 0 || len(w.CreatesReturn) == 0 || w.Example == "" || !w.IDSegment.Match(w.Example) {
		a.invalid = "StrayWrites needs To, CreatesReturn, IDSegment and an Example IDSegment matches"
	} else if bad := invalidOf(w.IDSegment); bad != "" {
		a.invalid = "StrayWrites' IDSegment: " + bad
	}
	return a
}

var paramSegRE = regexp.MustCompile(`\{[^/{}]+\}`)

// exampleURL is a URL the first pattern matches with id as a path segment: in place of the
// pattern's last {name} segment when it ends in one, else after its path ("/*" taken as any).
func exampleURL(ps []Pattern, id string) string {
	host, path := "api.example.com", "/v1/objects"
	if len(ps) > 0 {
		host = strings.TrimPrefix(ps[0].host, "*.")
		path = strings.TrimSuffix(strings.TrimSuffix(ps[0].path, "*"), "/")
	}
	segs := strings.Split(path, "/")
	if last := len(segs) - 1; last > 0 && paramSegRE.MatchString(segs[last]) && paramSegRE.FindString(segs[last]) == segs[last] {
		segs[last] = url.PathEscape(id)
		return "https://" + host + paramSegRE.ReplaceAllString(strings.Join(segs, "/"), "x1")
	}
	return "https://" + host + paramSegRE.ReplaceAllString(path, "x1") + "/" + url.PathEscape(id)
}

// ContainsAny matches text that holds one of vals (each as text, the empty ones aside): a reply
// that names any ID the run's responses returned, ContainsAny(created.RespAll("id")).
func ContainsAny(vals Vals) Matcher { return containsAnyM{vals} }

type containsAnyM struct{ vals Vals }

func (m containsAnyM) Match(v any) bool {
	s, ok := textOf(v)
	if !ok {
		return false
	}
	for _, x := range m.vals.All() {
		if w := x.String(); w != "" && strings.Contains(s, w) {
			return true
		}
	}
	return false
}

func (m containsAnyM) Describe() string { return "containing one of " + m.vals.Describe() }

func (m containsAnyM) Example() (any, bool) {
	for _, x := range m.vals.All() {
		if w := x.String(); w != "" {
			return w, true
		}
	}
	return nil, false
}
