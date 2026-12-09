// Package textfmt is what every human-readable sax report shares: one set of marks with a fixed
// meaning, display widths, wrapping at 100 columns, the two-line header and footer, k/n cells
// and dollar amounts. It imports only the standard library.
package textfmt

import (
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"unicode"
)

// LineWidth is the widest a report's line may be (an unbroken URL aside).
const LineWidth = 100

// Glyphs are the reports' marks. Each has one meaning in every report: k/n beside Pass or Fail
// always counts the runs that passed.
type Glyphs struct {
	Pass     string // passed, verified
	Fail     string // failed, an issue
	Unsure   string // not settled, inconclusive
	Info     string // a neutral fact, never a defect
	None     string // not tested, not applicable, 0/0
	Planned  string // planned, not run yet (manifest)
	Sep      string // the separator between items on a line
	Ellipsis string // where text was cut
	Arrow    string // "becomes", "answered"
	Plain    bool   // the marks are plain ASCII
}

// For is the marks for a terminal: Unicode, or plain ASCII when plain is set.
func For(plain bool) Glyphs {
	if plain {
		return Glyphs{Pass: "ok", Fail: "!!", Unsure: "??", Info: "..", None: "--", Planned: "[ ]",
			Sep: "|", Ellipsis: "...", Arrow: "->", Plain: true}
	}
	return Glyphs{Pass: "✅", Fail: "❌", Unsure: "?", Info: "·", None: "–", Planned: "☐",
		Sep: "·", Ellipsis: "…", Arrow: "→"}
}

// Plain is whether the environment asks for plain text: NO_COLOR set, or TERM=dumb.
func Plain() bool {
	return os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb"
}

// Mark is m padded to two columns, so a one-column mark (?, ·, –) lines up with a two-column one
// (✅, ❌, ok).
func Mark(m string) string { return Pad(m, 2) }

// KN is a count cell: "✅ 3/3" when all n passed, "❌ 1/3" when some didn't, the None mark for
// none.
func KN(g Glyphs, k, n int) string {
	switch {
	case n == 0:
		return g.None
	case k == n:
		return fmt.Sprintf("%s %d/%d", g.Pass, k, n)
	}
	return fmt.Sprintf("%s %d/%d", g.Fail, k, n)
}

// Width is s's display width: emoji and East Asian wide characters take two columns.
func Width(s string) int {
	n := 0
	for _, r := range s {
		n += RuneWidth(r)
	}
	return n
}

// RuneWidth is r's display width: 0, 1 or 2 columns.
func RuneWidth(r rune) int {
	switch {
	case unicode.Is(unicode.Mn, r), unicode.Is(unicode.Me, r), r == 0x200D, r >= 0xFE00 && r <= 0xFE0F:
		return 0 // combining marks, the zero-width joiner and variation selectors take no column
	case r == 0x2705, r == 0x274C, r == 0x274E, r >= 0x2753 && r <= 0x2755, r == 0x2757,
		r >= 0x1F300 && r <= 0x1F64F, r >= 0x1F680 && r <= 0x1F6FF, r >= 0x1F900 && r <= 0x1FAFF,
		r >= 0x1100 && r <= 0x115F, r >= 0x2E80 && r <= 0xA4CF, r >= 0xAC00 && r <= 0xD7A3,
		r >= 0xF900 && r <= 0xFAFF, r >= 0xFF00 && r <= 0xFF60, r >= 0xFFE0 && r <= 0xFFE6:
		return 2
	}
	return 1
}

// Pad is s padded with spaces to n columns; s as it is when it's as wide already.
func Pad(s string, n int) string {
	if w := Width(s); w < n {
		return s + strings.Repeat(" ", n-w)
	}
	return s
}

// Clip is s cut to n columns, ending in ell when it was cut. A cut that would fall inside a word
// moves back to the space before it, when that space is in the kept text's last third with text
// before it, and a clause's trailing ",", ";" or ":" goes too; otherwise (a long URL) it falls
// between characters.
func Clip(s string, n int, ell string) string {
	if Width(s) <= n {
		return s
	}
	keep := n - Width(ell)
	var b strings.Builder
	w := 0
	next := rune(0) // the first rune left out
	space, spaceW, text := -1, 0, false
	for _, r := range s {
		rw := RuneWidth(r)
		if w+rw > keep {
			next = r
			break
		}
		if r == ' ' && text {
			space, spaceW = b.Len(), w
		}
		text = text || r != ' '
		b.WriteRune(r)
		w += rw
	}
	out := b.String()
	atWord := next == ' '
	if !atWord && space >= 0 && 3*spaceW >= 2*keep {
		out, atWord = out[:space], true
	}
	out = strings.TrimRight(out, " ")
	if atWord {
		out = strings.TrimRight(out, ",;:")
	}
	return out + ell
}

// NoBreak joins two words Wrap keeps on one line.
const NoBreak = "\x00"

// Wrap is s's words wrapped at width columns, each line after the first starting with indent.
// A word wider than a line stays whole on its own line (a URL stays copyable); words joined by
// NoBreak stay on one line.
func Wrap(s string, width int, indent string) []string {
	var out []string
	line := ""
	for _, word := range strings.Fields(s) {
		word = strings.ReplaceAll(word, NoBreak, " ")
		if line != "" && line != indent && Width(line)+1+Width(word) > width {
			out = append(out, line)
			line = indent + word
			continue
		}
		switch line {
		case "":
			line = word
		case indent:
			line += word
		default:
			line += " " + word
		}
	}
	return append(out, line)
}

