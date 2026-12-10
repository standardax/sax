package redact

import (
	"bytes"
	"io"
)

// Empty reports whether r replaces nothing (no value long enough to redact).
func (r *Redactor) Empty() bool { return r == nil || len(r.forms) == 0 }

// basicSpanMax is the longest "Basic <base64>" a Reader holds back to read whole.
const basicSpanMax = 16 << 10

// Reader redacts what it reads from src as String would, as the bytes stream: a value split
// across reads is still replaced. It holds back only a tail that could be the start of a form (or
// of a "Basic <base64>", up to 16 KiB), so a stream whose chunks end elsewhere (a server-sent
// event's blank line) passes through as it comes. Options.KeyShaped isn't applied. With nothing
// to redact it returns src.
func (r *Redactor) Reader(src io.Reader) io.Reader {
	if r.Empty() {
		return src
	}
	return &streamReader{r: r, src: src, buf: make([]byte, 32<<10)}
}

// LiveReader is Reader for a stream that outlives the values it must redact (a token issued
// while it's open): before redacting what each read from src returned it takes the Redactor
// current returns, so a value
// learned meanwhile is replaced in every byte read from then on. What's held back is raw, so the
// change never splits a form.
func LiveReader(src io.Reader, current func() *Redactor) io.Reader {
	return &streamReader{r: current(), cur: current, src: src, buf: make([]byte, 32<<10)}
}

type streamReader struct {
	cur  func() *Redactor // LiveReader's: the current Redactor, read before each scan
	r    *Redactor
	src  io.Reader
	buf  []byte
	in   []byte // read, not yet redacted (a tail that may start a form)
	out  []byte // redacted, not yet returned
	err  error  // src's, once it has one
	done bool
}

func (s *streamReader) Read(p []byte) (int, error) {
	for len(s.out) == 0 {
		if s.done {
			return 0, s.err
		}
		if s.cur != nil {
			s.r = s.cur()
		}
		if s.err != nil {
			// At EOF the held tail is real data that never became a form. On any other error it
			// may be the start of a value cut off by the failure: what's still held is dropped,
			// never passed on raw.
			eof := s.err == io.EOF
			out, rest := s.r.scan(s.in, eof)
			s.out = append(s.out, out...)
			if eof {
				s.out = append(s.out, rest...)
			}
			s.in, s.done = nil, true
			continue
		}
		n, err := s.src.Read(s.buf)
		s.in = append(s.in, s.buf[:n]...)
		s.err = err
		if s.cur != nil {
			s.r = s.cur() // the read may have waited: take what's current now
		}
		if err == nil && n > 0 {
			out, hold := s.r.scan(s.in, false)
			s.out = append(s.out, out...)
			// The held tail gets its own array, since out may share in's.
			s.in = append([]byte(nil), hold...)
		}
	}
	n := copy(p, s.out)
	s.out = s.out[n:]
	return n, nil
}

// scan replaces forms and Basic credentials in b as String does: at each position the longest
// form wins. Unless eof, it stops at the first position where a form, or a Basic credential,
// could start but b ends first, and returns the rest as hold.
func (r *Redactor) scan(b []byte, eof bool) (out, hold []byte) {
	if r == nil {
		return append([]byte(nil), b...), nil
	}
	out = make([]byte, 0, len(b))
	lit := 0
	for i := 0; i < len(b); {
		c := b[i]
		if c == 'b' || c == 'B' {
			n, more := basicAt(b[i:], eof)
			if more {
				return append(out, b[lit:i]...), b[i:]
			}
			if n > 0 {
				span := string(b[i : i+n])
				if m := MapBasic(span, r.rep.Replace); m != span {
					out = append(append(out, b[lit:i]...), m...)
					i += n
					lit = i
					continue
				}
			}
		}
		var matched []byte
		wait := false
		for _, f := range r.first[c] {
			if len(b)-i >= len(f) {
				if bytes.HasPrefix(b[i:], f) {
					matched = f
					break
				}
			} else if !eof && bytes.HasPrefix(f, b[i:]) {
				// A longer form could still match here: wait for more before trying shorter ones.
				wait = true
				break
			}
		}
		switch {
		case wait:
			return append(out, b[lit:i]...), b[i:]
		case matched != nil:
			out = append(append(out, b[lit:i]...), r.to[string(matched)]...)
			i += len(matched)
			lit = i
		default:
			i++
		}
	}
	return append(out, b[lit:]...), nil
}

// basicAt reads a "Basic <base64>" credential at the start of b, as basicRE matches one: its
// length, or 0 when there's none. more is true when b ends before it could be told (not eof).
func basicAt(b []byte, eof bool) (n int, more bool) {
	const pfx = "basic"
	if len(b) < len(pfx) {
		return 0, !eof && bytes.EqualFold(b, []byte(pfx[:len(b)]))
	}
	if !bytes.EqualFold(b[:len(pfx)], []byte(pfx)) {
		return 0, false
	}
	i := len(pfx)
	for i < len(b) && (b[i] == ' ' || b[i] == '\t') {
		i++
	}
	if i == len(pfx) {
		return 0, i == len(b) && !eof
	}
	j := i
	for j < len(b) && isB64(b[j]) {
		j++
	}
	for j < len(b) && b[j] == '=' {
		j++
	}
	switch {
	case j == len(b) && !eof && j < basicSpanMax:
		return 0, true
	case j == i:
		return 0, false
	}
	return j, false
}

func isB64(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/'
}
