package clicontract

import (
	"strings"

	"github.com/standardax/sax/internal/textfmt"
)

// color is one of the text's few colors; colorNone prints plain.
type color int

const (
	colorNone color = iota
	colorBold
	colorDim
	colorGreen
	colorRed
	colorYellow
)

// ansi are each color's escape codes.
var ansi = map[color]string{colorBold: "\x1b[1m", colorDim: "\x1b[2m", colorGreen: "\x1b[32m", colorRed: "\x1b[31m", colorYellow: "\x1b[33m"}

const ansiReset = "\x1b[0m"

// span is a run of text in one color.
type span struct {
	s string
	c color
}

// line is one printed line's spans.
type line []span

func plain(s string) line { return line{{s: s}} }

func colored(s string, c color) line { return line{{s: s, c: c}} }

// width is l's display width.
func (l line) width() int {
	n := 0
	for _, sp := range l {
		n += textfmt.Width(sp.s)
	}
	return n
}

// text is l as printed: with its colors when color is on.
func (l line) text(colorOn bool) string {
	var b strings.Builder
	for _, sp := range l {
		if colorOn && sp.c != colorNone && sp.s != "" {
			b.WriteString(ansi[sp.c] + sp.s + ansiReset)
		} else {
			b.WriteString(sp.s)
		}
	}
	return b.String()
}

// cat joins lines' spans into one line.
func cat(ls ...line) line {
	var out line
	for _, l := range ls {
		out = append(out, l...)
	}
	return out
}

// column is a table's column: its name and the width its text wraps at (0: never).
type column struct {
	name string
	wrap int
}

// cell is one cell: its lines.
type cell []line

// textCell is s wrapped at width (0: one line), continuation lines indented two spaces; "—" when
// s is empty.
func textCell(s string, width int) cell {
	if s == "" {
		return cell{plain("—")}
	}
	var out cell
	for _, para := range strings.Split(s, "\n") {
		if width <= 0 || textfmt.Width(para) <= width {
			out = append(out, plain(strings.ReplaceAll(para, textfmt.NoBreak, " ")))
			continue
		}
		for _, l := range textfmt.Wrap(para, width, "  ") {
			out = append(out, plain(l))
		}
	}
	return out
}

// row is one table row: its sub-row depth, its cells and, under -v, the lines printed below it.
type row struct {
	indent  int
	cells   []cell
	details []line
}

// table is a titled table's rows under its columns.
type table struct {
	cols []column
	rows []row
}

// render is t's lines: the header, the rule under it, then each row's lines and its details.
func (t table) render() []line {
	rendered := make([][]cell, len(t.rows))
	widths := make([]int, len(t.cols))
	for i, c := range t.cols {
		widths[i] = textfmt.Width(c.name)
	}
	for r, rw := range t.rows {
		cells := make([]cell, len(t.cols))
		for i := range t.cols {
			var c cell
			if i < len(rw.cells) {
				c = rw.cells[i]
			}
			if len(c) == 0 {
				c = cell{plain("—")}
			}
			if i == 0 && rw.indent > 0 {
				pre := strings.Repeat("  ", rw.indent)
				first := cat(plain(pre+"└ "), c[0])
				rest := make(cell, 0, len(c))
				rest = append(rest, first)
				for _, l := range c[1:] {
					rest = append(rest, cat(plain(pre+"  "), l))
				}
				c = rest
			}
			cells[i] = c
			for _, l := range c {
				widths[i] = max(widths[i], l.width())
			}
		}
		rendered[r] = cells
	}
	var names, rules []string
	for i, c := range t.cols {
		names = append(names, textfmt.Pad(c.name, widths[i]))
		rules = append(rules, strings.Repeat("─", widths[i]))
	}
	out := []line{colored(strings.TrimRight(strings.Join(names, " │ "), " "), colorDim), colored(strings.Join(rules, "─┼─"), colorDim)}
	for r, cells := range rendered {
		h := 0
		for _, c := range cells {
			h = max(h, len(c))
		}
		for k := 0; k < h; k++ {
			var l line
			for i, c := range cells {
				if i > 0 {
					l = append(l, span{s: " │ "})
				}
				var part line
				if k < len(c) {
					part = c[k]
				}
				l = append(l, part...)
				if i < len(cells)-1 {
					l = append(l, span{s: strings.Repeat(" ", widths[i]-part.width())})
				}
			}
			out = append(out, trimRight(l))
		}
		out = append(out, t.rows[r].details...)
	}
	return out
}

// trimRight drops l's trailing spaces (a last empty cell's).
func trimRight(l line) line {
	for len(l) > 0 {
		last := &l[len(l)-1]
		last.s = strings.TrimRight(last.s, " ")
		if last.s != "" {
			break
		}
		l = l[:len(l)-1]
	}
	return l
}
