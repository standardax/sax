package conffmt

import (
	"reflect"
	"testing"
)

// Each format's parser reads values as the format's own parser does.
func TestFormatsReadValuesAsTheirSpec(t *testing.T) {
	for _, c := range []struct {
		name, file, src string
		want            any
	}{
		{"jsonc trailing comma inside a string", "a.json", "{\"a\": \"x,}\", // c\n}", map[string]any{"a": "x,}"}},
		{"jsonc trailing comma", "a.json", "{\"a\": [1, 2,], // c\n}", map[string]any{"a": []any{1.0, 2.0}}},
		{"toml escaped quote", "a.toml", `a = "x\"y"` + "\n", map[string]any{"a": `x"y`}},
		{"toml escapes", "a.toml", `a = "t\tné\\"` + "\n", map[string]any{"a": "t\tné\\"}},
		{"toml multi-line line-ending backslash", "a.toml", "a = \"\"\"\none \\\n   two\"\"\"\n", map[string]any{"a": "one two"}},
		{"yaml Inf and NaN are strings", "a.yaml", "a: Inf\nb: NaN\nc: infinity\nd: 1.5\ne: -2\n",
			map[string]any{"a": "Inf", "b": "NaN", "c": "infinity", "d": 1.5, "e": -2.0}},
		{"yaml top-level flow sequence", "a.yaml", "[1, 2]\n", []any{1.0, 2.0}},
		{"yaml ... inside a block scalar", "a.yaml", "a: |\n  x\n  ...\n  y\n", map[string]any{"a": "x\n...\ny\n"}},
		{"yaml ... ends the document", "a.yaml", "a: 1\n...\nb: 2\n", map[string]any{"a": 1.0}},
		{"env quoted then comment with quotes", ".env", `A="ok" # "note"` + "\n", map[string]any{"A": "ok"}},
		{"env escaped quote", ".env", `A="o\"k" # c` + "\n", map[string]any{"A": `o"k`}},
		{"env single quoted then comment", ".env", `A='ok' # 'note'` + "\n", map[string]any{"A": "ok"}},
	} {
		got, ok := ParseFile(c.file, []byte(c.src))
		if !ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %#v (ok %v), want %#v", c.name, got, ok, c.want)
		}
	}
}

// A block scalar line less indented than the scalar's first is YAML that doesn't parse, not a
// panic.
func TestYAMLDedentedBlockScalar(t *testing.T) {
	if v, ok := parseYAML("a: |\n      x\n    y\nb: 1\n"); ok {
		t.Errorf("parsed %#v", v)
	}
	if v, ok := parseYAML("a: |\n  x\n    y\nb: 1\n"); !ok || !reflect.DeepEqual(v, map[string]any{"a": "x\n  y\n", "b": 1.0}) {
		t.Errorf("an ordinary block scalar: %#v %v", v, ok)
	}
}
