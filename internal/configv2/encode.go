package configv2

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
)

// errTooLarge is an expansion that went past MaxExpansionBytes while it was written.
var errTooLarge = errors.New("the expansion is over its cap")

// capWriter is a buffer that refuses to grow past max bytes: the expansion is written into it a
// value at a time, so a config whose expansion would be huge stops at the cap, never holding
// more than it.
type capWriter struct {
	buf bytes.Buffer
	max int
}

func (w *capWriter) Write(p []byte) (int, error) {
	if w.buf.Len()+len(p) > w.max {
		n := w.max - w.buf.Len()
		w.buf.Write(p[:n])
		return n, errTooLarge
	}
	return w.buf.Write(p)
}

// countWriter counts what's written to it, up to max: past it, it stops the write.
type countWriter struct{ n, max int }

func (w *countWriter) Write(p []byte) (int, error) {
	if w.n += len(p); w.n > w.max {
		return len(p), errTooLarge
	}
	return len(p), nil
}

// writtenSize is how many bytes v takes as the document writes it (at depth 0), counted up to
// max+1 and no further.
func writtenSize(v any, max int) int {
	w := &countWriter{max: max}
	e := &docWriter{w: w}
	e.value(v, 0)
	return w.n
}

// writeDocument writes v as encoding/json's Encoder does with SetEscapeHTML(false) and
// SetIndent("", "  ") (the same bytes, the final newline too), a value at a time, so the writer
// can stop it: the expansion's document is never built whole beside the bytes.
func writeDocument(w io.Writer, v any) error {
	e := &docWriter{w: w}
	e.value(v, 0)
	e.str("\n")
	return e.err
}

type docWriter struct {
	w   io.Writer
	err error
}

func (e *docWriter) str(s string) {
	if e.err == nil {
		_, e.err = io.WriteString(e.w, s)
	}
}

func (e *docWriter) bytes(b []byte) {
	if e.err == nil {
		_, e.err = e.w.Write(b)
	}
}

func (e *docWriter) newline(depth int) {
	e.str("\n" + strings.Repeat("  ", depth))
}

// scalar writes v as one JSON value, HTML characters as they are.
func (e *docWriter) scalar(v any) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		if e.err == nil {
			e.err = err
		}
		return
	}
	e.bytes(bytes.TrimRight(b.Bytes(), "\n"))
}

// key writes an object's key. An obj's keys are written as json.Marshal writes them (HTML
// characters escaped), as obj.MarshalJSON writes them; a Go map's as the Encoder does.
func (e *docWriter) key(k string, html bool) {
	if html {
		b, err := json.Marshal(k)
		if err != nil {
			if e.err == nil {
				e.err = err
			}
			return
		}
		e.bytes(b)
	} else {
		e.scalar(k)
	}
	e.str(": ")
}

func (e *docWriter) value(v any, depth int) {
	if e.err != nil {
		return
	}
	switch t := v.(type) {
	case nil:
		e.str("null")
		return
	case *obj:
		if t == nil {
			e.str("null")
			return
		}
		if len(t.keys) == 0 {
			e.str("{}")
			return
		}
		e.str("{")
		for i, k := range t.keys {
			if i > 0 {
				e.str(",")
			}
			e.newline(depth + 1)
			e.key(k, true)
			e.value(t.vals[k], depth+1)
		}
		e.newline(depth)
		e.str("}")
		return
	case string, bool, JSONNumber, json.Number:
		e.scalar(t)
		return
	case json.Marshaler:
		if rv := reflect.ValueOf(t); rv.Kind() == reflect.Pointer && rv.IsNil() {
			e.str("null") // as encoding/json writes a nil pointer, never calling it
			return
		}
		b, err := t.MarshalJSON()
		if err != nil {
			if e.err == nil {
				e.err = err
			}
			return
		}
		var c, out bytes.Buffer
		if err := json.Compact(&c, b); err != nil {
			if e.err == nil {
				e.err = err
			}
			return
		}
		if err := json.Indent(&out, c.Bytes(), strings.Repeat("  ", depth), "  "); err != nil {
			if e.err == nil {
				e.err = err
			}
			return
		}
		e.bytes(out.Bytes())
		return
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface:
		if rv.IsNil() {
			e.str("null")
			return
		}
		e.value(rv.Elem().Interface(), depth)
	case reflect.Slice:
		if rv.IsNil() {
			e.str("null")
			return
		}
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			e.scalar(v) // base64, as encoding/json writes a []byte
			return
		}
		fallthrough
	case reflect.Array:
		if rv.Len() == 0 {
			e.str("[]")
			return
		}
		e.str("[")
		for i := range rv.Len() {
			if i > 0 {
				e.str(",")
			}
			e.newline(depth + 1)
			e.value(rv.Index(i).Interface(), depth+1)
		}
		e.newline(depth)
		e.str("]")
	case reflect.Map:
		if rv.IsNil() {
			e.str("null")
			return
		}
		if rv.Type().Key().Kind() != reflect.String {
			e.indented(v, depth)
			return
		}
		if rv.Len() == 0 {
			e.str("{}")
			return
		}
		keys := make([]string, 0, rv.Len())
		for _, k := range rv.MapKeys() {
			keys = append(keys, k.String())
		}
		slices.Sort(keys)
		e.str("{")
		for i, k := range keys {
			if i > 0 {
				e.str(",")
			}
			e.newline(depth + 1)
			e.key(k, false)
			e.value(rv.MapIndex(reflect.ValueOf(k).Convert(rv.Type().Key())).Interface(), depth+1)
		}
		e.newline(depth)
		e.str("}")
	case reflect.Struct:
		e.indented(v, depth)
	default:
		e.scalar(v)
	}
}

// indented writes v as the Encoder writes a nested value: encoded, then indented at depth.
func (e *docWriter) indented(v any, depth int) {
	var b, out bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		if e.err == nil {
			e.err = err
		}
		return
	}
	if err := json.Indent(&out, bytes.TrimRight(b.Bytes(), "\n"), strings.Repeat("  ", depth), "  "); err != nil {
		if e.err == nil {
			e.err = err
		}
		return
	}
	e.bytes(out.Bytes())
}
