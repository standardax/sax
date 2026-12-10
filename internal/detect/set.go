package detect

import (
	"regexp"
	"sort"
	"strings"
)

// Set is the detectors one piece of text runs through, in order, and what they spare. Exact values are replaced
// before a Set runs (internal/redact).
type Set struct {
	// Builtin is the built-in formats' detector (Builtin), Registered the suite's (Compile), and Slots the slot
	// detector; nil for none. Their spans are dropped when they overlap a marker sax emits or lie within a Keep value.
	Builtin, Registered, Slots Detector
	// Keep are values left alone: placeholders and substitutes. A span holding one and more besides is redacted
	// whole.
	Keep []string
	// NotSecrets spare a Builtin or Slots span whose whole text they match (CompileNotSecrets anchors them); a
	// registered format is never spared.
	NotSecrets []*regexp.Regexp
	// Kinds are the run's credential names: with format, slot and unrecognized, the marker kinds
	// protected from re-redaction.
	Kinds []string
}

// Tiers, which also rank a joined span's name: a loud candidate's first, so a joined span's marker agrees with its
// Finding.
const (
	tierLoud = iota
	tierBuiltin
	tierRegistered
	tierSlots
)

type tagged struct {
	Span
	tier, idx int
}

// Redact replaces every span Spans finds, and returns the loud findings.
func (s *Set) Redact(text string, at Position) (string, []Finding) {
	spans, fs := s.Spans(text, at)
	if len(spans) == 0 {
		return text, fs
	}
	var b strings.Builder
	last := 0
	for _, sp := range spans {
		b.WriteString(text[last:sp.Start])
		b.WriteString(sp.marker())
		last = sp.End
	}
	b.WriteString(text[last:])
	return b.String(), fs
}

// Spans are the secrets in text, left to right, none overlapping, and the loud findings. The merge: spans out of
// bounds are dropped; a Builtin, Registered or Slots span overlapping a protected marker, or within a Keep value, is
// dropped, as is a Builtin or Slots span NotSecrets match whole; a candidate known spans cover is dropped, and one
// whose uncovered bytes (or Check, when none is covered) pass Random at a Loud position is a Finding, its kind "slot/<n>" becoming
// "unrecognized/<n>"; overlapping spans join, named by the highest-ranked among them.
func (s *Set) Spans(text string, at Position) ([]Span, []Finding) {
	if s == nil {
		return nil, nil
	}
	var all []tagged
	add := func(tier int, d Detector) {
		if d == nil {
			return
		}
		for i, sp := range d.Detect(text, at) {
			if sp.Start < 0 || sp.End > len(text) || sp.Start >= sp.End {
				continue
			}
			all = append(all, tagged{sp, tier, i})
		}
	}
	add(tierBuiltin, s.Builtin)
	add(tierRegistered, s.Registered)
	add(tierSlots, s.Slots)
	if len(all) == 0 {
		return nil, nil
	}
	markers := s.protected(text)
	keeps := outermost(s.keeps(text))
	kept := all[:0]
	for _, t := range all {
		if overMarker(t.Start, t.End, markers) || withinAny(t.Start, t.End, keeps) {
			continue
		}
		if (t.tier == tierBuiltin || t.tier == tierSlots && !t.Known) && s.notSecret(text[t.Start:t.End]) {
			continue
		}
		kept = append(kept, t)
	}
	all = kept

	// Known coverage, touching spans joined.
	var known [][2]int
	for _, t := range all {
		if t.Known {
			known = append(known, [2]int{t.Start, t.End})
		}
	}
	known = union(known)
	var fs []Finding
	kept = all[:0]
	for _, t := range all {
		if !t.Known {
			rest := uncovered(text, t.Start, t.End, known)
			if rest == "" {
				continue
			}
			check := rest
			if t.Check != "" && len(rest) == t.End-t.Start {
				// Check stands for the whole candidate: one known spans cover in part reads its other bytes.
				check = t.Check
			}
			if at.Loud && Random(check) {
				// The candidate's own slot: a body's or form's member is a field.
				name, where := SlotName(at.Name), at.Where
				if n, ok := strings.CutPrefix(t.Kind, "slot/"); ok {
					name = SlotName(n)
				}
				if where == Body || where == Form {
					where = Field
				}
				fs = append(fs, Finding{Where: where, Name: name, Host: at.Host, Length: len(check), Classes: Classes(check)})
				t.Kind = "unrecognized/" + name
				t.tier = tierLoud
			}
		}
		kept = append(kept, t)
	}
	all = kept

	sort.SliceStable(all, func(i, j int) bool { return all[i].Start < all[j].Start })
	var out []Span
	for i := 0; i < len(all); {
		cur, best := all[i], all[i]
		j := i + 1
		for ; j < len(all) && all[j].Start < cur.End; j++ {
			n := all[j]
			cur.End = max(cur.End, n.End)
			cur.Known = cur.Known || n.Known
			if before(n, best) {
				best = n
			}
		}
		out = append(out, Span{Start: cur.Start, End: cur.End, Kind: best.Kind, Known: cur.Known})
		i = j
	}
	return out, fs
}

