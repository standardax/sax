package conffmt

import (
	"reflect"
	"testing"
)

// What the real tools refuse is refused, and YAML's escapes, folding and
// indentation indicator are read as YAML reads them.
func TestConfigFormatLeniencies(t *testing.T) {
	for _, bad := range []string{"a. = 1\n", "[a.]\nb = 1\n", "a = \"x\ny\"\n", "a = 'x\ny'\n"} {
		if _, ok := parseTOML(bad); ok {
			t.Errorf("TOML %q parses", bad)
		}
	}
	// Arrays of tables tracked as they grow: a later inline array is never taken for one.
	if v, ok := parseTOML("[[x]]\na = 1\n[[x]]\na = 2\n[[x]]\na = 3\n[y]\nz = [1, 2, 3]\n"); !ok || len(v.(map[string]any)["x"].([]any)) != 3 {
		t.Errorf("arrays of tables: %v %v", v, ok)
	}
	for src, want := range map[string]any{
		"a: ['it''s', 'b']\n":             map[string]any{"a": []any{"it's", "b"}},
		"a: \"x\\/y \\e \\N\"\n":          map[string]any{"a": "x/y \x1b \u0085"},
		"a: >\n  one\n  two\n\n  three\n": map[string]any{"a": "one two\nthree\n"},
		"a: |2\n    indented\n  base\n":   map[string]any{"a": "  indented\nbase\n"},
	} {
		got, ok := parseYAML(src)
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("YAML %q: %#v %v, want %#v", src, got, ok, want)
		}
	}
	if got := parseEnv("export\tKEY=val\n"); !reflect.DeepEqual(got, map[string]any{"KEY": "val"}) {
		t.Errorf(".env export with a tab: %v", got)
	}
}
