package query

import (
	"bytes"
	"encoding/json"
	"io"
)

// ObjectKeys walks the JSON document b and calls f with the keys of each object in it, at any
// depth (0 for the document itself), in the order they're written and repeats included, as each
// object closes. It returns false when b isn't exactly one JSON value or f returns false. A number
// too large for a float64 (1e400) is a value like any other.
//
// Parsers disagree on objects that repeat a key (Go and JavaScript keep the last, others the
// first or refuse) and on keys that differ only in case (Go's decoder folds case into a struct's
// fields; JavaScript and Python don't), so the guards that must read a body as every server would
// refuse such objects: Unstructured for a body, internal/mcp for a JSON-RPC message.
func ObjectKeys(b []byte, f func(depth int, keys []string) bool) bool {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	type frame struct {
		obj  bool
		keys []string
		key  bool // the next string token in this object is a key
	}
	var stack []*frame
	values := 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return values == 1 && len(stack) == 0
		}
		if err != nil {
			return false
		}
		var top *frame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{', '[':
				stack = append(stack, &frame{obj: d == '{', key: d == '{'})
				continue
			}
			done := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if done.obj && !f(len(stack), done.keys) {
				return false
			}
		} else if s, ok := tok.(string); ok && top != nil && top.obj && top.key {
			top.keys = append(top.keys, s)
			top.key = false
			continue
		}
		// A value ended: the next string in its object is a key; at the top, a document.
		if len(stack) == 0 {
			values++
		} else if p := stack[len(stack)-1]; p.obj {
			p.key = true
		}
	}
}
