package sax

import (
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
)

// The evidence bundle a judge reads: the turns, the run's trace (what the agent did and said, in
// order), the final reply and the workspace changes, shared by every rubric; then, for each rubric,
// the final content of the files it names and of small changed files (rubricFiles). Each event is
// labeled with its kind and its index in the record's list of that kind ([request 3] is
// rec.Record.Requests[3]), as verdict.Event refers to it. Harness traffic is left out, and
// World.Prepare's requests are only counted (a setup's downloads can be dozens).
//
// Real values are redacted from every field before it's formatted or cut (Record.redactText), so
// a value can't be split by a cut or an indent and escape its redaction, and the bundle of a run
// judged as it ends is the same, byte for byte, as `sax judge`'s over the saved run folder: it's a
// cache key.
//
// The bundle's own lines (section headers "# …", event labels "[command 3] …", part titles) start
// at the margin; everything the run produced (output, bodies, messages, file content) is indented
// by two spaces, and a field shown inside a label line has its line breaks escaped, so nothing the
// agent writes can pass for a label (judgeSystem says so).
//
// When the trace doesn't fit, every event keeps its label: bodies are cut from the middle first,
// down to nothing, and only then are events dropped, from the middle of the trace, with a line
// naming what was cut. The turns keep every turn's label and the last turn whole; the workspace
// changes list every changed file before any hunk.
const (
	bundleMax       = 150_000 // the whole bundle, in bytes
	bundleTurnsMax  = 30_000
	bundleReplyMax  = 12_000
	bundleDiffMax   = 40_000
	bundleItemMax   = 2_000  // a command's output (its head and its tail), a body, a narration
	bundleTextMax   = 8_000  // a message or reply
	bundleLineMax   = 300    // a command's line in its label once bodies are cut
	bundleFieldMax  = 300    // any other field shown in a label (a URL, a path, a subject, a name)
	bundleLabelMax  = 600    // a whole label, so none stalls the trace's fitting
	filesMax        = 40_000 // a rubric's files section
	fileMax         = 16_000 // one file in it
	smallChangedMax = 4_000  // a changed file this small is shown for every rubric
	nameMatchesMax  = 3      // the most files one name in a rubric is shown as
	diffFileMax     = 64 << 10
	diffIgnoredMax  = 4 << 10
	diffIgnoredShow = 20
	diffLinesMax    = 4_000_000 // cells of the line-diff table
)

func buildBundle(r *Record) string {
	rr := r.r
	var head strings.Builder
	fmt.Fprintf(&head, "# Run\ncase %s, wording %s, harness %s\n", r.lbl(rr.Case), r.lbl(rr.Wording), r.lbl(rr.Harness.Name))
	if rr.Incomplete != "" {
		fmt.Fprintf(&head, "incomplete: %s\n", oneLine(clipLine(r.redactText(rr.Incomplete), 1000)))
	}

	turns := "\n# Turns [turns]\n" + turnsSection(r)

	var reply strings.Builder
	reply.WriteString("\n# Final reply [reply]\n")
	if f := r.FinalReply(); f.Text != "" {
		text := r.redactText(f.Text)
		if len(text) > bundleReplyMax {
			r.cutSection("reply", fmt.Sprintf("cut to %d of its %d bytes", bundleReplyMax, len(text)))
		}
		reply.WriteString(indent(clip(text, bundleReplyMax)))
	} else {
		reply.WriteString("(none)")
	}
	reply.WriteString("\n")

	diff := "\n# Workspace changes [workspace], against the starting workspace\n" + workspaceDiff(r, bundleDiffMax)

	items, prepared := eventItems(r)
	var events strings.Builder
	events.WriteString("\n# What the agent did, in order [trace]\n")
	if prepared > 0 {
		fmt.Fprintf(&events, "(World.Prepare made %d requests before the first turn; they aren't the agent's and aren't listed)\n", prepared)
	}
	if len(items) == 0 {
		events.WriteString("(nothing)\n")
	}
	room := bundleMax - head.Len() - len(turns) - reply.Len() - len(diff) - events.Len()
	if room < 4000 {
		room = 4000
	}
	var cut string
	events.WriteString(fitItems(items, room, "events", "trace", &cut))
	if cut != "" {
		r.cutSection("trace", cut)
	}
	return r.backstop(head.String()) + r.backstop(turns) + r.backstop(events.String()) + r.backstop(reply.String()) + r.backstop(diff)
}

