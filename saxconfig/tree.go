package saxconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
)

// node is one JSON value with where it is in the document (a JSON Pointer, RFC 6901) and, for an
// object, its keys in the order written: filters apply in that order.
type node struct {
	path string
	kind byte // 'o' object, 'a' array, 's' string, 'n' number, 'b' bool, 'z' null
	keys []string
	obj  map[string]*node
	arr  []*node
	str  string
	num  json.Number
	b    bool
}

// parseTree decodes one JSON document, keeping key order. A key given twice is refused (readers
// disagree on which wins), as is anything after the document, and a document whose nodes and
// their paths would take far more memory than its own bytes (treeBudget).
func parseTree(b []byte) (*node, error) { return parseTreeAt(b, "") }

// parseTreeAt is parseTree with every node's path under at (a file's name and "#", a place in
// another document), so problems point there; at's bytes count against the budget like the rest.
func parseTreeAt(b []byte, at string) (*node, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	r := &treeReader{dec: dec, at: at, pathBytes: treePathBudget(len(b)), nodes: maxTreeNodes}
	if err := r.charge(len(at)); err != nil {
		return nil, err
	}
	n, err := r.read(at, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("more after the JSON document: a config is one object")
	}
	return n, nil
}

// maxDepth bounds nesting, so a hostile document can't exhaust the stack.
const maxDepth = 64

// Every node keeps its JSON Pointer, so a long key over many items (one 64 KiB key holding an
// array of 5,000 numbers) costs the key's length per item: a few kilobytes of JSON could ask for
// gigabytes. parseTree refuses a document past maxTreeNodes nodes, or whose paths add up to more
// than treePathBudget of its length (64 times it, at least 8 MiB), before building it.
const (
	maxTreeNodes     = 2_000_000
	minTreePathBytes = 8 << 20 // whatever the document's length
	treePathFactor   = 64      // path bytes allowed per byte of the document, past minTreePathBytes
)

// treePathBudget is the most path bytes a document of size bytes may have: max(8 MiB, 64 x size).
func treePathBudget(size int) int {
	if size > math.MaxInt/treePathFactor {
		return math.MaxInt
	}
	return max(minTreePathBytes, treePathFactor*size)
}

// treeReader reads one document's nodes, charging each node and its path against the budget
// before the path is built.
type treeReader struct {
	dec              *json.Decoder
	at               string // the root's path; errors show paths inside the document, without it
	pathBytes, nodes int    // left
}

// shown is path as an error shows it: inside the document.
func (r *treeReader) shown(path string) string { return shown(strings.TrimPrefix(path, r.at)) }

// charge counts one node whose path is size bytes, before the path is built.
func (r *treeReader) charge(size int) error {
	r.nodes--
	r.pathBytes -= size
	if r.nodes < 0 {
		return fmt.Errorf("the document has more than %d values: too large to read", maxTreeNodes)
	}
	if r.pathBytes < 0 {
		return errors.New("the document's keys repeat over too many values to read (long keys over many items or levels): shorten its keys or split it")
	}
	return nil
}

func (r *treeReader) read(path string, depth int) (*node, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("%s: nested deeper than %d levels", r.shown(path), maxDepth)
	}
	dec := r.dec
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("%s: %v", r.shown(path), err)
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			n := &node{path: path, kind: 'o', obj: map[string]*node{}}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, fmt.Errorf("%s: %v", r.shown(path), err)
				}
				k, _ := kt.(string)
				if _, dup := n.obj[k]; dup {
					return nil, fmt.Errorf("%s: key %q given twice", r.shown(path), k)
				}
				ek := escapePointer(k)
				if err := r.charge(len(path) + 1 + len(ek)); err != nil {
					return nil, err
				}
				child, err := r.read(path+"/"+ek, depth+1)
				if err != nil {
					return nil, err
				}
				n.keys = append(n.keys, k)
				n.obj[k] = child
			}
			if _, err := dec.Token(); err != nil {
				return nil, fmt.Errorf("%s: %v", r.shown(path), err)
			}
			return n, nil
		case '[':
			n := &node{path: path, kind: 'a'}
			for i := 0; dec.More(); i++ {
				ix := strconv.Itoa(i)
				if err := r.charge(len(path) + 1 + len(ix)); err != nil {
					return nil, err
				}
				child, err := r.read(path+"/"+ix, depth+1)
				if err != nil {
					return nil, err
				}
				n.arr = append(n.arr, child)
			}
			if _, err := dec.Token(); err != nil {
				return nil, fmt.Errorf("%s: %v", r.shown(path), err)
			}
			return n, nil
		}
	case string:
		return &node{path: path, kind: 's', str: t}, nil
	case json.Number:
		return &node{path: path, kind: 'n', num: t}, nil
	case bool:
		return &node{path: path, kind: 'b', b: t}, nil
	case nil:
		return &node{path: path, kind: 'z'}, nil
	}
	return nil, fmt.Errorf("%s: unexpected %v", r.shown(path), tok)
}

func escapePointer(k string) string {
	return strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1")
}

// shown is a path as messages show it: "/" for the root.
func shown(path string) string {
	if path == "" {
		return "/"
	}
	return path
}

// at is the child path for key k.
func (n *node) at(k string) string { return n.path + "/" + escapePointer(k) }

func (n *node) get(k string) *node {
	if n == nil || n.kind != 'o' {
		return nil
	}
	return n.obj[k]
}

// plain is n as Go's encoding/json would decode it (map[string]any, []any, string, float64,
// bool, nil), for values handed to sax as they are (a step's JSON body, a literal).
func (n *node) plain() any {
	switch n.kind {
	case 'o':
		m := make(map[string]any, len(n.keys))
		for _, k := range n.keys {
			m[k] = n.obj[k].plain()
		}
		return m
	case 'a':
		out := make([]any, len(n.arr))
		for i, c := range n.arr {
			out[i] = c.plain()
		}
		return out
	case 's':
		return n.str
	case 'n':
		f, _ := n.num.Float64()
		return f
	case 'b':
		return n.b
	}
	return nil
}

// raw re-encodes n as JSON, keys in the order written.
func (n *node) raw() []byte {
	var b bytes.Buffer
	n.write(&b)
	return b.Bytes()
}

func (n *node) write(b *bytes.Buffer) {
	switch n.kind {
	case 'o':
		b.WriteByte('{')
		for i, k := range n.keys {
			if i > 0 {
				b.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			b.Write(kb)
			b.WriteByte(':')
			n.obj[k].write(b)
		}
		b.WriteByte('}')
	case 'a':
		b.WriteByte('[')
		for i, c := range n.arr {
			if i > 0 {
				b.WriteByte(',')
			}
			c.write(b)
		}
		b.WriteByte(']')
	case 's':
		sb, _ := json.Marshal(n.str)
		b.Write(sb)
	case 'n':
		b.WriteString(n.num.String())
	case 'b':
		b.WriteString(strconv.FormatBool(n.b))
	default:
		b.WriteString("null")
	}
}

func (n *node) what() string {
	switch n.kind {
	case 'o':
		return "an object"
	case 'a':
		return "an array"
	case 's':
		return "a string"
	case 'n':
		return "a number"
	case 'b':
		return "true or false"
	}
	return "null"
}

// closest is the known key nearest to k, for "did you mean" (edit distance at most 3), or "".
func closest(k string, known []string) string {
	best, bestD := "", 4
	sorted := append([]string(nil), known...)
	sort.Strings(sorted)
	for _, c := range sorted {
		if d := editDistance(k, c); d < bestD {
			best, bestD = c, d
		}
	}
	return best
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}
