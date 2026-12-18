package configv2

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"unicode/utf8"
)

// lines finds a byte offset's line and column, the column in characters (as yaml.v3 counts
// them). Each line's character offsets are indexed once, the first time a position on it is
// asked for, and only for a line that isn't all ASCII: a long line is never scanned per node.
type lines struct {
	file   string
	b      []byte
	starts []int  // each line's first byte
	ascii  []bool // each line holds only ASCII bytes
	runes  map[int][]int
}

func newLines(file string, b []byte) *lines {
	l := &lines{file: file, b: b, starts: []int{0}, ascii: []bool{true}}
	for i, c := range b {
		switch {
		case c == '\n':
			l.starts = append(l.starts, i+1)
			l.ascii = append(l.ascii, true)
		case c >= utf8.RuneSelf:
			l.ascii[len(l.ascii)-1] = false
		}
	}
	return l
}

// line is the line (from 0) holding byte off.
func (l *lines) line(off int) int {
	return sort.Search(len(l.starts), func(i int) bool { return l.starts[i] > off }) - 1
}

// end is the byte after line i's last (its newline, or the end of the file).
func (l *lines) end(i int) int {
	if i+1 < len(l.starts) {
		return l.starts[i+1] - 1
	}
	return len(l.b)
}

// runeStarts is line i's index: the byte offset, from the line's start, of each character.
func (l *lines) runeStarts(i int) []int {
	if idx, ok := l.runes[i]; ok {
		return idx
	}
	line := l.b[l.starts[i]:l.end(i)]
	idx := make([]int, 0, utf8.RuneCount(line))
	for off := 0; off < len(line); {
		idx = append(idx, off)
		_, w := utf8.DecodeRune(line[off:])
		off += w
	}
	if l.runes == nil {
		l.runes = map[int][]int{}
	}
	l.runes[i] = idx
	return idx
}

// pos is byte off's place: its line, and its column in characters, both from 1.
func (l *lines) pos(off int) Pos {
	if off < 0 {
		off = 0
	}
	i := l.line(off)
	col := off - l.starts[i]
	if !l.ascii[i] {
		col = sort.SearchInts(l.runeStarts(i), col)
	}
	return Pos{File: l.file, Line: i + 1, Col: col + 1}
}

// offset is the byte offset of line's col-th character (both from 1), or -1 when there's none.
func (l *lines) offset(line, col int) int {
	if line < 1 || line > len(l.starts) || col < 1 {
		return -1
	}
	i := line - 1
	c := col - 1
	if l.ascii[i] {
		if l.starts[i]+c > l.end(i) {
			return -1
		}
		return l.starts[i] + c
	}
	idx := l.runeStarts(i)
	switch {
	case c < len(idx):
		return l.starts[i] + idx[c]
	case c == len(idx):
		return l.end(i)
	}
	return -1
}

// limits bound what one load reads.
type limits struct {
	nodes     int // nodes left to read, across every file
	maxScalar int
	maxDepth  int
	reported  bool // the node limit's error was given
}

// errLimitQuiet is the node limit, already reported.
var errLimitQuiet = errLimit{""}

// errLimit is a read that went past a limit: the error names it.
type errLimit struct{ msg string }

func (e errLimit) Error() string { return e.msg }

// jsonReader reads one JSON document into Nodes, strictly: a key given twice, and anything after
// the document, are refused, as v1's loader refuses them (saxconfig's parseTree).
type jsonReader struct {
	b   []byte
	dec *json.Decoder
	ln  *lines
	lim *limits
}

// readJSON reads file's bytes as one JSON document.
func readJSON(file string, b []byte, lim *limits) (*Node, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	r := &jsonReader{b: b, dec: dec, ln: newLines(file, b), lim: lim}
	n, err := r.value(0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, r.errAt(int(dec.InputOffset()), errors.New("more after the JSON document: a config is one object"))
	}
	return n, nil
}

// start is where the next token begins: past white space, ':' and ','.
func (r *jsonReader) start() int {
	off := int(r.dec.InputOffset())
	for off < len(r.b) {
		switch r.b[off] {
		case ' ', '\t', '\r', '\n', ':', ',':
			off++
			continue
		}
		break
	}
	return off
}

func (r *jsonReader) errAt(off int, err error) error {
	var se *json.SyntaxError
	if errors.As(err, &se) {
		off = int(se.Offset)
	}
	return posError{r.ln.pos(off), err.Error()}
}

// posError is a read error at a place in a file.
type posError struct {
	pos Pos
	msg string
}

func (e posError) Error() string { return e.pos.String() + ": " + e.msg }

func (r *jsonReader) value(depth int) (*Node, error) {
	if depth >= r.lim.maxDepth {
		off := r.start()
		return nil, posError{r.ln.pos(off), fmt.Sprintf("nested deeper than %d levels", r.lim.maxDepth)}
	}
	if r.lim.nodes--; r.lim.nodes < 0 {
		if r.lim.reported {
			return nil, errLimitQuiet
		}
		r.lim.reported = true
		return nil, errLimit{"more than 100,000 values in the config and its includes"}
	}
	off := r.start()
	at := r.ln.pos(off)
	tok, err := r.dec.Token()
	if err != nil {
		return nil, r.errAt(off, err)
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			n := &Node{Kind: Map, Pos: at}
			for r.dec.More() {
				koff := r.start()
				kt, err := r.dec.Token()
				if err != nil {
					return nil, r.errAt(koff, err)
				}
				k, _ := kt.(string)
				if len(k) > r.lim.maxScalar {
					return nil, posError{r.ln.pos(koff), fmt.Sprintf("a key longer than %d KiB", r.lim.maxScalar>>10)}
				}
				if _, dup := n.Fields[k]; dup {
					return nil, posError{r.ln.pos(koff), fmt.Sprintf("key %q given twice", k)}
				}
				child, err := r.value(depth + 1)
				if err != nil {
					return nil, err
				}
				n.set(k, r.ln.pos(koff), child)
			}
			if _, err := r.dec.Token(); err != nil {
				return nil, r.errAt(r.start(), err)
			}
			return n, nil
		case '[':
			n := &Node{Kind: List, Pos: at}
			for r.dec.More() {
				child, err := r.value(depth + 1)
				if err != nil {
					return nil, err
				}
				n.Items = append(n.Items, child)
			}
			if _, err := r.dec.Token(); err != nil {
				return nil, r.errAt(r.start(), err)
			}
			return n, nil
		}
	case string:
		if len(t) > r.lim.maxScalar {
			return nil, posError{at, fmt.Sprintf("a value longer than %d KiB", r.lim.maxScalar>>10)}
		}
		return &Node{Kind: String, Pos: at, Str: t, Raw: t}, nil
	case json.Number:
		if len(t) > r.lim.maxScalar {
			return nil, posError{at, fmt.Sprintf("a value longer than %d KiB", r.lim.maxScalar>>10)}
		}
		return &Node{Kind: Number, Pos: at, Str: t.String(), Raw: t.String()}, nil
	case bool:
		return &Node{Kind: Bool, Pos: at, Bool: t, Raw: fmt.Sprint(t)}, nil
	case nil:
		return &Node{Kind: Null, Pos: at, Raw: "null"}, nil
	}
	return nil, posError{at, fmt.Sprintf("unexpected %v", tok)}
}
