package configv2

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// yamlReader turns yaml.v3's node tree into Nodes, refusing what v2's YAML leaves out before any
// value is read: anchors and aliases, merge keys, tags, keys that aren't text, a key given twice,
// and a value starting with "{{" that YAML read as a flow map (it must be quoted).
type yamlReader struct {
	b   []byte
	ln  *lines
	lim *limits
	d   *diags
	bad bool
}

// readYAML reads file's bytes as one YAML document. Problems go to d; the Node is nil when there
// was one.
func readYAML(file string, b []byte, lim *limits, d *diags) *Node {
	r := &yamlReader{b: b, ln: newLines(file, b), lim: lim, d: d}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			d.errPos(Pos{File: file, Line: 1, Col: 1}, "", "V-YAML", "the file is empty", "start it with version: 2")
		} else if p, tmpl, ok := r.unquotedTemplate(err); ok {
			d.errPos(p, "", "V-YAML-TEMPLATE", "a value starting with {{ must be quoted: YAML reads it as a map", "write "+quoted(tmpl))
		} else {
			d.errPos(r.errPos(err), "", "V-YAML", "YAML couldn't read the file near here: "+yamlMessage(err), "")
		}
		return nil
	}
	var next yaml.Node
	if err := dec.Decode(&next); !errors.Is(err, io.EOF) {
		p := Pos{File: file, Line: next.Line, Col: next.Column}
		if err != nil {
			p = r.errPos(err)
		}
		d.errPos(p, "", "V-YAML-FEATURE", "a config is one YAML document, and this file has more after a ---", "put each part in its own file and list it under include")
		return nil
	}
	if len(doc.Content) != 1 {
		d.errPos(Pos{File: file, Line: 1, Col: 1}, "", "V-YAML", "the file holds no value", "start it with version: 2")
		return nil
	}
	n := r.node(doc.Content[0], 0)
	if r.bad {
		return nil
	}
	return n
}

// valueTemplateRE finds a plain value that starts with {{: after "- " or "key: ".
var valueTemplateRE = regexp.MustCompile(`^(\s*(?:-\s+)*(?:[^\s#'"{\[-][^:#]*:\s+)?)(\{\{[^}]*\}\}[^#]*)`)

// unquotedTemplate finds the first value in the file that starts with an unquoted {{: YAML reads
// it as a flow map, and when text follows it, can't read the line at all.
// It's tried only for the error such a value causes, on the line yaml.v3 names or the next.
func (r *yamlReader) unquotedTemplate(err error) (Pos, string, bool) {
	if !strings.Contains(err.Error(), "did not find expected key") {
		return Pos{}, "", false
	}
	near := r.errPos(err).Line
	for i, start := range r.ln.starts {
		if i+1 < near || i+1 > near+1 {
			continue
		}
		end := len(r.b)
		if i+1 < len(r.ln.starts) {
			end = r.ln.starts[i+1] - 1
		}
		if m := valueTemplateRE.FindStringSubmatchIndex(string(r.b[start:end])); m != nil {
			line := string(r.b[start:end])
			return Pos{File: r.ln.file, Line: i + 1, Col: utf8.RuneCountInString(line[:m[4]]) + 1}, strings.TrimSpace(line[m[4]:m[5]]), true
		}
	}
	return Pos{}, "", false
}

var yamlLineRE = regexp.MustCompile(`^yaml: line (\d+): `)

// errPos is where yaml.v3 says a syntax error is.
func (r *yamlReader) errPos(err error) Pos {
	if m := yamlLineRE.FindStringSubmatch(err.Error()); m != nil {
		n, _ := strconv.Atoi(m[1])
		return Pos{File: r.ln.file, Line: n, Col: 1}
	}
	return Pos{File: r.ln.file, Line: 1, Col: 1}
}

func yamlMessage(err error) string {
	return yamlLineRE.ReplaceAllString(err.Error(), "")
}

func (r *yamlReader) pos(n *yaml.Node) Pos { return Pos{File: r.ln.file, Line: n.Line, Col: n.Column} }

func (r *yamlReader) fail(n *yaml.Node, code, msg, fix string) {
	r.bad = true
	r.d.errPos(r.pos(n), "", code, msg, fix)
}

// source is the text at n's position, to the end of its line (yaml.v3 counts columns in
// characters: the line's index finds the byte). It's the file's own bytes, never copied.
func (r *yamlReader) source(n *yaml.Node) []byte {
	off := r.ln.offset(n.Line, n.Column)
	if off < 0 {
		return nil
	}
	end := len(r.b)
	if n.Line < len(r.ln.starts) {
		end = r.ln.starts[n.Line]
	}
	return r.b[off:end]
}

// startsWith reports whether the text at n's position starts with prefix.
func (r *yamlReader) startsWith(n *yaml.Node, prefix string) bool {
	return bytes.HasPrefix(r.source(n), []byte(prefix))
}

