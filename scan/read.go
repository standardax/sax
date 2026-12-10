package scan

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
)

// MaxFindings is the most findings Scan returns for one file: past it, the file is known to hold secrets, and the
// rest aren't kept.
const MaxFindings = 1000

// maxPath is the longest Path a Finding holds, in bytes: a longer path keeps its end, after "…".
const maxPath = 256

// Scan reports every match of a built-in or declared format in b, in the order it reads them, at most MaxFindings.
// name says how b is read (a name ending in .json, in any case, string by string; .jsonl line by line; anything
// else, or JSON that doesn't parse, as text) and is each Finding's File, as given. Scan keeps nothing of b.
func (s *Scanner) Scan(name string, b []byte) []Finding {
	r := &reader{s: s, file: name, seen: map[findKey]bool{}}
	switch kindOf(name) {
	case jsonLines:
		eachLine(b, func(n, off int, text []byte, _ string) bool {
			r.line = n
			r.json(text, off)
			return !r.full()
		})
	case jsonDoc:
		r.json(b, 0)
	default:
		r.text(string(b), at{base: 0, exact: true}, FormRaw, 0)
	}
	return r.out
}

type fileKind int

const (
	textFile fileKind = iota
	jsonDoc
	jsonLines
)

func kindOf(name string) fileKind {
	n := strings.ToLower(name)
	switch {
	case strings.HasSuffix(n, ".jsonl"):
		return jsonLines
	case strings.HasSuffix(n, ".json"):
		return jsonDoc
	}
	return textFile
}

// eachLine calls f with each line of b (split at "\n", any length), its 1-based number, its offset in b, and "\r"
// when it ended in CRLF (set apart from text). b ending in "\n" ends in an empty line. f returns false to stop.
func eachLine(b []byte, f func(n, off int, text []byte, cr string) bool) {
	off := 0
	for n := 1; ; n++ {
		i := bytes.IndexByte(b[off:], '\n')
		end := len(b)
		if i >= 0 {
			end = off + i
		}
		text, cr := b[off:end], ""
		if k := len(text); k > 0 && text[k-1] == '\r' {
			text, cr = text[:k-1], "\r"
		}
		if !f(n, off, text, cr) || i < 0 {
			return
		}
		off = end + 1
	}
}

type findKey struct {
	line       int
	path       string
	offset     int
	form, kind string
}

type reader struct {
	s    *Scanner
	file string
	line int
	out  []Finding
	seen map[findKey]bool
	// path is the current JSON string's path, built once, when a finding first needs it; nil outside JSON.
	path func() string
}

// at is where a piece of text sits in the file: base is its offset (-1 when unknown), and exact says a match's
// offset within it is base plus the match's own (raw text outside JSON).
type at struct {
	base  int
	exact bool
}

func (r *reader) full() bool { return len(r.out) >= MaxFindings }

func (r *reader) add(kind, form string, offset int) {
	if r.full() {
		return
	}
	p := ""
	if r.path != nil {
		p = r.path()
	}
	k := findKey{line: r.line, path: p, offset: offset, form: form, kind: kind}
	if r.seen[k] {
		return
	}
	r.seen[k] = true
	r.out = append(r.out, Finding{File: r.file, Line: r.line, Path: p, Offset: offset, Form: form, Kind: kind})
}

// maxDepth is how many base64 decodings deep a text is read.
const maxDepth = 2

