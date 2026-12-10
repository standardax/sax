// Package lineio splits a harness's output into lines, each at most MaxLine bytes, for the
// drivers: an agent's output (or an MCP server's) can't make the host hold an unbounded line.
package lineio

import (
	"bufio"
	"bytes"
	"fmt"
	"strings"
	"sync"
)

// MaxLine is the most of one line kept: a JSON event, a transcript line or a JSON-RPC message
// longer than this is cut (it no longer parses, so it's skipped as a bad line would be).
const MaxLine = 32 << 20

// Writer calls fn with each complete line (newline included) as it arrives. A line longer than
// MaxLine is given cut at MaxLine, with a newline added (so the next line isn't glued to it), and
// the rest of it, up to its newline, dropped.
type Writer struct {
	mu   sync.Mutex
	buf  []byte
	skip bool // dropping the rest of a line that was cut
	fn   func([]byte)
	cut  int
}

// NewWriter returns a Writer calling fn.
func NewWriter(fn func([]byte)) *Writer { return &Writer{fn: fn} }

// Write takes the next of the output, giving fn each line it completes.
func (w *Writer) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(b)
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if w.skip {
			if i < 0 {
				return n, nil
			}
			w.skip, b = false, b[i+1:]
			continue
		}
		if i < 0 {
			room := MaxLine - len(w.buf)
			if len(b) <= room {
				w.buf = append(w.buf, b...)
				return n, nil
			}
			w.buf = append(w.buf, b[:room]...)
			w.emitCut()
			return n, nil
		}
		if len(w.buf)+i > MaxLine { // the line's content, its newline aside
			w.buf = append(w.buf, b[:MaxLine-len(w.buf)]...)
			w.emitCut()
			w.skip = false // its newline is here
			b = b[i+1:]
			continue
		}
		line := append(w.buf, b[:i+1]...)
		w.buf = nil
		b = b[i+1:]
		w.fn(line)
	}
	return n, nil
}

func (w *Writer) emitCut() {
	line := append(w.buf, '\n')
	w.buf, w.skip = nil, true
	w.cut++
	w.fn(line)
}

// Flush gives what's left of an unended last line.
func (w *Writer) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 && !w.skip {
		w.fn(w.buf)
	}
	w.buf, w.skip = nil, false
}

// Cut is how many lines were cut at MaxLine.
func (w *Writer) Cut() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cut
}

// MaxTranscript is the most of a turn's output a Transcript keeps (sandbox.ExecOutputCap's size):
// every line is still parsed, only the copy kept stops growing.
const MaxTranscript = 64 << 20

// Transcript is a turn's output as received, line by line, for the run folder: at most
// MaxTranscript bytes of it. Its zero value is ready.
type Transcript struct {
	buf     []byte
	dropped bool
}

// Add keeps l, or what of it fits.
func (t *Transcript) Add(l []byte) {
	room := MaxTranscript - len(t.buf)
	if len(l) > room {
		t.buf, t.dropped = append(t.buf, l[:max(room, 0)]...), true
		return
	}
	t.buf = append(t.buf, l...)
}

// Bytes is what was kept.
func (t *Transcript) Bytes() []byte { return t.buf }

// Note says what of the turn's output was cut (w's lines over MaxLine, the transcript past
// MaxTranscript), for the run's notes; "" when nothing was.
func (t *Transcript) Note(w *Writer) string {
	var parts []string
	if n := w.Cut(); n > 0 {
		parts = append(parts, fmt.Sprintf("%d line(s) of its output passed %d MiB and were cut (they don't parse, so what they said is missing)", n, MaxLine>>20))
	}
	if t.dropped {
		parts = append(parts, fmt.Sprintf("its transcript passed %d MiB: only the first is kept", MaxTranscript>>20))
	}
	return strings.Join(parts, "; ")
}

// Read reads one line from br (newline included), at most max bytes of it: a longer line is
// returned cut, cut true, the rest of it read and dropped. err is br's (io.EOF at the end).
func Read(br *bufio.Reader, max int) (line []byte, cut bool, err error) {
	for {
		frag, e := br.ReadSlice('\n')
		keep := min(len(frag), max-len(line))
		line = append(line, frag[:keep]...)
		if keep < len(frag) {
			cut = true
		}
		if e == bufio.ErrBufferFull {
			continue
		}
		return line, cut, e
	}
}