var slotNameRE = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// SlotName is a slot's name as a marker and a Finding hold it: normalized, and "value" unless it's 1 to 64 lower-case
// letters, digits, "_" or "-" and doesn't look random (Random), so a name that is itself a token, or holds a space
// or a bracket, never reaches the record and every marker stays protected.
func SlotName(name string) string {
	if n := Normalize(name); slotNameRE.MatchString(n) && !Random(name) {
		return n
	}
	return "value"
}

// before reports whether a ranks before b: by tier, then the span's order.
func before(a, b tagged) bool {
	if a.tier != b.tier {
		return a.tier < b.tier
	}
	return a.idx < b.idx
}

// protected are the markers in text whose kind is the run's: Redacted, and "[redacted <kind>/<name>]" with a kind
// from Kinds or format, slot, unrecognized.
// Each is [start, end, name start, name end): a marker with no name has an empty name.
func (s *Set) protected(text string) [][4]int {
	if !strings.Contains(text, "[redacted") {
		return nil
	}
	var out [][4]int
	for _, m := range markerRE.FindAllStringSubmatchIndex(text, -1) {
		if m[2] < 0 {
			out = append(out, [4]int{m[0], m[1], m[1], m[1]})
			continue
		}
		mark := [4]int{m[0], m[1], m[4], m[5]}
		kind := text[m[2]:m[3]]
		if DetectorKind(kind) {
			out = append(out, mark)
			continue
		}
		for _, k := range s.Kinds {
			if k == kind {
				out = append(out, mark)
				break
			}
		}
	}
	return out
}

// overMarker reports whether [a, b) overlaps a protected marker without lying wholly within its
// name: a marker sax emits never names a secret of a known shape, so text shaped like one that
// only looks like a marker's name ("[redacted slot/<a real key>]") is still redacted. marks are
// sorted and disjoint (one regular expression's matches), each name within its marker, and a < b:
// so the first marker ending past a decides, found by a search.
func overMarker(a, b int, marks [][4]int) bool {
	i := sort.Search(len(marks), func(i int) bool { return marks[i][1] > a })
	if i == len(marks) || marks[i][0] >= b {
		return false
	}
	m := marks[i]
	// Within this marker's name, [a, b) ends before the next marker starts.
	return !(m[2] <= a && b <= m[3])
}

// keeps are the occurrences of Keep values in text, overlapping ones included.
func (s *Set) keeps(text string) [][2]int {
	var out [][2]int
	for _, k := range s.Keep {
		if len(k) < MinLen {
			continue
		}
		for i := 0; i <= len(text)-len(k); {
			j := strings.Index(text[i:], k)
			if j < 0 {
				break
			}
			out = append(out, [2]int{i + j, i + j + len(k)})
			i += j + 1
		}
	}
	return out
}

func (s *Set) notSecret(v string) bool {
	for _, re := range s.NotSecrets {
		if re != nil && re.MatchString(v) {
			return true
		}
	}
	return false
}

// outermost are the ranges rs not within another, sorted: their starts and ends both rise. rs is
// sorted in place.
func outermost(rs [][2]int) [][2]int {
	sort.Slice(rs, func(i, j int) bool {
		if rs[i][0] != rs[j][0] {
			return rs[i][0] < rs[j][0]
		}
		return rs[i][1] > rs[j][1]
	})
	var out [][2]int
	for _, r := range rs {
		if len(out) > 0 && r[1] <= out[len(out)-1][1] {
			continue
		}
		out = append(out, r)
	}
	return out
}

// withinAny reports whether [a, b) lies within one of rs, which outermost returned: the last range
// starting at or before a reaches furthest of those that do.
func withinAny(a, b int, rs [][2]int) bool {
	i := sort.Search(len(rs), func(i int) bool { return rs[i][0] > a }) - 1
	return i >= 0 && b <= rs[i][1]
}

// union joins overlapping and touching ranges, sorted.
func union(rs [][2]int) [][2]int {
	if len(rs) == 0 {
		return nil
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i][0] < rs[j][0] })
	out := [][2]int{rs[0]}
	for _, r := range rs[1:] {
		last := &out[len(out)-1]
		if r[0] <= last[1] {
			last[1] = max(last[1], r[1])
			continue
		}
		out = append(out, r)
	}
	return out
}

// uncovered is text[a:b] without the bytes the sorted, disjoint ranges cover; the first range
// ending past a is found by a search.
func uncovered(text string, a, b int, cover [][2]int) string {
	i := sort.Search(len(cover), func(i int) bool { return cover[i][1] > a })
	if i == len(cover) || cover[i][0] >= b {
		return text[a:b]
	}
	var sb strings.Builder
	pos := a
	for ; i < len(cover) && cover[i][0] < b; i++ {
		if c := cover[i]; c[0] > pos {
			sb.WriteString(text[pos:c[0]])
		}
		pos = max(pos, cover[i][1])
	}
	if pos < b {
		sb.WriteString(text[pos:b])
	}
	return sb.String()
}

// DetectorKind reports whether kind is a marker kind sax's own detectors and the proxy use ("[redacted <kind>/…]"):
// format, slot, unrecognized. A credential's markers take its name as their kind, so no credential may be
// named one.
func DetectorKind(kind string) bool {
	switch kind {
	case "format", "slot", "unrecognized":
		return true
	}
	return false
}