// text reads t raw, each of its escaped readings, and each base64 run in t and in its escaped readings decoded (to
// maxDepth). form is how t itself was reached: a match read in t is reported in that form, or as escaped when only
// an escaped reading of text reached raw holds it.
func (r *reader) text(t string, a at, form string, depth int) {
	if r.full() {
		return
	}
	offset := func(start int) int {
		if a.exact {
			return a.base + start
		}
		return a.base
	}
	spans, _ := r.s.set.Spans(t, detect.Position{})
	var rawHits map[string]bool // the bytes of the raw matches, for this call only: reported already
	for _, sp := range spans {
		if rawHits == nil {
			rawHits = map[string]bool{}
		}
		rawHits[t[sp.Start:sp.End]] = true
		r.add(sp.Kind, form, offset(sp.Start))
	}
	escForm, escAt := FormEscaped, at{base: -1}
	if form == FormBase64 {
		escForm, escAt = FormBase64, at{base: a.base}
	}
	redact.EachUnescaped(t, func(u string) bool {
		spans, _ := r.s.set.Spans(u, detect.Position{})
		for _, sp := range spans {
			if !rawHits[u[sp.Start:sp.End]] {
				r.add(sp.Kind, escForm, escAt.base)
			}
		}
		r.decoded(u, escAt, depth)
		return !r.full()
	})
	r.decoded(t, a, depth)
}

// decoded reads each base64 run in t decoded, below maxDepth.
func (r *reader) decoded(t string, a at, depth int) {
	if depth >= maxDepth {
		return
	}
	for _, run := range base64Runs(t) {
		if r.full() {
			return
		}
		dec := decode(t[run[0]:run[1]], run[2] == 1)
		if !printableRun(dec) {
			continue
		}
		child := at{base: a.base}
		if a.exact {
			child.base = a.base + run[0]
		}
		r.text(string(dec), child, FormBase64, depth+1)
	}
}

// minRun is the shortest base64 run read decoded: the encoding of a secret's shortest length.
const minRun = (detect.MinLen*4 + 2) / 3

// base64Runs are the runs in t a base64 text may be, each [start, end, url], at least minRun long: maximal runs of
// the standard alphabet ([A-Za-z0-9+/]), and the part of one after its last "/" or "+" (base64 that starts a URL's
// last path segment); and maximal runs of the URL alphabet ([A-Za-z0-9_-]) holding a "-" or "_" (one with neither is
// a standard run already). "=" ends a run, so key=<base64> is read from the base64.
func base64Runs(t string) [][3]int {
	var out [][3]int
	for _, url := range []bool{false, true} {
		for i := 0; i < len(t); {
			if !b64Byte(t[i], url) {
				i++
				continue
			}
			j, special, last := i, false, -1
			for j < len(t) && b64Byte(t[j], url) {
				switch t[j] {
				case '-', '_':
					special = true
				case '/', '+':
					last = j
				}
				j++
			}
			u := 0
			if url {
				u = 1
			}
			if j-i >= minRun && (!url || special) {
				out = append(out, [3]int{i, j, u})
			}
			if !url && last >= 0 && j-(last+1) >= minRun {
				out = append(out, [3]int{last + 1, j, 0})
			}
			i = j
		}
	}
	return out
}

func b64Byte(c byte, url bool) bool {
	if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
		return true
	}
	if url {
		return c == '-' || c == '_'
	}
	return c == '+' || c == '/'
}

// decode decodes a base64 run without padding, a trailing character that can't end a group dropped.
func decode(run string, url bool) []byte {
	if len(run)%4 == 1 {
		run = run[:len(run)-1]
	}
	enc := base64.RawStdEncoding
	if url {
		enc = base64.RawURLEncoding
	}
	b, err := enc.DecodeString(run)
	if err != nil {
		return nil
	}
	return b
}

// printableRun reports whether b holds detect.MinLen printable ASCII bytes in a row (tab, CR and LF count): every
// format's match is such a run, so a decoding without one holds none.
func printableRun(b []byte) bool {
	n := 0
	for _, c := range b {
		if c >= 0x20 && c <= 0x7e || c == '\t' || c == '\n' || c == '\r' {
			if n++; n >= detect.MinLen {
				return true
			}
			continue
		}
		n = 0
	}
	return false
}

var (
	fieldsOnce sync.Once
	fields     map[string]bool
)

