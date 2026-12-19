package clicontract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/textfmt"
)

// Mode is how Render prints: compact text (the default), -v text, or the JSON envelope.
type Mode int

// The modes.
const (
	Compact Mode = iota
	Verbose
	JSON
)

// Style is the terminal the text goes to, as the caller read it from the real stdout before any
// capture: color, and the width -v wraps facts and evidence at (DefaultWidth when unknown).
type Style struct {
	Color bool
	Width int
}

// DefaultWidth is the width text wraps at when the terminal's isn't known.
const DefaultWidth = textfmt.LineWidth

// StyleFor is the style for a stdout that is (or isn't) a terminal of width columns (0:
// unknown): color only on a terminal with NO_COLOR unset.
func StyleFor(terminal bool, getenv func(string) string, width int) Style {
	if width <= 0 {
		width = DefaultWidth
	}
	return Style{Color: terminal && getenv("NO_COLOR") == "", Width: width}
}

// Render prints o in mode: compact or -v text, or the envelope as one JSON object. Text never
// shows a basis or a rate of fact-backed passes; JSON always has everything and never a roll-up.
func Render(w io.Writer, o Output, mode Mode, s Style) error {
	if mode == JSON {
		return writeJSON(w, o.Envelope())
	}
	if s.Width <= 0 {
		s.Width = DefaultWidth
	}
	r := textRenderer{o: o, verbose: mode == Verbose || o.Text.AlwaysVerbose, width: s.Width}
	var b strings.Builder
	for _, l := range r.lines() {
		b.WriteString(l.text(s.Color))
		b.WriteByte('\n')
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// writeJSON writes v as one indented JSON object, HTML left unescaped.
func writeJSON(w io.Writer, v any) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := w.Write(b.Bytes())
	return err
}

// Envelope is o's JSON form: data null for a preflight failure, every list present (empty, never
// null).
func (o Output) Envelope() Envelope {
	e := Envelope{Schema: o.Schema, Command: o.Command, SaxVersion: o.Version, OK: o.Error == nil && o.Exit == 0, Exit: o.Exit,
		Error: o.Error, Warnings: nonNil(o.Warnings), Next: nonNil(o.Next)}
	if e.Error != nil && e.Error.Hints == nil {
		c := *e.Error
		c.Hints = []string{}
		e.Error = &c
	}
	if !o.Preflight && o.Data != nil {
		d := normalized(*o.Data)
		e.Data = &d
	}
	return e
}

func nonNil[T any](xs []T) []T {
	if xs == nil {
		return []T{}
	}
	return xs
}

// textRenderer prints one Output as text.
type textRenderer struct {
	o       Output
	verbose bool
	width   int
	rolled  bool // compact rolled find checks up
}

// lines are the whole text: header, warnings, tables, result, not tested, next, footer.
func (r *textRenderer) lines() []line {
	o := r.o
	var out []line
	if o.Data != nil {
		out = append(out, r.header(o.Data.Header))
	}
	for _, w := range o.Warnings {
		out = append(out, cat(colored("warning:", colorYellow), plain(" "+w)))
	}
	d := o.Data
	if d == nil {
		d = &Data{}
	}
	out = append(out, r.tables(d)...)
	if d.Approval != nil {
		out = append(out, r.section("approval", r.approval(*d.Approval))...)
	}
	if len(o.Text.Result) > 0 {
		var res []line
		for _, l := range o.Text.Result {
			for _, w := range textfmt.Wrap(l, r.width-2, "  ") {
				res = append(res, wordLine("  "+w))
			}
		}
		out = append(out, r.section("result", res)...)
	}
	// The error, after the result it explains; validate's findings table names its own.
	if e := o.Error; e != nil && (e.Code == "" || !slices.ContainsFunc(d.Findings, func(f Finding) bool { return f.Code == e.Code })) {
		out = append(out, r.section("error", r.errorTable(*e).render())...)
	}
	if o.Data != nil {
		out = append(out, plain(""))
		out = append(out, r.notTested(d.NotTested)...)
	}
	out = append(out, plain(""), cat(colored("next", colorBold), colored(" (available actions, with cost)", colorDim)))
	if len(o.Next) == 0 {
		out = append(out, plain("none"))
	} else {
		out = append(out, r.nextTable().render()...)
	}
	if len(o.Text.Post) > 0 {
		out = append(out, plain(""))
		for _, p := range o.Text.Post {
			out = append(out, plain(p))
		}
	}
	if hint := r.compactHint(d); hint != "" {
		out = append(out, colored(hint, colorDim))
	}
	return append(out, colored(fmt.Sprintf("exit %d", o.Exit), colorDim))
}

// section is a blank line, a bold title, then body.
func (r *textRenderer) section(title string, body []line) []line {
	return append([]line{plain(""), colored(title, colorBold)}, body...)
}

// header is the first line: subject · stages · harnesses · saved · spent (est, cap) · time.
func (r *textRenderer) header(h Header) line {
	saved := "nothing saved"
	if h.Saved != nil {
		saved = "saved " + *h.Saved
	}
	cp := "—"
	if h.CapUSD != nil {
		cp = textfmt.Money(*h.CapUSD)
	}
	rest := fmt.Sprintf(" · %s · %s · %s · spent %s (est %s, cap %s) · %s", orDash(strings.Join(h.Stages, ", ")),
		orDash(strings.Join(h.Harnesses, ", ")), saved, textfmt.Money(h.SpentUSD), costAmount(h.Est), cp, Elapsed(h.ElapsedS))
	return cat(colored(h.Subject, colorBold), plain(rest))
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// Elapsed is seconds as the header says them: 0.4 s, 4 s, 6 min 12 s, 41 min, 1 h 32 min.
func Elapsed(sec float64) string {
	switch {
	case sec <= 0:
		return "0 s"
	case sec < 1:
		return fmt.Sprintf("%.1f s", sec)
	}
	s := int(math.Round(sec))
	switch {
	case s < 60:
		return fmt.Sprintf("%d s", s)
	case s < 3600:
		if s%60 == 0 {
			return fmt.Sprintf("%d min", s/60)
		}
		return fmt.Sprintf("%d min %d s", s/60, s%60)
	}
	m := (s + 30) / 60
	if m%60 == 0 {
		return fmt.Sprintf("%d h", m/60)
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

// costAmount is a cost as an amount: $0.00 when free, $X, $A–$B, or unknown.
func costAmount(c Cost) string {
	switch c.Kind {
	case CostUnknown:
		return "unknown"
	case CostEst:
		if c.USD != nil {
			return textfmt.Money(*c.USD)
		}
	case CostRange:
		if c.MinUSD != nil && c.MaxUSD != nil {
			return textfmt.Money(*c.MinUSD) + "–" + textfmt.Money(*c.MaxUSD)
		}
	}
	return "$0.00"
}

// CostText is a cost as next's cost column says it: free, est $X, $A–$B, or est unknown.
func CostText(c Cost) string {
	switch c.Kind {
	case CostEst, CostUnknown:
		return "est " + costAmount(c)
	case CostRange:
		return costAmount(c)
	}
	return "free"
}

// notTested is the not tested line, wrapped, its continuation lines under its first item.
func (r *textRenderer) notTested(nt []NotTested) []line {
	const label = "not tested  "
	if len(nt) == 0 {
		return []line{cat(colored("not tested", colorBold), plain("  none"))}
	}
	var items []string
	for _, x := range nt {
		items = append(items, fmt.Sprintf("%s (%s)", x.What, x.Why))
	}
	// The label is one word that ends in a space, so the first item starts two spaces after it.
	ws := textfmt.Wrap("not"+textfmt.NoBreak+"tested"+textfmt.NoBreak+" "+strings.Join(items, " · "), r.width, strings.Repeat(" ", len(label)))
	out := []line{cat(colored("not tested", colorBold), plain(strings.TrimPrefix(ws[0], "not tested")))}
	for _, l := range ws[1:] {
		out = append(out, plain(l))
	}
	return out
}

// nextTable is next's table: command, what, cost.
func (r *textRenderer) nextTable() table {
	t := table{cols: []column{{"command", 60}, {"what", 50}, {"cost", 0}}}
	for _, n := range r.o.Next {
		cmd := placeholderRE.ReplaceAllString(n.Command, "$1"+textfmt.NoBreak+"$2") // a flag and its placeholder on one line
		t.rows = append(t.rows, row{cells: []cell{textCell(cmd, 60), textCell(n.What, 50), textCell(CostText(n.Cost), 0)}})
	}
	return t
}

// placeholderRE is a flag and the placeholder that is its value (--max-usd <cap>).
var placeholderRE = regexp.MustCompile(`(-\S+) (<[^<>\s]+>)`)

// errorTable is the error's code, where, message and hints.
func (r *textRenderer) errorTable(e Error) table {
	msg := textCell(e.Message, 72)
	for _, h := range e.Hints {
		msg = append(msg, textCell("hint: "+h, 72)...)
	}
	code := e.Code
	if code == "" {
		code = e.Type
	}
	return table{cols: []column{{"code", 0}, {"where", 40}, {"message", 72}},
		rows: []row{{cells: []cell{{colored(code, colorRed)}, textCell(e.Where, 40), msg}}}}
}

// approval is the notice as the person reads it, then the flags that answer it.
func (r *textRenderer) approval(a Approval) []line {
	var out []line
	for _, l := range strings.Split(strings.TrimRight(a.Notice, "\n"), "\n") {
		out = append(out, plain("  "+l))
	}
	switch n := len(a.RequiredFlags); {
	case n > 1 && a.Answer == AnswerAnyOne:
		out = append(out, plain("  answer with either: "+strings.Join(a.RequiredFlags[:n-1], ", ")+", or "+a.RequiredFlags[n-1]))
	case n > 0:
		out = append(out, plain("  answer with: "+strings.Join(a.RequiredFlags, " ")))
	}
	return out
}

// compactHint is compact's last line before exit: what -v adds. None under -v, or for a command
// without facts or evidence to add.
func (r *textRenderer) compactHint(d *Data) string {
	if r.verbose || !hasDetails(d) {
		return ""
	}
	adds := []string{"facts and evidence"}
	if r.rolled {
		adds = append(adds, "every check")
	}
	if len(d.Attempts) > 0 {
		adds = append(adds, "the attempts table")
	}
	list := adds[0]
	if len(adds) > 1 {
		list = strings.Join(adds[:len(adds)-1], ", ") + " and " + adds[len(adds)-1]
	}
	return "compact view: -v adds " + list + "; --format json has everything"
}

// wordLine is s with its state words colored.
func wordLine(s string) line {
	at, found := -1, ""
	for _, w := range []string{"not settled", "not testable", "resolved", "now fails", "settled", "better", "worse"} {
		if i := wordIndex(s, w); i >= 0 && (at < 0 || i < at || i == at && len(w) > len(found)) {
			at, found = i, w
		}
	}
	if at < 0 {
		return plain(s)
	}
	return cat(plain(s[:at]), colored(found, wordColor(found)), wordLine(s[at+len(found):]))
}

// wordIndex is the first place w stands as a word in s (no letter right before or after), or -1.
func wordIndex(s, w string) int {
	letter := func(b byte) bool { return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' }
	for from := 0; from <= len(s)-len(w); {
		i := strings.Index(s[from:], w)
		if i < 0 {
			return -1
		}
		i += from
		if (i == 0 || !letter(s[i-1])) && (i+len(w) == len(s) || !letter(s[i+len(w)])) {
			return i
		}
		from = i + 1
	}
	return -1
}

// wordColor is a state word's color: green for good news, red for bad, yellow for neither.
func wordColor(w string) color {
	switch w {
	case "pass", "ok", "resolved", "up", "change better", "better", "settled":
		return colorGreen
	case "fail", "error", "now fails", "down", "live better", "worse":
		return colorRed
	case "void", "not graded", "warn", "warning", "not settled", "not testable", "not tested":
		return colorYellow
	}
	return colorNone
}

// word is a JSON state value as text says it: underscores as spaces, colored.
func word(v string) cell {
	if v == "" {
		return cell{plain("—")}
	}
	w := strings.ReplaceAll(v, "_", " ")
	return cell{colored(w, wordColor(w))}
}

// hasDetails reports whether -v would print anything below a row: a fact or evidence.
func hasDetails(d *Data) bool {
	has := func(facts []Fact, ev []string) bool { return len(facts) > 0 || len(ev) > 0 }
	var stages func([]StageRow) bool
	stages = func(rs []StageRow) bool {
		for _, r := range rs {
			if has(r.Facts, nil) || stages(r.Sub) {
				return true
			}
		}
		return false
	}
	var cases func([]CaseRow) bool
	cases = func(rs []CaseRow) bool {
		for _, r := range rs {
			if has(r.Facts, r.Evidence) || cases(r.Harnesses) {
				return true
			}
		}
		return false
	}
	if stages(d.Stages) || cases(d.Cases) || len(d.Attempts) > 0 {
		return true
	}
	for _, p := range d.Pairs {
		if has(p.Facts, p.Evidence) {
			return true
		}
	}
	for _, x := range d.References {
		if has(x.Facts, x.Evidence) {
			return true
		}
	}
	for _, f := range d.FactChanges {
		if len(f.Evidence) > 0 {
			return true
		}
	}
	return false
}