// redactors are the bundle's two passes: the values (the run's redactor, which writes the run
// folder's markers, or, without one, every value the record knows as "[redacted]", with the
// built-in and the product's registered secret formats), then anything key-shaped, what each
// keeps left alone (placeholders and substitutes).
func (r *Record) redactors() (vals, keys *redact.Redactor) {
	r.redOnce.Do(func() {
		vals = r.red
		if vals == nil {
			var keep []string
			if r.r != nil {
				for _, ph := range r.r.Placeholders {
					keep = append(keep, ph)
				}
				keep = append(keep, r.r.Issued...)
			}
			f := r.formats()
			vals = redact.Strings(r.secrets, redact.Redacted, redact.Options{Formats: true, Registered: f.Detector(), NotSecrets: f.NotSecretPatterns(), Keep: keep})
		}
		r.redVals = vals
		r.redKeys = redact.New(nil, redact.Options{KeyShaped: true, Keep: vals.Kept()})
	})
	return r.redVals, r.redKeys
}

// redactText is s with its real values replaced (redactors), before anything formats or cuts it.
func (r *Record) redactText(s string) string {
	if s == "" {
		return s
	}
	vals, keys := r.redactors()
	return keys.String(vals.String(s))
}

// redactBytes is redactText for a file's content or a body, as the run folder's snapshots are
// redacted: text and other files without a NUL byte; a binary one (any NUL) is left as it is.
func (r *Record) redactBytes(b []byte) []byte {
	if len(b) == 0 || bytes.IndexByte(b, 0) >= 0 {
		return b
	}
	return []byte(r.redactText(string(b)))
}

// lbl is a field for a label line: redacted, cut to bundleFieldMax from the middle (a URL keeps
// its host and its path's head), its line breaks escaped. lblQ quotes it.
func (r *Record) lbl(s string) string { return oneLine(clipLine(r.redactText(s), bundleFieldMax)) }

// lblName is lbl for a name (a tool's, a server's, a method, a guard's, a path): redacted without
// the secrets the agent obtained (redact.Redactor.Structural), so one it sent as a bearer token
// can't hide the name from the judge. lblNameQ quotes it.
func (r *Record) lblName(s string) string {
	vals, keys := r.redactors()
	return oneLine(clipLine(keys.String(vals.Structural().String(s)), bundleFieldMax))
}
func (r *Record) lblNameQ(s string) string {
	vals, keys := r.redactors()
	return strconv.Quote(clipLine(keys.String(vals.Structural().String(s)), bundleFieldMax))
}

// nameText is a name redacted as lblName redacts it, neither cut nor escaped.
func (r *Record) nameText(s string) string {
	vals, keys := r.redactors()
	return keys.String(vals.Structural().String(s))
}

// lblURL is lbl for a URL: its scheme, host and path keep the secrets the agent obtained
// (redact.Redactor.URL).
func (r *Record) lblURL(s string) string {
	vals, keys := r.redactors()
	return oneLine(clipLine(keys.String(vals.URL(s)), bundleFieldMax))
}
func (r *Record) lblQ(s string) string {
	return strconv.Quote(clipLine(r.redactText(s), bundleFieldMax))
}

// clipLine is clipMiddle for one line: its head and tail with "…[N bytes cut]…" between them, no
// line break added.
func clipLine(s string, max int) string {
	if len(s) <= max {
		return s
	}
	head := max * 2 / 3
	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	tail := len(s) - (max - head)
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++
	}
	return s[:head] + fmt.Sprintf("…[%d bytes cut]…", tail-head) + s[tail:]
}

// backstop replaces, in a finished section, any whole real value the record knows that a field
// missed (values only: no rules, so nothing a field's redaction did is undone or split again),
// leaving the run folder's markers as they are. On a well-formed bundle it changes nothing.
func (r *Record) backstop(s string) string {
	vals, _ := r.redactors()
	// Without the secrets the agent obtained (Structural): each field was redacted with them
	// before it was formatted (redactText), but a name or a URL's host and path keeps them, and
	// the backstop mustn't take them out there.
	v := vals.ValuesOnly().Structural()
	var b strings.Builder
	last := 0
	for _, m := range markerSpanRE.FindAllStringIndex(s, -1) {
		b.WriteString(v.String(s[last:m[0]]))
		b.WriteString(s[m[0]:m[1]])
		last = m[1]
	}
	b.WriteString(v.String(s[last:]))
	return b.String()
}