// recordFields are the member names sax's record.json and requests.jsonl lines are written with (the JSON names of
// rec.Record's fields, and of every struct it holds, and a requests.jsonl line's own): the only object keys a path
// shows as they are. Any other key (a header's name, a map's key, a key an agent wrote) may be what a writer chose,
// part of a secret included, and is shown as "<key>".
func recordFields() map[string]bool {
	fieldsOnce.Do(func() {
		fields = map[string]bool{"t": true, "request": true, "truncated": true, "unrecognized": true}
		seen := map[reflect.Type]bool{}
		var walk func(reflect.Type)
		walk = func(t reflect.Type) {
			for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
				t = t.Elem()
			}
			if t.Kind() != reflect.Struct || seen[t] {
				return
			}
			seen[t] = true
			for i := 0; i < t.NumField(); i++ {
				f := t.Field(i)
				if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" && name != "-" {
					fields[name] = true
				}
				walk(f.Type)
			}
		}
		walk(reflect.TypeOf(rec.Record{}))
		walk(reflect.TypeOf(rec.Step{})) // steps.jsonl's lines
	})
	return fields
}

// keySegment is how a path shows an object key: as it is when it's one of recordFields, else "<key>".
func keySegment(k string) string {
	if recordFields()[k] {
		return k
	}
	return "<key>"
}

type frame struct {
	object bool
	n      int    // tokens in it so far (an object's keys and values both count)
	seg    string // an object's current key, as a path shows it
}

// pathOf is the path of the token last read in stack (a key, when isKey), at most maxPath bytes: built from its
// end, so a deep document costs no more than a shallow one. A longer path keeps its end, after "…".
func pathOf(stack []*frame, isKey bool) string {
	var segs []string
	size := 0
	i := len(stack) - 1
	for ; i >= 0 && size <= maxPath; i-- {
		f := stack[i]
		var seg string
		switch {
		case !f.object:
			seg = "[" + strconv.Itoa(f.n-1) + "]"
		case i == len(stack)-1 && isKey:
			seg = "<key>"
		default:
			seg = f.seg
		}
		if f.object && i > 0 {
			seg = "." + seg
		}
		segs = append(segs, seg)
		size += len(seg)
	}
	leftOut := i >= 0 // the path's outer segments weren't read
	var sb strings.Builder
	for j := len(segs) - 1; j >= 0; j-- {
		sb.WriteString(segs[j])
	}
	p := strings.TrimPrefix(sb.String(), ".")
	if leftOut || len(p) > maxPath {
		// Paths are ASCII (member names, "<key>", indices), so a byte cut splits no character.
		if keep := maxPath - len("…"); len(p) > keep {
			p = p[len(p)-keep:]
		}
		p = "…" + p
	}
	return p
}

// json reads b as one JSON value, every string (keys too) and number as text at its path; b that isn't one JSON
// value is read as text, starting at the file offset off.
func (r *reader) json(b []byte, off int) {
	if len(bytes.TrimSpace(b)) == 0 {
		return
	}
	asText := func() { r.text(string(b), at{base: off, exact: true}, FormRaw, 0) }
	if !json.Valid(b) {
		asText()
		return
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var stack []*frame
	isKey := false
	defer func() { r.path = nil }()
	scalar := func(v string) {
		var p *string
		r.path = func() string {
			if p == nil {
				s := pathOf(stack, isKey)
				p = &s
			}
			return *p
		}
		r.text(v, at{base: -1}, FormRaw, 0)
	}
	for !r.full() {
		tok, err := dec.Token()
		if err == io.EOF {
			return
		}
		if err != nil {
			// json.Valid said it reads: never here, but if it is, the whole is read as text.
			r.path = nil
			asText()
			return
		}
		if d, ok := tok.(json.Delim); ok && (d == '}' || d == ']') {
			stack = stack[:len(stack)-1]
			continue
		}
		isKey = false
		if len(stack) > 0 {
			top := stack[len(stack)-1]
			top.n++
			isKey = top.object && top.n%2 == 1
		}
		switch v := tok.(type) {
		case json.Delim:
			stack = append(stack, &frame{object: v == '{'})
		case string:
			scalar(v)
			if isKey {
				stack[len(stack)-1].seg = keySegment(v)
			}
		case json.Number:
			scalar(string(v))
		}
		isKey = false
	}
}
