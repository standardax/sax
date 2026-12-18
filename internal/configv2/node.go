// Package configv2 reads a config written in sax's v2 format (sax.yaml or sax.json, with its
// includes) and expands it into a v1 config-suite document, which saxconfig and sax-check load as
// they load any vendor.json: there is one engine, and v2 is an authoring layer over it.
//
// Reading is strict and bounded. JSON is strict JSON, as v1's. YAML is read by gopkg.in/yaml.v3
// into a node tree only, and a validation layer refuses what v2 leaves out (anchors, aliases,
// merge keys, tags, several documents, duplicate keys, keys that aren't text) before any value is
// read. Both give the same tree of Nodes, each with the file, line and column it came from, so
// every diagnostic points at what the author wrote.
//
// This package never imports sax: it reads a file and writes a document.
package configv2

import (
	"fmt"
	"strconv"
	"strings"
)

// Kind is what a Node holds.
type Kind uint8

// The kinds of Node.
const (
	Map Kind = iota + 1
	List
	String
	Number
	Bool
	Null
)

// String is the kind's name as diagnostics say it.
func (k Kind) String() string {
	switch k {
	case Map:
		return "a map"
	case List:
		return "a list"
	case String:
		return "text"
	case Number:
		return "a number"
	case Bool:
		return "true or false"
	case Null:
		return "null"
	}
	return "nothing"
}

// Pos is where a value starts: its file (relative to the config root, as diagnostics name it),
// line and column, both from 1.
type Pos struct {
	File string
	Line int
	Col  int
}

// String is "file:line:col".
func (p Pos) String() string { return fmt.Sprintf("%s:%d:%d", p.File, p.Line, p.Col) }

// Node is one value of a config file.
//
// A scalar's Kind is how YAML 1.2's core schema (or JSON) reads it. Raw is its source text, for
// a field the schema types as text: `code: 0012` is the text "0012" there, never the number 12.
// Plain marks a YAML scalar written without quotes, which is the only kind whose reading depends
// on the reader (W-QUOTE).
type Node struct {
	Kind Kind
	Pos  Pos
	// Path is the value's place in the merged config, as diagnostics show it: cases[2].verify[0].
	Path string

	Keys   []string         // a map's keys, in the order written
	Fields map[string]*Node // a map's values, by key
	KeyPos map[string]Pos   // where each key is written
	Items  []*Node          // a list's items

	Str   string // a String's text; a Number's literal as JSON writes it
	Bool  bool
	Raw   string // a scalar's source text
	Plain bool   // a YAML scalar written without quotes
}

// Get is a map's value at key, or nil.
func (n *Node) Get(key string) *Node {
	if n == nil || n.Kind != Map {
		return nil
	}
	return n.Fields[key]
}

// Has reports whether a map has key.
func (n *Node) Has(key string) bool { return n.Get(key) != nil }

// Scalar reports whether n is text, a number, a boolean or null.
func (n *Node) Scalar() bool { return n != nil && n.Kind >= String }

// Text is the value as text, for a field typed text: a String's text, or a YAML plain scalar's
// source text whatever YAML would read it as (`0012`, `true`, `1.0`). A JSON number, a boolean
// written in JSON, null, a map and a list aren't text.
func (n *Node) Text() (string, bool) {
	switch {
	case n == nil:
		return "", false
	case n.Kind == String:
		return n.Str, true
	case n.Plain && n.Kind != Null:
		return n.Raw, true
	}
	return "", false
}

// set records a map's value.
func (n *Node) set(key string, at Pos, v *Node) {
	if n.Fields == nil {
		n.Fields = map[string]*Node{}
		n.KeyPos = map[string]Pos{}
	}
	n.Keys = append(n.Keys, key)
	n.Fields[key] = v
	n.KeyPos[key] = at
}

// Value is the node as encoding/json decodes JSON: map[string]any, []any, string, json-literal
// numbers (as Number), bool and nil. Map keys keep no order here; use the Node for order.
func (n *Node) Value() any {
	switch n.Kind {
	case Map:
		m := make(map[string]any, len(n.Keys))
		for _, k := range n.Keys {
			m[k] = n.Fields[k].Value()
		}
		return m
	case List:
		l := make([]any, len(n.Items))
		for i, it := range n.Items {
			l[i] = it.Value()
		}
		return l
	case String:
		return n.Str
	case Number:
		return JSONNumber(n.Str)
	case Bool:
		return n.Bool
	}
	return nil
}

// JSONNumber is a number's literal, written as it is.
type JSONNumber string

// MarshalJSON writes the literal.
func (j JSONNumber) MarshalJSON() ([]byte, error) { return []byte(j), nil }

// Float is the number's value.
func (n *Node) Float() (float64, bool) {
	if n == nil || n.Kind != Number {
		return 0, false
	}
	f, err := strconv.ParseFloat(n.Str, 64)
	return f, err == nil
}

// Int is the number's value when it is a whole number.
func (n *Node) Int() (int64, bool) {
	if n == nil || n.Kind != Number || strings.ContainsAny(n.Str, ".eE") {
		return 0, false
	}
	i, err := strconv.ParseInt(n.Str, 10, 64)
	return i, err == nil
}

// setPaths names every node's place under path.
func setPaths(n *Node, path string) {
	n.Path = path
	switch n.Kind {
	case Map:
		for _, k := range n.Keys {
			setPaths(n.Fields[k], joinKey(path, k))
		}
	case List:
		for i, it := range n.Items {
			setPaths(it, fmt.Sprintf("%s[%d]", path, i))
		}
	}
}

// joinKey is path.key, quoting a key that isn't a plain name ("body.\"last.event\"").
func joinKey(path, k string) string {
	if !plainKey(k) {
		k = strconv.Quote(k)
	}
	if path == "" {
		return k
	}
	return path + "." + k
}

func plainKey(k string) bool {
	if k == "" {
		return false
	}
	for _, r := range k {
		if !(r == '_' || r == '-' || r == '$' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}