func (r *yamlReader) node(y *yaml.Node, depth int) *Node {
	if depth >= r.lim.maxDepth {
		r.fail(y, "V-LIMIT", fmt.Sprintf("nested deeper than %d levels", r.lim.maxDepth), "")
		return nil
	}
	if r.lim.nodes--; r.lim.nodes < 0 {
		if !r.lim.reported {
			r.lim.reported = true
			r.fail(y, "V-LIMIT", "more than 100,000 values in the config and its includes", "")
		}
		r.bad = true
		return nil
	}
	if y.Kind == yaml.AliasNode {
		r.fail(y, "V-YAML-FEATURE", "aliases (*name) aren't allowed", "write the value out, or name shared steps in step_sets")
		return nil
	}
	if y.Anchor != "" {
		r.fail(y, "V-YAML-FEATURE", "anchors (&name) aren't allowed", "write the value out, or name shared steps in step_sets")
	}
	if y.Style&yaml.TaggedStyle != 0 || r.startsWith(y, "!") {
		r.fail(y, "V-YAML-FEATURE", "tags (!...) aren't allowed", "write the value as it is; quote it to make it text")
	}
	at := r.pos(y)
	switch y.Kind {
	case yaml.MappingNode:
		if y.Style&yaml.FlowStyle != 0 && r.startsWith(y, "{{") {
			r.fail(y, "V-YAML-TEMPLATE", "a value starting with {{ must be quoted: YAML reads it as a map",
				"write "+quoted(strings.TrimSpace(templateAt(string(r.source(y))))))
			return nil
		}
		n := &Node{Kind: Map, Pos: at}
		for i := 0; i+1 < len(y.Content); i += 2 {
			k, v := y.Content[i], y.Content[i+1]
			switch {
			case k.Kind == yaml.ScalarNode && k.Tag == "!!merge":
				r.fail(k, "V-YAML-FEATURE", "merge keys (<<) aren't allowed", "write the keys out, or name shared steps in step_sets")
				continue
			case k.Kind == yaml.AliasNode:
				r.fail(k, "V-YAML-FEATURE", "aliases (*name) aren't allowed", "write the key out")
				continue
			case k.Kind != yaml.ScalarNode:
				r.fail(k, "V-YAML-FEATURE", "a key must be text, not a list or map", "")
				continue
			case k.Style&yaml.TaggedStyle != 0 || r.startsWith(k, "!"):
				r.fail(k, "V-YAML-FEATURE", "tags (!...) aren't allowed", "")
				continue
			case len(k.Value) > r.lim.maxScalar:
				r.fail(k, "V-LIMIT", fmt.Sprintf("a key longer than %d KiB", r.lim.maxScalar>>10), "")
				continue
			case k.Tag != "!!str" && k.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) == 0:
				r.fail(k, "V-YAML-FEATURE", fmt.Sprintf("the key %s isn't text to every YAML reader", k.Value), fmt.Sprintf("quote it: '%s'", k.Value))
				continue
			}
			if k.Anchor != "" {
				r.fail(k, "V-YAML-FEATURE", "anchors (&name) aren't allowed", "")
				continue
			}
			if _, dup := n.Fields[k.Value]; dup {
				r.fail(k, "V-YAML", fmt.Sprintf("the key %q is given twice in this map", k.Value), "keep one")
				continue
			}
			child := r.node(v, depth+1)
			if child == nil {
				r.bad = true
				continue
			}
			n.set(k.Value, r.pos(k), child)
		}
		return n
	case yaml.SequenceNode:
		n := &Node{Kind: List, Pos: at}
		for _, c := range y.Content {
			child := r.node(c, depth+1)
			if child == nil {
				r.bad = true
				continue
			}
			n.Items = append(n.Items, child)
		}
		return n
	case yaml.ScalarNode:
		if len(y.Value) > r.lim.maxScalar {
			r.fail(y, "V-LIMIT", fmt.Sprintf("a value longer than %d KiB", r.lim.maxScalar>>10), "")
			return nil
		}
		return scalar(y, at)
	}
	r.fail(y, "V-YAML", "a value YAML couldn't read", "")
	return nil
}

// quoted is s as a quoted YAML scalar: single quotes, or double when it holds one.
func quoted(s string) string {
	if strings.Contains(s, "'") {
		return strconv.Quote(s)
	}
	return "'" + s + "'"
}

// templateAt is the {{...}} at the start of s.
func templateAt(s string) string {
	if i := strings.Index(s, "}}"); i >= 0 {
		return s[:i+2]
	}
	return s
}

// jsonNumberRE is a number as JSON writes it.
var jsonNumberRE = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// scalar reads a YAML scalar by YAML 1.2's core schema. A number YAML reads but JSON can't write
// (0x1F, 0o17, 02139, +5) is that number in JSON's form; infinities and NaN stay text. A
// timestamp (YAML 1.1) is text, as 1.2 reads it.
func scalar(y *yaml.Node, at Pos) *Node {
	plain := y.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) == 0
	n := &Node{Pos: at, Raw: y.Value, Plain: plain}
	switch y.Tag {
	case "!!int", "!!float":
		if s, ok := jsonNumber(y.Value); ok {
			n.Kind, n.Str = Number, s
			return n
		}
	case "!!bool":
		n.Kind, n.Bool = Bool, strings.EqualFold(y.Value, "true")
		return n
	case "!!null":
		n.Kind = Null
		return n
	}
	n.Kind, n.Str = String, y.Value
	return n
}

// jsonNumber is a YAML number in JSON's form.
func jsonNumber(s string) (string, bool) {
	t := strings.TrimPrefix(s, "+")
	if strings.Contains(t, "_") {
		return "", false
	}
	if strings.HasSuffix(t, ".") {
		t += "0"
	}
	if jsonNumberRE.MatchString(t) {
		return t, true
	}
	// YAML 1.2's core schema: 0x and 0o are hex and octal; any other leading zero is decimal.
	if u := strings.TrimPrefix(t, "-"); strings.HasPrefix(u, "0x") || strings.HasPrefix(u, "0o") {
		if i, err := strconv.ParseInt(t, 0, 64); err == nil {
			return strconv.FormatInt(i, 10), true
		}
		return "", false
	}
	neg := strings.HasPrefix(t, "-")
	digits := strings.TrimLeft(strings.TrimPrefix(t, "-"), "0")
	if digits == "" || digits[0] == '.' {
		digits = "0" + digits
	}
	if neg {
		digits = "-" + digits
	}
	if jsonNumberRE.MatchString(digits) {
		return digits, true
	}
	return "", false
}