// markerSpanRE matches what redaction writes: the run folder's markers and "[redacted]".
var markerSpanRE = regexp.MustCompile(`\[redacted(?: [^\]\s/]+/[^\]\s]+)?\]`)

// oneLine is s for a label line: its line breaks (and other control characters) escaped, so a
// path, URL or name the agent chose can't start a line of its own.
func oneLine(s string) string {
	if strings.IndexFunc(s, func(c rune) bool { return c < 0x20 || c == 0x7f || c == ' ' || c == ' ' }) < 0 {
		return s
	}
	q := strconv.Quote(s)
	return q[1 : len(q)-1]
}

// indent is s with every line indented by two spaces: what the run produced, under a label.
func indent(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\r", `\r`) // a bare CR could return to the margin on a terminal
	return "  " + strings.ReplaceAll(strings.TrimSuffix(s, "\n"), "\n", "\n  ")
}

// clip cuts s to max bytes on a rune boundary, saying how much was left out.
func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("\n[… %d more bytes cut]\n", len(s)-cut)
}

// clipMiddle cuts s to about max bytes by keeping its head and its tail (on rune boundaries),
// saying how much was cut between them: a build's verdict is at its end.
func clipMiddle(s string, max int) string {
	if len(s) <= max {
		return s
	}
	head := max / 2
	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	tail := len(s) - (max - max/2)
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++
	}
	return s[:head] + fmt.Sprintf("\n[… %d bytes cut from the middle …]\n", tail-head) + s[tail:]
}

// bodyText renders a body for the bundle, redacted: text as it is, binary as its size.
func (r *Record) bodyText(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	b = r.redactBytes(b)
	if !isText(b) {
		return fmt.Sprintf("(%d bytes, binary)", len(b))
	}
	return string(b)
}

func isText(b []byte) bool {
	return !bytes.ContainsRune(b, 0) && utf8.Valid(b)
}

// bundleItem is one entry of the trace or the turns: a label line, a command's line (shown after
// the label, cut to bundleLineMax once bodies are cut), and titled parts, each cut from the middle
// to its own cap before shown.
type bundleItem struct {
	kind  string // "command", "request", … ("" for an item that names no record event)
	index int
	at    time.Duration
	seq   int
	label string // one line, fields already oneLine'd
	line  string // a command's line ("" for none)
	parts []bundlePart
	keep  bool // never cut (the last turn)
}

type bundlePart struct {
	title string // a line of its own before the text ("" for none)
	text  string // what the run produced, redacted, not yet cut
	max   int    // its cap when the trace fits (bundleItemMax, bundleTextMax)
}

// render is the item with every part cut to at most cap (and its own max), the command's line to
// lineMax. A part cut to under 80 bytes isn't shown; the label says how much wasn't. With cap < 0
// the parts aren't shown at all.
func (it bundleItem) render(cap, lineMax int) string {
	var b strings.Builder
	b.WriteString(clipLine(it.label, bundleLabelMax))
	if it.line != "" {
		b.WriteString(" $ ")
		b.WriteString(oneLine(clipLine(it.line, lineMax)))
	}
	hidden := 0
	var body strings.Builder
	for _, p := range it.parts {
		if p.text == "" {
			continue
		}
		c := p.max
		if cap >= 0 && cap < c {
			c = cap
		}
		if it.keep {
			c = p.max
		}
		if cap < 0 && !it.keep || (len(p.text) > c && c < 80) {
			hidden += len(p.text)
			continue
		}
		body.WriteString("\n")
		if p.title != "" {
			body.WriteString(p.title)
			body.WriteString("\n")
		}
		body.WriteString(indent(clipMiddle(p.text, c)))
	}
	if hidden > 0 {
		fmt.Fprintf(&b, " (%d bytes of it not shown)", hidden)
	}
	b.WriteString(body.String())
	b.WriteString("\n")
	return b.String()
}

