package sax

import (
	"fmt"
	"math/rand"
	"runtime/metrics"
	"strings"
	"testing"
)

func allocatedBytes() uint64 {
	s := []metrics.Sample{{Name: "/gc/heap/allocs:bytes"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}

// formatBound is never below what fmt writes, for the verbs, flags, widths, precisions and arg
// indexes a format may hold, and for every kind of value a Format arg can be.
func TestFormatBoundIsAnUpperBound(t *testing.T) {
	zeros := make([]any, 200)
	maps := make([]any, 200)
	for i := range zeros {
		zeros[i], maps[i] = 0.0, map[string]any{}
	}
	nested := map[string]any{"a": []any{map[string]any{"b": "\x00\xff☺"}, 1e308, true, nil}}
	for _, c := range []struct {
		format string
		args   []any
	}{
		{"%f", []any{1e308}},
		{"%.999f", []any{-1e308}},
		{"%999d", []any{zeros}},
		{"%.999f", []any{zeros}},
		{"%#v", []any{maps}},
		{"%v", []any{maps}},
		{"%s", []any{maps}},
		{"%d", []any{maps, nested, "x"}},
		{"%[99]s%s%[1]s", []any{"abcdef"}},
		{"%1%% #x", []any{"abcdef"}},
		{"% #x", []any{"\x00\x01abc"}},
		{"%+q", []any{"☺\U0001F600é"}},
		{"%q", []any{"\x00\x01\x02\xff"}},
		{"%#v", []any{nested}},
		{"% #X", []any{nested}},
		{"%999.999e", []any{int64(-1)}},
		{"%T %p %c %U", []any{"a", 1.0, int64(9), true}},
		{"", []any{nested, maps}},
		{"%*s%*s%*s%*s%*s", []any{1e6, "a", 1e6, "a", 1e6, "a", 1e6, "a", 1e6, "a"}},
		{"%.*f", []any{int64(999), 1e308}},
	} {
		got := len(fmt.Sprintf(c.format, c.args...))
		if b := formatBound(c.format, c.args); b < got {
			t.Errorf("Sprintf(%q) writes %d bytes, bound %d", c.format, got, b)
		}
	}
	// Random formats over every verb and flag, with indexes, widths and precisions.
	rng := rand.New(rand.NewSource(1))
	verbs := []string{"v", "+v", "#v", "s", "q", "+q", "#q", "x", "X", " x", "# x", "% #X", "d", "f", "e", "g", "b", "o", "c", "U", "t", "T", "p", "%", "!", ""}
	vals := []any{"", "ab\x00\xff☺", 1e308, -1.5, int64(-9), true, nil, zeros[:5], maps[:5], nested}
	for i := 0; i < 20000; i++ {
		var sb strings.Builder
		for j := rng.Intn(4); j >= 0; j-- {
			sb.WriteString("%")
			if rng.Intn(3) == 0 {
				fmt.Fprintf(&sb, "[%d]", rng.Intn(4))
			}
			if rng.Intn(2) == 0 {
				fmt.Fprintf(&sb, "%d", rng.Intn(1000))
			}
			if rng.Intn(2) == 0 {
				fmt.Fprintf(&sb, ".%d", rng.Intn(1000))
			}
			sb.WriteString(verbs[rng.Intn(len(verbs))])
		}
		args := make([]any, rng.Intn(4))
		for k := range args {
			args[k] = vals[rng.Intn(len(vals))]
		}
		f := sb.String()
		if got, b := len(fmt.Sprintf(f, args...)), formatBound(f, args); b < got {
			t.Fatalf("Sprintf(%q, %v) writes %d bytes, bound %d", f, args, got, b)
		}
	}
}

// A Format of a Format of ... of %x doubles its text at every level: past maxValueText it isn't
// built, so thirty levels allocate megabytes, not gigabytes, and prove nothing.
func TestFormatNestingBounded(t *testing.T) {
	a0 := allocatedBytes()
	v := Format("%s", "a")
	for range 40 {
		v = Format("%x", v)
	}
	if a := allocatedBytes() - a0; a > 64<<20 {
		t.Fatalf("allocated %d MiB", a>>20)
	}
	if v.ok || !v.noProof || !strings.Contains(v.Describe(), "not built") {
		t.Fatalf("got %+v", v)
	}
	// Under the limit, Format is fmt.Sprintf.
	if got := Format("%x-%s", "ab", 3.0); !got.ok || got.v != "6162-%!s(int64=3)" {
		t.Fatalf("got %v %q", got.ok, got.v)
	}
}

// Join builds no more than maxValueText of text either.
func TestJoinBounded(t *testing.T) {
	big := strings.Repeat("a", 1<<20)
	v := Join(big, big, big, big, big)
	if v.ok || !v.noProof {
		t.Fatalf("got ok=%v noProof=%v", v.ok, v.noProof)
	}
	if v := Join(big, "b"); !v.ok || len(v.v.(string)) != 1<<20+1 {
		t.Fatal("a Join under the limit is built")
	}
}

// formatKeeps reads which args a format writes whole in one fmt call, whatever its count of %.
func TestFormatKeeps(t *testing.T) {
	for _, c := range []struct {
		format string
		n      int
		want   []int
	}{
		{"%s-%v", 2, []int{0, 1}},
		{"%q %s", 2, []int{1}},
		{"%.3s%s", 2, []int{1}},
		{"%[2]s", 2, []int{1}},
		{"%[3]s", 3, []int{2}},
		{"%s", 2, []int{0}},
		{"%d%x", 2, nil},
	} {
		got := formatKeeps(c.format, c.n)
		if len(got) != len(c.want) {
			t.Errorf("%q: got %v, want %v", c.format, got, c.want)
			continue
		}
		for _, i := range c.want {
			if !got[i] {
				t.Errorf("%q: got %v, want %v", c.format, got, c.want)
			}
		}
	}
	a0 := allocatedBytes()
	formatKeeps(strings.Repeat("%%", 20000)+"%s", 1)
	if a := allocatedBytes() - a0; a > 16<<20 {
		t.Fatalf("a long format allocated %d MiB", a>>20)
	}
}
