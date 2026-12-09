package sax

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// synth builds records for validation: it turns a set's filters and its matchers' examples
// into events, and the Vals a filter compares against into the events they're read from.
type synth struct {
	f     *Fake
	n     int
	memo  map[string]any
	notes []string // why synthesis fell short
}

func newSynth(f *Fake) *synth { return &synth{f: f, memo: map[string]any{}} }

func (s *synth) token() string {
	s.n++
	return fmt.Sprintf("ax-ex-%d", s.n)
}

func (s *synth) fail(format string, args ...any) bool {
	s.notes = append(s.notes, fmt.Sprintf(format, args...))
	return false
}

func originKey(o *origin) string {
	if o == nil {
		return ""
	}
	return fmt.Sprintf("%s|%s|%p|%s|%s", o.kind, o.name, o.set, o.reader, o.arg)
}

// exampleOperand is a value for an operand: a literal as is, and for a Val or Ref the token its
// origin is made to produce.
func (s *synth) exampleOperand(o operand) (any, bool) {
	org := o.org()
	if org == nil {
		return o.value()
	}
	k := originKey(org)
	if v, ok := s.memo[k]; ok {
		return v, true
	}
	switch org.kind {
	case "join", "format":
		parts := make([]any, len(org.parts))
		for i, p := range org.parts {
			v, ok := s.exampleOperand(operandOf(p))
			if !ok {
				return nil, false
			}
			parts[i] = v
		}
		var v Val
		if org.kind == "join" {
			v = Join(parts...)
		} else {
			v = Format(org.format, parts...)
		}
		if !v.ok {
			return nil, false
		}
		s.memo[k] = v.v
		return v.v, true
	}
	tok := s.token()
	if !s.require(org, tok) {
		if v, ok := o.value(); ok {
			return v, true
		}
		return nil, false
	}
	return tok, true
}

// require makes the record give v where o reads.
func (s *synth) require(o *origin, v any) bool {
	k := originKey(o)
	if old, ok := s.memo[k]; ok && looseEqual(old, v) {
		return true
	}
	if !s.requireNew(o, v) {
		return false
	}
	s.memo[k] = v
	return true
}

// requireNew adds what o reads from, giving v, even when it was added before.
func (s *synth) requireNew(o *origin, v any) bool {
	text, isText := textOf(v)
	if !isText {
		text = canon(v)
	}
	f := s.f
	switch o.kind {
	case "var":
		f.Var(o.name, v)
	case "state":
		f.State(o.name, text)
	case "inbox":
		if f.r.Inboxes == nil {
			f.r.Inboxes = map[string]string{}
		}
		f.r.Inboxes[o.name] = text
	case "runid":
		f.r.RunID = text
	case "placeholder":
		if f.r.Placeholders == nil {
			f.r.Placeholders = map[string]string{}
		}
		f.r.Placeholders[o.name] = text
	case "reply":
		f.Reply(o.name, text)
	case "set":
		if o.assign == nil {
			return s.fail("can't synthesize a value read with %s.%s", o.set.kind, o.reader)
		}
		_, ok := s.emit(o.set, 1, 0, func(d eventDraft) bool { return o.assign(s, d, v) })
		return ok
	case "file":
		// File.Get: the file holds v at the field path, in its format (serializeFor).
		home := o.reader == "home"
		var root any
		if b, ok := s.fsOf(home).read(o.name); ok {
			root, _ = parseFile(o.name, b)
		}
		if o.arg == "" {
			root = v
		} else {
			root = setPath(root, o.arg, v)
		}
		s.fsOf(home).write(o.name, serializeFor(o.name, root))
	default:
		return s.fail("can't synthesize a value read from %s", o.kind)
	}
	return true
}

func (s *synth) events(spec *setSpec, n int, per time.Duration) bool {
	_, ok := s.emit(spec, n, per, nil)
	return ok
}

// writeFile, deleteFile and restoreFile change a file of the workspace, or of the home directory.
func (s *synth) writeFile(p, text string, home bool) { s.fsOf(home).write(p, []byte(text)) }
func (s *synth) deleteFile(p string, home bool)      { s.fsOf(home).remove(p) }
func (s *synth) restoreFile(p string, home bool)     { s.fsOf(home).restore(p) }

func (s *synth) fsOf(home bool) *memFS {
	if home {
		return s.f.home
	}
	return s.f.ws
}

// ex is an example from a matcher.
func (s *synth) ex(m Matcher) (any, bool) {
	v, ok := exampleOf(s, m)
	if !ok {
		s.fail("no example for %s", describeM(m))
	}
	return v, ok
}

