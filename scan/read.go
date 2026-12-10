package scan

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/redact"
)

// Scan reports every match of a built-in or declared format in b, in the order it reads them. name says how b is
// read (a .json file string by string, a .jsonl file line by line, anything else, or JSON that doesn't parse, as
// text) and is each Finding's File. Scan keeps nothing of b.
func (s *Scanner) Scan(name string, b []byte) []Finding {
	r := &reader{s: s, file: name, seen: map[findKey]bool{}}
	switch {
	case strings.HasSuffix(name, ".jsonl"):
		off := 0
		for i, line := range splitLines(b) {
			r.line = i + 1
			r.json(line.text, off)
			off += len(line.text) + len(line.eol) + 1
		}
	case strings.HasSuffix(name, ".json"):
		r.json(b, 0)
	default:
		r.text(string(b), at{base: 0, exact: true}, FormRaw, 0)
	}
	return r.out
}

type line struct {
	text []byte
	eol  string // "\r" when the line ended in CRLF
}

// splitLines splits b at each "\n", with no limit on a line's length; a "\r" before it is set apart. b ending in
// "\n" ends in an empty line, so the lines joined with "\n" are b again.
func splitLines(b []byte) []line {
	var out []line
	for {
		i := bytes.IndexByte(b, '\n')
		cur := b
		if i >= 0 {
			cur = b[:i]
		}
		l := line{text: cur}
		if n := len(cur); n > 0 && cur[n-1] == '\r' {
			l.text, l.eol = cur[:n-1], "\r"
		}
		out = append(out, l)
		if i < 0 {
			return out
		}
		b = b[i+1:]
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
	// path builds the current JSON path, only when a finding needs it; nil outside JSON.
	path func() string
}

// at is where a piece of text sits in the file: base is its offset (-1 when unknown), and exact says a match's
// offset within it is base plus the match's own (raw text outside JSON).
type at struct {
	base  int
	exact bool
}

func (r *reader) add(kind, form string, offset int) {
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

// text reads t raw, each of its escaped readings, and each base64 run in it decoded (to maxDepth). form is how t
// itself was reached: a match read in t is reported in that form, or as escaped when only an escaped reading of raw
// text holds it.
func (r *reader) text(t string, a at, form string, depth int) {
	offset := func(start int) int {
		if a.exact {
			return a.base + start
		}
		return a.base
	}
	spans, _ := r.s.set.Spans(t, detect.Position{})
	var rawHits map[string]bool // the bytes of the raw matches, for this call only
	for _, sp := range spans {
		if rawHits == nil {
			rawHits = map[string]bool{}
		}
		rawHits[t[sp.Start:sp.End]] = true
		r.add(sp.Kind, form, offset(sp.Start))
	}
	escForm, escOffset := FormEscaped, -1
	if form == FormBase64 {
		escForm, escOffset = FormBase64, a.base
	}
	redact.EachUnescaped(t, func(u string) bool {
		spans, _ := r.s.set.Spans(u, detect.Position{})
		for _, sp := range spans {
			if !rawHits[u[sp.Start:sp.End]] {
				r.add(sp.Kind, escForm, escOffset)
			}
		}
		return true
	})
	if depth >= maxDepth {
		return
	}
	for _, run := range base64Runs(t) {
		dec := decode(t[run[0]:run[1]], run[2] == 1)
		if !printableRun(dec) {
			continue
		}
		child := at{base: -1}
		if a.exact {
			child.base = a.base + run[0]
		} else {
			child.base = a.base
		}
		r.text(string(dec), child, FormBase64, depth+1)
	}
}

// minRun is the shortest base64 run read decoded: the encoding of a secret's shortest length.
const minRun = (detect.MinLen*4 + 2) / 3

// base64Runs are the runs in t a base64 text may be: maximal runs of the standard alphabet ([A-Za-z0-9+/]), and of
// the URL alphabet ([A-Za-z0-9_-]) holding a "-" or "_" (one with neither is a standard run already), each at least
// minRun long, before any "=" (which ends a run, so key=<base64> is read from the base64). Each is [start, end,
// url].
func base64Runs(t string) [][3]int {
	var out [][3]int
	for _, url := range []bool{false, true} {
		for i := 0; i < len(t); {
			if !b64Byte(t[i], url) {
				i++
				continue
			}
			j, special := i, false
			for j < len(t) && b64Byte(t[j], url) {
				if t[j] == '-' || t[j] == '_' {
					special = true
				}
				j++
			}
			if j-i >= minRun && (!url || special) {
				u := 0
				if url {
					u = 1
				}
				out = append(out, [3]int{i, j, u})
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

// keyNameRE is an object key a path may show as it is.
var keyNameRE = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

// keySegment is how a path shows an object key: as it is when it's a plain name that doesn't look random and
// matches no format, else "<key>".
func (r *reader) keySegment(k string) string {
	if !keyNameRE.MatchString(k) || detect.Random(k) {
		return "<key>"
	}
	if spans, _ := r.s.set.Spans(k, detect.Position{}); len(spans) > 0 {
		return "<key>"
	}
	return k
}

type frame struct {
	object bool
	n      int    // tokens in it so far (an object's keys and values both count)
	seg    string // an object's current key, as a path shows it
}

// json reads b as one JSON value, every string (keys too) and number as text at its path; b that isn't one JSON
// value is read as text, starting at the file offset off.
func (r *reader) json(b []byte, off int) {
	if len(bytes.TrimSpace(b)) == 0 {
		return
	}
	if !json.Valid(b) {
		r.text(string(b), at{base: off, exact: true}, FormRaw, 0)
		return
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var stack []*frame
	isKey := false
	r.path = func() string {
		var sb strings.Builder
		for i, f := range stack {
			top := i == len(stack)-1
			switch {
			case !f.object:
				sb.WriteString("[" + strconv.Itoa(f.n-1) + "]")
			case top && isKey:
				if sb.Len() > 0 {
					sb.WriteByte('.')
				}
				sb.WriteString("<key>")
			default:
				if sb.Len() > 0 {
					sb.WriteByte('.')
				}
				sb.WriteString(f.seg)
			}
		}
		return sb.String()
	}
	defer func() { r.path = nil }()
	scalar := func(v string) { r.text(v, at{base: -1}, FormRaw, 0) }
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return
		}
		if err != nil {
			return // json.Valid said it reads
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
				stack[len(stack)-1].seg = r.keySegment(v)
			}
		case json.Number:
			scalar(string(v))
		}
		isKey = false
	}
}