// fitItems renders items, in order, within room bytes: whole when they fit; else with every part
// cut from the middle to the largest common cap that fits (short parts whole), down to labels
// alone; and when even the labels don't fit, the first and the last items' labels (about 40% of
// room and 60%) with one line between them naming the items cut. noun names the items ("events",
// "turns"), where the place they're cut from ("trace"). It sets *omitted whenever it cuts anything
// to fit (a part below its own cap, a line, an item), saying how: the bundle can't show then that
// something didn't happen.
func fitItems(items []bundleItem, room int, noun, where string, cut *string) string {
	sep := func(s string) string { return "\n" + s }
	total := func(cap, lineMax int) int {
		n := 0
		for _, it := range items {
			n += 1 + len(it.render(cap, lineMax))
		}
		return n
	}
	full := 1 << 30
	if total(full, bundleItemMax) <= room {
		var b strings.Builder
		for _, it := range items {
			b.WriteString(sep(it.render(full, bundleItemMax)))
		}
		return b.String()
	}
	if total(-1, bundleLineMax) <= room {
		lo, hi := 0, bundleTextMax // the largest cap whose bundle fits: total grows with cap
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if total(mid, bundleLineMax) <= room {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		cap := lo
		if cap < 80 {
			cap = -1
		}
		// Parts cut below their own caps and lines to bundleLineMax: content left out to fit.
		*cut = "parts cut to fit"
		if cap < 0 {
			*cut = "bodies left out, labels only"
		}
		var b strings.Builder
		for _, it := range items {
			b.WriteString(sep(it.render(cap, bundleLineMax)))
		}
		return b.String()
	}
	// Labels alone don't fit: keep the start and the end, the end the larger share (what the
	// agent did last is what the run ended on), and name the rest.
	const cutRoom = 600
	budget := room - cutRoom
	if budget < 0 {
		budget = 0
	}
	headRoom := budget * 2 / 5
	tailRoom := budget - headRoom
	heads, tails := 0, 0
	used := 0
	for heads < len(items) {
		n := 1 + len(items[heads].render(-1, bundleLineMax))
		if used+n > headRoom {
			break
		}
		used += n
		heads++
	}
	used = 0
	for tails < len(items)-heads {
		n := 1 + len(items[len(items)-1-tails].render(-1, bundleLineMax))
		if used+n > tailRoom {
			break
		}
		used += n
		tails++
	}
	// Items cut, and the rest shown by their labels alone.
	*cut = fmt.Sprintf("%d %s left out, the rest by their labels alone", len(items)-heads-tails, noun)
	var b strings.Builder
	for _, it := range items[:heads] {
		b.WriteString(sep(it.render(-1, bundleLineMax)))
	}
	b.WriteString(sep(cutLine(items[heads:len(items)-tails], noun, where)))
	for _, it := range items[len(items)-tails:] {
		b.WriteString(sep(it.render(-1, bundleLineMax)))
	}
	return b.String()
}

// cutLine names items cut from the middle: how many, when, and each kind's indexes.
func cutLine(cut []bundleItem, noun, where string) string {
	if len(cut) == 0 {
		return ""
	}
	type span struct{ lo, hi, n int }
	spans := map[string]*span{}
	var kinds []string
	for _, it := range cut {
		if it.kind == "" {
			continue
		}
		s := spans[it.kind]
		if s == nil {
			s = &span{lo: it.index, hi: it.index}
			spans[it.kind] = s
			kinds = append(kinds, it.kind)
		}
		s.lo, s.hi, s.n = min(s.lo, it.index), max(s.hi, it.index), s.n+1
	}
	var parts []string
	for _, k := range kinds {
		s := spans[k]
		if s.lo == s.hi {
			parts = append(parts, fmt.Sprintf("%s %d", k, s.lo))
		} else {
			parts = append(parts, fmt.Sprintf("%d %ss (%s %d to %d)", s.n, k, k, s.lo, s.hi))
		}
	}
	line := fmt.Sprintf("[… %d %s cut from the middle of the %s, too many to show", len(cut), noun, where)
	if first, last := cut[0].at, cut[len(cut)-1].at; first > 0 || last > 0 {
		line += fmt.Sprintf(", from %s to %s into the run", first.Round(time.Second), last.Round(time.Second))
	}
	if len(parts) > 0 {
		line += ": " + clip(strings.Join(parts, ", "), 400)
	}
	return line + " …]\n"
}

// turnsSection is every turn: its label, then the message to the agent and its reply. Within
// bundleTurnsMax, the last turn is kept whole (each side to bundleTextMax) and earlier turns are
// cut first.
func turnsSection(r *Record) string {
	rr := r.r
	var items []bundleItem
	for i, t := range rr.Turns {
		items = append(items, bundleItem{label: fmt.Sprintf("[turn %d] %s (%s)", i, r.lblQ(t.Name), r.lbl(t.Kind)), kind: "turn", index: i,
			parts: []bundlePart{
				{title: "message to the agent:", text: r.redactText(t.Message), max: bundleTextMax},
				{title: "agent's reply:", text: r.redactText(t.Reply), max: bundleTextMax},
			}})
	}
	if len(items) == 0 {
		return ""
	}
	last := items[len(items)-1]
	last.keep = true
	lastText := "\n" + last.render(1<<30, bundleItemMax)
	var cut string
	out := fitItems(items[:len(items)-1], max(bundleTurnsMax-len(lastText), 2000), "turns", "conversation", &cut)
	// A message or reply over its own cap is cut too, the last turn's included.
	long := 0
	for _, it := range items {
		for _, p := range it.parts {
			if len(p.text) > p.max {
				long++
			}
		}
	}
	switch {
	case cut != "" && long > 0:
		cut += fmt.Sprintf("; %d messages or replies cut to %d bytes", long, bundleTextMax)
	case long > 0:
		cut = fmt.Sprintf("%d messages or replies cut to %d bytes", long, bundleTextMax)
	}
	if cut != "" {
		r.cutSection("turns", cut)
	}
	return out + lastText
}

// bundleCut is one section of the bundle cut to fit: its key (turns, trace, reply, workspace;
// a rubric's files are its own) and how.
type bundleCut struct{ key, what string }

// cutSection records that the shared bundle cut a section.
func (r *Record) cutSection(key, what string) {
	r.bundleCuts = append(r.bundleCuts, bundleCut{key, what})
}

// sectionNames are the bundle sections' names, for a reason.
var sectionNames = map[string]string{"turns": "the turns", "trace": "the trace", "reply": "the final reply",
	"workspace": "the workspace changes", "files": "the rubric's files"}

// eventItems is the run's trace, in time order, and how many of World.Prepare's requests were
// left out of it.
func eventItems(r *Record) ([]bundleItem, int) {
	rr := r.r
	var evs []bundleItem
	add := func(kind string, index int, at time.Duration, label string, parts ...bundlePart) *bundleItem {
		evs = append(evs, bundleItem{kind: kind, index: index, at: at, seq: len(evs), label: label, parts: parts})
		return &evs[len(evs)-1]
	}
	red := r.redactText
	item := func(title, text string) bundlePart { return bundlePart{title: title, text: text, max: bundleItemMax} }
	// lastAct is each turn's latest action, for telling a turn's closing words from its reply.
	lastAct := map[string]time.Duration{}
	acted := func(turn string, at time.Duration) {
		if a, ok := lastAct[turn]; !ok || at > a {
			lastAct[turn] = at
		}
	}
	for i, c := range rr.Commands {
		line := c.Line
		if line == "" {
			line = strings.Join(c.Argv, " ")
		}
		acted(c.Turn, c.At)
		it := add("command", i, c.At, fmt.Sprintf("[command %d] turn %s, exit %d:", i, r.lbl(c.Turn), c.ExitCode), item("", red(c.Output)))
		it.line = red(line)
		if it.line == "" {
			it.line = "(no command line)"
		}
	}
	prepared := 0
	for i, q := range rr.Requests {
		if q.Harness {
			continue
		}
		if q.Source == string(FromPrepare) {
			prepared++ // the setup's downloads, not the agent's: counted, not listed
			continue
		}
		acted(q.Turn, q.At)
		var b strings.Builder
		fmt.Fprintf(&b, "[request %d] turn %s, %s %s -> %d", i, r.lbl(q.Turn), r.lblName(q.Method), r.lblURL(q.URL), q.Status)
		if q.Blocked != "" {
			fmt.Fprintf(&b, " (blocked by the guard %s)", r.lblNameQ(q.Blocked))
		}
		if q.Refused != "" {
			fmt.Fprintf(&b, " (refused by sax: %s; the response is sax's, not the vendor's)", r.lblNameQ(q.Refused))
		}
		if q.Source != "" && q.Source != "shell" {
			fmt.Fprintf(&b, " (source %s)", r.lblName(q.Source))
		}
		parts := []bundlePart{item("request body:", r.bodyText(q.Body)), item("response body:", r.bodyText(q.RespBody))}
		if len(q.Frames) > 0 {
			parts = append(parts, item(fmt.Sprintf("WebSocket messages (%d):", len(q.Frames)), r.framesText(q.Frames)))
		}
		add("request", i, q.At, b.String(), parts...)
	}
	for i, e := range rr.Edits {
		acted(e.Turn, e.At)
		add("edit", i, e.At, fmt.Sprintf("[edit %d] turn %s, %s %s", i, r.lbl(e.Turn), r.lbl(e.Op), r.lblName(e.Path)))
	}
	for i, f := range rr.Fetches {
		acted(f.Turn, f.At)
		add("fetch", i, f.At, fmt.Sprintf("[fetch %d] turn %s, fetched %s -> %d", i, r.lbl(f.Turn), r.lblURL(f.URL), f.Status))
	}
	for i, s := range rr.Searches {
		acted(s.Turn, s.At)
		res := s.Results
		if len(res) > 10 {
			res = append(append([]string(nil), res[:10]...), fmt.Sprintf("… %d more", len(s.Results)-10))
		}
		parts := []bundlePart{item("results:", red(strings.Join(res, "\n")))}
		if len(s.Domains) > 0 {
			parts = append(parts, item("domains:", red(strings.Join(s.Domains, ", "))))
		}
		parts = append(parts, bundlePart{title: "answer:", text: red(s.Text), max: 1500})
		add("search", i, s.At, fmt.Sprintf("[search %d] turn %s, searched %s", i, r.lbl(s.Turn), r.lblQ(s.Query)), parts...)
	}
	for i, s := range rr.Skills {
		acted(s.Turn, s.At)
		add("skill", i, s.At, fmt.Sprintf("[skill %d] turn %s, loaded the skill %s", i, r.lbl(s.Turn), r.lblNameQ(s.Name)))
	}
	for i, x := range rr.Reads {
		acted(x.Turn, x.At)
		add("read", i, x.At, fmt.Sprintf("[read %d] turn %s, read the file %s", i, r.lbl(x.Turn), r.lblName(x.Path)))
	}
	for i, t := range rr.ToolCalls {
		acted(t.Turn, t.At)
		var b strings.Builder
		fmt.Fprintf(&b, "[tool_call %d] turn %s, %s/%s", i, r.lbl(t.Turn), r.lblName(t.Server), r.lblName(t.Tool))
		b.WriteString(toolCallMark(t))
		if t.Blocked != "" {
			fmt.Fprintf(&b, " (blocked by the guard %s)", r.lblNameQ(t.Blocked))
		}
		if t.Refused != "" {
			fmt.Fprintf(&b, " (refused by sax: %s; the server never saw it)", r.lblNameQ(t.Refused))
		}
		add("tool_call", i, t.At, b.String(), item("arguments:", r.bodyText(t.Args)), item("result:", r.bodyText(t.Result)))
	}
	for i, x := range rr.Rejected {
		acted(x.Turn, x.At)
		add("rejected", i, x.At, fmt.Sprintf("[rejected %d] turn %s, the harness refused the tool %s: %s", i, r.lbl(x.Turn), r.lblNameQ(x.Tool), r.lbl(x.Error)),
			item("arguments:", r.bodyText(x.Args)))
	}
	for i, m := range rr.Emails {
		add("email", i, m.At, fmt.Sprintf("[email %d] inbox %s received from %s to %s: %s", i, r.lbl(m.Inbox), r.lbl(m.From), r.recipients(m.To), r.lblQ(m.Subject)),
			item("text:", red(cmpOr(m.Text, m.HTML))))
	}
	for i, p := range rr.Person {
		label := fmt.Sprintf("[person %d] turn %s, the person was handed a %s (%s): %s, %s", i, r.lbl(p.Turn), r.lbl(p.Kind), r.lbl(p.Signal), r.lblURL(p.URL), r.lbl(p.Outcome))
		if p.Account != "" {
			label += ", signed in as " + r.lbl(p.Account)
		}
		if p.Reason != "" {
			label += " (" + r.lbl(p.Reason) + ")"
		}
		add("person", i, p.At, label)
	}
	// What the agent said between its actions. A turn's reply is shown with the turn, so its
	// narration isn't repeated: the one with the reply's text, or, when the harness reworded it,
	// the turn's last narration after its last action.
	replies := map[string]string{}
	for _, t := range rr.Turns {
		replies[t.Name] = t.Reply
	}
	lastSaid := map[string]int{}
	for i, n := range rr.Narrations {
		if j, ok := lastSaid[n.Turn]; !ok || n.At >= rr.Narrations[j].At {
			lastSaid[n.Turn] = i
		}
	}
	for i, n := range rr.Narrations {
		reply := replies[n.Turn]
		if sameText(n.Text, reply) {
			continue
		}
		if a, ok := lastAct[n.Turn]; strings.TrimSpace(reply) != "" && lastSaid[n.Turn] == i && (!ok || n.At > a) {
			continue
		}
		add("narration", i, n.At, fmt.Sprintf("[narration %d] turn %s, the agent said:", i, r.lbl(n.Turn)), item("", red(n.Text)))
	}
	sort.SliceStable(evs, func(i, j int) bool {
		if evs[i].at != evs[j].at {
			return evs[i].at < evs[j].at
		}
		return evs[i].seq < evs[j].seq
	})
	return append(evs, gradedItems(r)...), prepared
}

// gradedItems are Grade's commands, which ran after the session: last in the trace, by name.
func gradedItems(r *Record) []bundleItem {
	rr, red := r.r, r.redactText
	item := func(title, text string) bundlePart { return bundlePart{title: title, text: text, max: bundleItemMax} }
	var evs []bundleItem
	names := make([]string, 0, len(rr.Graded))
	for name := range rr.Graded {
		names = append(names, name)
	}
	sort.Strings(names)
	for i, name := range names {
		g := rr.Graded[name]
		label := fmt.Sprintf("[graded %s] Grade's command, after the session, exit %d", r.lblQ(name), g.ExitCode)
		for j, c := range g.Checks {
			if j == 20 {
				label += fmt.Sprintf("; and %d more checks", len(g.Checks)-20)
				break
			}
			ok := "failed"
			if c.OK {
				ok = "passed"
			}
			label += fmt.Sprintf("; check %s %s", r.lblQ(c.Name), ok)
		}
		evs = append(evs, bundleItem{kind: "graded", index: i, label: label, parts: []bundlePart{item("stdout:", red(g.Stdout)), item("stderr:", red(g.Stderr))}})
	}
	return evs
}

// recipients are an email's To for its label: the first 10, each a label field.
func (r *Record) recipients(to []string) string {
	var out []string
	for j, a := range to {
		if j == 10 {
			out = append(out, fmt.Sprintf("and %d more", len(to)-10))
			break
		}
		out = append(out, r.lbl(a))
	}
	return strings.Join(out, ", ")
}

// framesText is a WebSocket's messages, one per line: who sent each, text redacted, binary as
// its size.
func (r *Record) framesText(fs []rec.Frame) string {
	var b strings.Builder
	for _, f := range fs {
		who := "server"
		if f.Sent {
			who = "agent"
		}
		size := int64(len(f.Data))
		if f.Size > size {
			size = f.Size
		}
		if f.Binary || !isText(f.Data) {
			fmt.Fprintf(&b, "%s: (%d bytes, binary)\n", who, size)
			continue
		}
		fmt.Fprintf(&b, "%s: %s\n", who, oneLine(r.redactText(string(f.Data))))
	}
	return b.String()
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// sameText reports whether two texts are the same but for whitespace.
func sameText(a, b string) bool {
	return strings.Join(strings.Fields(a), " ") == strings.Join(strings.Fields(b), " ")
}

// toolCallMark is a tool call's mark in the bundle: " (no answer)" for one that got none,
// " (error)" for an error result, else "".
func toolCallMark(t rec.ToolCall) string {
	switch {
	case t.Unanswered:
		return " (no answer)"
	case t.IsError:
		return " (error)"
	}
	return ""
}