func exText(v any) string {
	if t, ok := textOf(v); ok {
		return t
	}
	if v == nil {
		return ""
	}
	return canon(v)
}

func hostExample(h string) string {
	if strings.HasPrefix(h, "*.") {
		return "ax" + h[1:]
	}
	if h == "" {
		return "api.sax.test"
	}
	return h
}

// encodeForm encodes a nested value as a form or query string with bracket keys.
func encodeForm(v any) string {
	var parts []string
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(x)) {
				key := k
				if prefix != "" {
					key = prefix + "[" + k + "]"
				}
				walk(key, x[k])
			}
		case []any:
			for i, e := range x {
				walk(prefix+"["+strconv.Itoa(i)+"]", e)
			}
		default:
			parts = append(parts, url.QueryEscape(prefix)+"="+url.QueryEscape(exText(x)))
		}
	}
	walk("", v)
	return strings.Join(parts, "&")
}

func setHeader(h http.Header, name string, v any) {
	base, sub, _ := strings.Cut(name, ".")
	text := exText(v)
	switch strings.ToLower(sub) {
	case "":
		h.Add(base, text)
	case "user", "password":
		u, p := "ax-user", "ax-password"
		if old := h.Get(base); strings.HasPrefix(old, "Basic ") {
			if raw, err := base64.StdEncoding.DecodeString(old[6:]); err == nil {
				u, p, _ = strings.Cut(string(raw), ":")
			}
		}
		if strings.ToLower(sub) == "user" {
			u = text
		} else {
			p = text
		}
		h.Set(base, "Basic "+base64.StdEncoding.EncodeToString([]byte(u+":"+p)))
	case "token":
		h.Set(base, "Bearer "+text)
	case "scheme":
		h.Set(base, text+" ax-token")
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// emit adds n events matching spec (n inside one window of length per, when per > 0), plus
// the events its filters' Vals need; as, if set, makes a reader find a value on them. It returns
// the last event added. An Or is built from its left side, or when that can't be, its right:
// each try starts from the state before it.
func (s *synth) emit(spec *setSpec, n int, per time.Duration, as func(d eventDraft) bool) (*FakeEvent, bool) {
	if spec == nil {
		return nil, s.fail("an empty set")
	}
	alts := spec.alternatives()
	switch len(alts) {
	case 0:
		return nil, s.fail("an empty set")
	case 1:
		saved := s.save()
		ev, ok := s.emitOne(spec, alts[0], n, per, as)
		if !ok {
			// A failed try leaves nothing behind (an Either's next alternative starts clean); its
			// notes say why it failed.
			notes := s.notes[len(saved.notes):]
			s.restore(saved)
			s.notes = append(s.notes, notes...)
		}
		return ev, ok
	}
	var notes []string
	for _, nodes := range alts {
		saved := s.save()
		if ev, ok := s.emitOne(spec, nodes, n, per, as); ok {
			return ev, true
		}
		notes = append(notes, s.notes[len(saved.notes):]...)
		s.restore(saved)
	}
	s.notes = append(s.notes, notes...)
	return nil, false
}

// tryEach tries each of as's builders (part picks synth or lose) until one succeeds: an Either's
// synthesis, a Both's loss. Each try starts from the state before it, so a failed try (a Both
// whose first part was built before its second failed) leaves nothing behind; the failures'
// notes are kept.
func (s *synth) tryEach(as []Assertion, part func(Assertion) func(*synth) bool) bool {
	var notes []string
	for _, a := range as {
		f := part(a)
		if f == nil {
			continue
		}
		saved := s.save()
		if f(s) {
			return true
		}
		notes = append(notes, s.notes[len(saved.notes):]...)
		s.restore(saved)
	}
	s.notes = append(s.notes, notes...)
	return false
}

// synthState is what a try of an Or's side can change.
type synthState struct {
	f     *Fake
	n     int
	memo  map[string]any
	notes []string
}

func (s *synth) save() synthState {
	memo := make(map[string]any, len(s.memo))
	for k, v := range s.memo {
		memo[k] = v
	}
	return synthState{f: s.f.clone(), n: s.n, memo: memo, notes: s.notes}
}

func (s *synth) restore(st synthState) {
	*s.f = *st.f
	s.n, s.memo, s.notes = st.n, st.memo, st.notes[:len(st.notes):len(st.notes)]
}

// emitOne adds n events built from one list of filters.
func (s *synth) emitOne(spec *setSpec, nodes []node, n int, per time.Duration, as func(d eventDraft) bool) (*FakeEvent, bool) {
	if spec.draft == nil {
		return nil, s.fail("can't synthesize events of kind %s", spec.kind)
	}
	d := spec.draft()
	ok := true
	for _, nd := range nodes {
		if !nd.synth(s, d) {
			ok = false
		}
	}
	if as != nil && !as(d) {
		ok = false
	}
	if !ok {
		return nil, false
	}
	m := d.meta()
	if n > 1 && !m.canCount {
		return nil, s.fail("Earliest or Latest leaves one event: more than one can't be synthesized")
	}
	var last *FakeEvent
	var first time.Duration
	for i := 0; i < n; i++ {
		e, good := d.finish(s, i)
		if !good {
			return nil, false
		}
		if e != nil {
			if m.turn != "" {
				e.Turn(m.turn)
			}
			if m.src != "" {
				e.By(m.src)
			}
			switch {
			case m.hasAt && i == 0:
				e.At(m.at)
			case per > 0 && i == 0:
				first = e.at()
			}
			if i == 0 && m.hasAt {
				first = m.at
			}
			if i > 0 && (per > 0 || m.hasAt) {
				step := time.Second
				if per > 0 {
					step = per / time.Duration(n)
				}
				e.At(first + time.Duration(i)*step)
			}
		}
		last = e
	}
	return last, true
}

// globExample is a path matching a glob; i varies its wildcards.
func globExample(g string, i int) string {
	var sb strings.Builder
	star := "ax"
	if i > 0 {
		star = "ax" + strconv.Itoa(i+1)
	}
	for j := 0; j < len(g); j++ {
		c := g[j]
		switch c {
		case '\\':
			if j+1 < len(g) {
				j++
				sb.WriteByte(g[j])
			}
		case '*':
			if j+1 < len(g) && g[j+1] == '*' {
				j++
				if j+1 < len(g) && g[j+1] == '/' {
					j++
				} else {
					sb.WriteString(star)
				}
				continue
			}
			sb.WriteString(star)
		case '?':
			sb.WriteByte('a')
		case '[':
			k := strings.IndexByte(g[j:], ']')
			if k < 0 {
				sb.WriteByte('[')
				continue
			}
			class := g[j+1 : j+k]
			if strings.HasPrefix(class, "!") || strings.HasPrefix(class, "^") {
				sb.WriteByte('_')
			} else if class != "" {
				sb.WriteByte(class[0])
			}
			j += k
		case '{':
			depth, k := 0, j
			for ; k < len(g); k++ {
				if g[k] == '{' {
					depth++
				} else if g[k] == '}' {
					depth--
					if depth == 0 {
						break
					}
				}
			}
			inner := g[j+1 : min(k, len(g))]
			alt := inner
			depth = 0
			for x := 0; x < len(inner); x++ {
				if inner[x] == '{' {
					depth++
				} else if inner[x] == '}' {
					depth--
				} else if inner[x] == ',' && depth == 0 {
					alt = inner[:x]
					break
				}
			}
			sb.WriteString(globExample(alt, i))
			j = k
		default:
			sb.WriteByte(c)
		}
	}
	out := sb.String()
	if out == "" || strings.HasSuffix(out, "/") {
		out += "ax.txt"
	}
	return out
}

// serializeFor writes structured content in the format a file's name implies.
func serializeFor(p string, v any) []byte {
	base := strings.ToLower(path.Base(p))
	ext := path.Ext(base)
	switch {
	case ext == ".toml":
		var lines []string
		var walk func(prefix string, v any)
		walk = func(prefix string, v any) {
			if m, ok := v.(map[string]any); ok && len(m) > 0 {
				for _, k := range slices.Sorted(maps.Keys(m)) {
					key := strconv.Quote(k)
					if prefix != "" {
						key = prefix + "." + key
					}
					walk(key, m[k])
				}
				return
			}
			lines = append(lines, prefix+" = "+mustJSON(v))
		}
		walk("", v)
		return []byte(strings.Join(lines, "\n") + "\n")
	case base == ".env" || strings.HasPrefix(base, ".env.") || ext == ".env":
		m, _ := v.(map[string]any)
		var lines []string
		for _, k := range slices.Sorted(maps.Keys(m)) {
			lines = append(lines, k+"="+exText(m[k]))
		}
		return []byte(strings.Join(lines, "\n") + "\n")
	}
	b, _ := json.MarshalIndent(v, "", "  ")
	return b
}
