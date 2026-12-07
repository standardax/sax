package textfmt

import (
	"bytes"
	"strings"
	"testing"
)

func TestWidthAndPad(t *testing.T) {
	for _, c := range []struct {
		s string
		w int
	}{{"✅ 3/3", 6}, {"❌", 2}, {"?", 1}, {"·", 1}, {"–", 1}, {"☐", 1}, {"é", 1}, {"日本", 4}} {
		if got := Width(c.s); got != c.w {
			t.Errorf("Width(%q) = %d, want %d", c.s, got, c.w)
		}
	}
	if got := Mark("?"); got != "? " {
		t.Errorf("Mark(?) = %q", got)
	}
	if got := Mark("✅"); got != "✅" {
		t.Errorf("Mark(✅) = %q", got)
	}
}

func TestKN(t *testing.T) {
	g := For(false)
	for _, c := range []struct {
		k, n int
		want string
	}{{3, 3, "✅ 3/3"}, {1, 3, "❌ 1/3"}, {0, 0, "–"}} {
		if got := KN(g, c.k, c.n); got != c.want {
			t.Errorf("KN(%d, %d) = %q, want %q", c.k, c.n, got, c.want)
		}
	}
	if got := KN(For(true), 1, 3); got != "!! 1/3" {
		t.Errorf("plain KN = %q", got)
	}
}

func TestWrap(t *testing.T) {
	s := strings.Repeat("word ", 30) + "a" + NoBreak + "b"
	lines := Wrap(s, 40, "  ")
	for i, l := range lines {
		if Width(l) > 40 {
			t.Errorf("line %d is %d wide: %q", i, Width(l), l)
		}
		if i > 0 && !strings.HasPrefix(l, "  ") {
			t.Errorf("line %d isn't indented: %q", i, l)
		}
	}
	if !strings.HasSuffix(lines[len(lines)-1], "a b") {
		t.Errorf("NoBreak split: %q", lines[len(lines)-1])
	}
	url := "https://example.com/" + strings.Repeat("x", 60)
	if got := Wrap("see "+url, 40, "  "); len(got) != 2 || got[1] != "  "+url {
		t.Errorf("a URL is broken or misplaced: %q", got)
	}
}

func TestHardWrapAndIndent(t *testing.T) {
	got := HardWrap(strings.Repeat("é", 25), 10)
	if len(got) != 3 || Width(got[0]) != 10 || Width(got[2]) != 5 {
		t.Errorf("HardWrap = %q", got)
	}
	if got := Indent("# Final reply\n(none)\n", "    "); got != "# Final reply\n    (none)" {
		t.Errorf("Indent = %q", got)
	}
}

func TestHeaderFooter(t *testing.T) {
	var b bytes.Buffer
	g := For(false)
	Header(&b, g, "use/quote — Quotes a book", "3 runs per harness", "", "2026-12-07", "sax 1a2b3c4d")
	Footer(&b, "Cost", "$0.54 total", "Sample", "3 runs per harness")
	want := "use/quote — Quotes a book\n3 runs per harness · 2026-12-07 · sax 1a2b3c4d\nCost:   $0.54 total\nSample: 3 runs per harness\n"
	if b.String() != want {
		t.Errorf("got\n%s\nwant\n%s", b.String(), want)
	}
}

func TestMoney(t *testing.T) {
	for _, c := range []struct {
		usd  float64
		want string
	}{{0.54, "$0.54"}, {0.004, "$0.004"}, {0.0042, "$0.0042"}, {0.00004, "$0.00004"}, {0, "$0.00"}, {-0.0, "$0.00"}, {12.5, "$12.50"}, {0.0081, "$0.0081"}} {
		if got := Money(c.usd); got != c.want {
			t.Errorf("Money(%v) = %q, want %q", c.usd, got, c.want)
		}
	}
	if got := Decimal(0.004, 1); got != "0.004" {
		t.Errorf("Decimal(0.004, 1) = %q", got)
	}
	if got := Decimal(-0.0000000001, 2); strings.ContainsAny(got, "e-") {
		t.Errorf("Decimal of a tiny negative = %q", got)
	}
}
