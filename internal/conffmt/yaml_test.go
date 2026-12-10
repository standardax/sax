package conffmt

import (
	"reflect"
	"testing"
)

// Malformed, partly read or ambiguous YAML files read as not parsed, so an assertion can't pass on a
// value the real consumer would never see.
func TestHostileYAMLRefused(t *testing.T) {
	for _, c := range []struct{ name, file, src string }{
		{"yaml seq then mapping", "a.yaml", "- x\nkey: value\n"},
		{"yaml misindent hides later keys", "a.yaml", "a:\n    b: 1\n  c: 2\nd: 3\n"},
		{"yaml nested misindent", "a.yaml", "a:\n  - x\n  key: v\nb: 1\n"},
		{"yaml >= isn't a block scalar", "a.yaml", "requires: >=1.0\nother: 2\n"},
		{"yaml |x isn't a block scalar", "a.yaml", "a:\n  r: |x\n  other: 2\n"},
	} {
		if v, ok := ParseFile(c.file, []byte(c.src)); ok {
			t.Errorf("%s: parsed %#v", c.name, v)
		}
	}
}

// Valid spellings the parsers used to refuse or misread and valid spellings the
// stricter checks must keep accepting.
func TestValidYAMLSpellingsRead(t *testing.T) {
	for _, c := range []struct {
		name, file, src string
		want            any
	}{
		{"yaml --- before a flow collection", "a.yaml", "---\n[1, 2]\n", []any{1.0, 2.0}},
		{"yaml comment before a flow collection", "a.yaml", "# c\n---\n{a: 1}\n", map[string]any{"a": 1.0}},
		{"yaml quoted key with escaped quote", "a.yaml", `"a\"b": 1` + "\n", map[string]any{`a"b`: 1.0}},
		{"yaml single-quoted key with doubled quote", "a.yaml", "'it''s': 1\n", map[string]any{"it's": 1.0}},
		{"yaml block scalar headers", "a.yaml", "a: |-\n  x\nb: >+\n  y\nc: |2\n  z\nd: >-2\n  w\n",
			map[string]any{"a": "x", "b": "y\n", "c": "z\n", "d": "w"}},
		{"yaml compact sequence under a key", "a.yaml", "a:\n- x\nb: 1\n", map[string]any{"a": []any{"x"}, "b": 1.0}},
		{"yaml comment before ---", "a.yaml", "# c\n---\na: 1\n", map[string]any{"a": 1.0}},
		{"yaml trailing comments and blanks", "a.yaml", "a: 1\n\n# end\n", map[string]any{"a": 1.0}},
	} {
		got, ok := ParseFile(c.file, []byte(c.src))
		if !ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %#v (ok %v), want %#v", c.name, got, ok, c.want)
		}
	}
}
