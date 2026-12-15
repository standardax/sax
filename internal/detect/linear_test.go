package detect

import (
	"math/rand/v2"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

// Spans' time grows (nearly) linearly with the number of candidates, markers and spared values: each candidate is
// checked against the markers, the Keep values' occurrences and the known spans by a search, not a walk over all of
// them. The test compares the fastest times for n and 32n repetitions, interleaved so a busy machine slows both, with
// the garbage collector off while it times: n log n work takes about 32 to 45 times as long, quadratic work about
// 1,000 times. The bound leaves room on both sides for a loaded machine and the race detector.
func TestSpansTimeIsLinear(t *testing.T) {
	const spare, spare2 = "spare-value-0123456789", "value-0123456789-also"
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	k := lit{v: "KEYKEYKEY1", kind: "format/k", known: true}
	for name, c := range map[string]struct {
		set  *Set
		unit string
	}{
		"markers":       {&Set{Builtin: k}, "[redacted] KEYKEYKEY1 "},
		"named markers": {&Set{Builtin: k}, "[redacted format/x] KEYKEYKEY1 "},
		"spared values": {&Set{Builtin: k, Keep: []string{spare, spare2}}, "spare-value-0123456789-also KEYKEYKEY1 "},
		"assignments":   {&Set{Builtin: Builtin()}, "PGPASSWORD=a!PGPASSWORD=xxxx!"},
		"known spans": {
			&Set{Builtin: lit{v: "KNOWNKNOWN", kind: "format/k", known: true}, Slots: lit{v: "UNKNOWN123", kind: "slot/x"}},
			"KNOWNKNOWN UNKNOWN123 ",
		},
	} {
		small, large := strings.Repeat(c.unit, 1000), strings.Repeat(c.unit, 32000)
		c.set.Spans(small, Position{}) // warm up
		ts, tl := time.Duration(1<<63-1), time.Duration(1<<63-1)
		for range 5 {
			ts = min(ts, timeSpans(c.set, small))
			tl = min(tl, timeSpans(c.set, large))
			runtime.GC()
		}
		ratio := float64(tl) / float64(max(ts, 10*time.Microsecond))
		t.Logf("%s: %d bytes in %v, %d bytes in %v (×%.1f)", name, len(small), ts, len(large), tl, ratio)
		if ratio > 200 {
			t.Errorf("%s: 32 times the input took %.1f times as long (%v, then %v): not linear", name, ratio, ts, tl)
		}
	}
}

func timeSpans(s *Set, text string) time.Duration {
	start := time.Now()
	s.Spans(text, Position{})
	return time.Since(start)
}

// The searches in overMarker, withinAny and uncovered agree with walks over every range, on random ranges that
// keep each one's preconditions.
func TestSpanSearchesAgreeWithWalks(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	text := strings.Repeat("abcdefghij", 20)
	for range 2000 {
		// Sorted, disjoint markers, each name within its marker (possibly empty).
		var marks [][4]int
		for pos := r.IntN(8); pos < len(text)-4; {
			end := pos + 1 + r.IntN(12)
			if end > len(text) {
				break
			}
			ns := pos + r.IntN(end-pos+1)
			ne := ns + r.IntN(end-ns+1)
			marks = append(marks, [4]int{pos, end, ns, ne})
			pos = end + r.IntN(10)
		}
		var keeps [][2]int
		for range r.IntN(12) {
			a := r.IntN(len(text))
			keeps = append(keeps, [2]int{a, a + 1 + r.IntN(min(20, len(text)-a))})
		}
		var cover [][2]int
		for range r.IntN(12) {
			a := r.IntN(len(text))
			cover = append(cover, [2]int{a, a + 1 + r.IntN(min(20, len(text)-a))})
		}
		cover = union(cover)
		outer := outermost(append([][2]int(nil), keeps...))
		for range 50 {
			a := r.IntN(len(text))
			b := a + 1 + r.IntN(min(30, len(text)-a))
			if got, want := overMarker(a, b, marks), walkOverMarker(a, b, marks); got != want {
				t.Fatalf("overMarker(%d, %d, %v) = %v, the walk says %v", a, b, marks, got, want)
			}
			if got, want := withinAny(a, b, outer), walkWithinAny(a, b, keeps); got != want {
				t.Fatalf("withinAny(%d, %d, %v) = %v, the walk says %v", a, b, keeps, got, want)
			}
			if got, want := uncovered(text, a, b, cover), walkUncovered(text, a, b, cover); got != want {
				t.Fatalf("uncovered(%d, %d, %v) = %q, the walk says %q", a, b, cover, got, want)
			}
		}
	}
}

func walkOverMarker(a, b int, marks [][4]int) bool {
	for _, m := range marks {
		if a < m[1] && m[0] < b && !(m[2] <= a && b <= m[3]) {
			return true
		}
	}
	return false
}

func walkWithinAny(a, b int, rs [][2]int) bool {
	for _, r := range rs {
		if r[0] <= a && b <= r[1] {
			return true
		}
	}
	return false
}

func walkUncovered(text string, a, b int, cover [][2]int) string {
	var sb strings.Builder
	pos := a
	for _, c := range cover {
		if c[1] <= pos || c[0] >= b {
			continue
		}
		if c[0] > pos {
			sb.WriteString(text[pos:c[0]])
		}
		pos = max(pos, c[1])
	}
	if pos < b {
		sb.WriteString(text[pos:b])
	}
	return sb.String()
}