// Say prints s wrapped at LineWidth, continuation lines indented two spaces.
func Say(w io.Writer, s string) {
	for _, l := range Wrap(s, LineWidth, "  ") {
		fmt.Fprintln(w, l)
	}
}

// HardWrap cuts s into lines of at most width columns, on rune boundaries, for text with no
// spaces to wrap at (compact JSON).
func HardWrap(s string, width int) []string {
	var out []string
	var b strings.Builder
	w := 0
	for _, r := range s {
		rw := RuneWidth(r)
		if w+rw > width && w > 0 {
			out = append(out, b.String())
			b.Reset()
			w = 0
		}
		b.WriteRune(r)
		w += rw
	}
	if b.Len() > 0 || len(out) == 0 {
		out = append(out, b.String())
	}
	return out
}

// Indent is s with every line after the first starting with indent, so text holding newlines
// (a judge's reason, a reply) stays under its label.
func Indent(s, indent string) string {
	s = strings.ReplaceAll(strings.TrimRight(s, "\n"), "\r\n", "\n")
	return strings.ReplaceAll(s, "\n", "\n"+indent)
}

// Header prints a report's two lines: what it is and its subject (wrapped, with a hanging indent
// of two spaces), then the sample, date and revisions, joined by the separator. Empty meta items
// are left out.
func Header(w io.Writer, g Glyphs, title string, meta ...string) {
	Say(w, title)
	var parts []string
	for _, m := range meta {
		if m != "" {
			parts = append(parts, m)
		}
	}
	if len(parts) > 0 {
		Say(w, strings.Join(parts, " "+g.Sep+" "))
	}
}

// Footer prints a report's two closing lines: "Cost:" (or "Budget:") and "Sample:" (or "More:"),
// their values aligned. An empty value leaves its line out.
func Footer(w io.Writer, firstLabel, first, secondLabel, second string) {
	n := max(len(firstLabel), len(secondLabel)) + 2
	for _, l := range [][2]string{{firstLabel, first}, {secondLabel, second}} {
		if l[1] == "" {
			continue
		}
		ind := strings.Repeat(" ", n)
		for i, s := range Wrap(l[1], LineWidth-n, "") {
			if i == 0 {
				fmt.Fprintln(w, Pad(l[0]+":", n)+s)
			} else {
				fmt.Fprintln(w, ind+s)
			}
		}
	}
}

// Money is a dollar amount: two decimals, and below a cent two significant digits, so $0.004
// never reads as $0.00. Never scientific notation.
func Money(usd float64) string {
	return "$" + Decimal(usd, 2)
}

// Decimal is x with prec decimals, or more below 10^-prec, enough for two significant digits
// (up to 8 decimals), with trailing zeros past prec trimmed. Never scientific notation; never -0.
func Decimal(x float64, prec int) string {
	p := prec
	if a := math.Abs(x); a > 0 && a < math.Pow10(-prec) {
		p = min(8, int(math.Ceil(-math.Log10(a)))+1)
	}
	s := strconv.FormatFloat(x, 'f', p, 64)
	if p > prec && strings.Contains(s, ".") {
		s = strings.TrimRight(s, "0")
		if i := strings.Index(s, "."); len(s)-i-1 < prec {
			s += strings.Repeat("0", prec-(len(s)-i-1))
		}
	}
	if strings.Trim(s, "-0.") == "" {
		s = strings.TrimPrefix(s, "-")
	}
	return s
}

// ModelName is a model ID as a person reads it: "claude-sonnet-5-5" is "Sonnet 5.5",
// "gpt-6.2-sol" "GPT-6.2 Sol", "gemini-4-neon-medium" "Gemini 4 Neon Medium". An ID it can't
// read stays as it is. A provider's path ("anthropic/claude-sonnet-5-5", OpenCode's and Pi's;
// "fireworks/accounts/fireworks/models/qwen3-coder") is named by its last part, the model: the
// path is in a report's -v and -json.
func ModelName(m string) string {
	if t := strings.TrimRight(m, "/"); strings.Contains(t, "/") {
		m = t[strings.LastIndex(t, "/")+1:]
	}
	parts := strings.Split(m, "-")
	if len(parts) < 2 {
		return m
	}
	var out []string
	switch parts[0] {
	case "claude":
		parts = parts[1:]
	case "gpt":
		parts = append([]string{"GPT-" + parts[1]}, parts[2:]...)
	}
	for _, p := range parts {
		if p == "" {
			return m
		}
		numeric := strings.Trim(p, "0123456789.") == ""
		switch {
		case numeric && len(p) == 8:
			continue // a date stamp
		case numeric && len(out) > 0 && isVersion(out[len(out)-1]):
			out[len(out)-1] += "." + p
		case numeric || strings.HasPrefix(p, "GPT-"):
			out = append(out, p)
		default:
			out = append(out, strings.ToUpper(p[:1])+p[1:])
		}
	}
	return strings.Join(out, " ")
}

func isVersion(s string) bool { return s != "" && strings.Trim(s, "0123456789.") == "" }

// Plural is n and word, with an "s" unless n is 1: "1 run", "3 runs".
func Plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

// Thousands is n with commas between its thousands: 8,845, -1,234.
func Thousands(n int) string {
	s := strconv.Itoa(n)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		s = "-" + s
	}
	return s
}
