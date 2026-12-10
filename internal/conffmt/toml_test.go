package conffmt

import (
	"reflect"
	"testing"
)

// Malformed or ambiguous TOML files read as not parsed, so an assertion can't pass on a
// value the real consumer would never see.
func TestHostileTOMLRefused(t *testing.T) {
	for _, c := range []struct{ name, file, src string }{
		{"toml duplicate key", "a.toml", "a=1\na=2\n"},
		{"toml scalar then table", "a.toml", "a=1\n[a]\nb=2\n"},
		{"toml table repeated", "a.toml", "[a]\nb=1\n[a]\nc=2\n"},
		{"toml dotted through a scalar", "a.toml", "a=1\na.b=2\n"},
		{"toml inline duplicate", "a.toml", "a={b=1, b=2}\n"},
		{"toml extend an inline table", "a.toml", "a={b=1}\n[a]\nc=2\n"},
		{"toml dotted into an inline table", "a.toml", "a={b=1}\na.c=2\n"},
		{"toml array of tables over an array", "a.toml", "a=[1]\n[[a]]\nb=1\n"},
		{"toml table over an array of tables", "a.toml", "[[a]]\nb=1\n[a]\nc=2\n"},
		{"toml dotted table then its header", "a.toml", "a.b=1\n[a]\nc=2\n"},
		{"toml dotted sub-table then its header", "a.toml", "[f]\napple.color=1\n[f.apple]\nx=2\n"},
		{"toml Inf", "a.toml", "x = Inf\n"},
		{"toml NaN", "a.toml", "x = NaN\n"},
		{"toml INF", "a.toml", "x = INF\n"},
		{"toml infinity", "a.toml", "x = infinity\n"},
		{"toml hex float", "a.toml", "x = 0x1p2\n"},
		{"toml leading dot", "a.toml", "x = .5\n"},
		{"toml double underscore", "a.toml", "x = 1__0\n"},
		{"toml bare word", "a.toml", "x = hello\n"},
	} {
		if v, ok := ParseFile(c.file, []byte(c.src)); ok {
			t.Errorf("%s: parsed %#v", c.name, v)
		}
	}
}

// Valid spellings the parsers used to refuse or misread and valid spellings the
// stricter checks must keep accepting.
func TestValidTOMLSpellingsRead(t *testing.T) {
	for _, c := range []struct {
		name, file, src string
		want            any
	}{
		{"toml escaped quotes in a multi-line string", "a.toml", "a = \"\"\"x\\\"\"\"y\"\"\"\n", map[string]any{"a": `x"""y`}},
		{"toml extra quote before the close", "a.toml", "a = \"\"\"x\"\"\"\"\n", map[string]any{"a": `x"`}},
		{"toml two extra quotes before the close", "a.toml", "a = \"\"\"x\"\"\"\"\"\n", map[string]any{"a": `x""`}},
		{"toml literal extra quote", "a.toml", "a = '''x''''\n", map[string]any{"a": `x'`}},
		{"toml CRLF after the opening", "a.toml", "a = \"\"\"\r\nx\"\"\"\n", map[string]any{"a": "x"}},
		{"toml literal CRLF after the opening", "a.toml", "a = '''\r\nx'''\n", map[string]any{"a": "x"}},
		{"toml arrays of tables append", "a.toml", "[[a]]\nb=1\n[a.c]\nd=1\n[[a]]\nb=2\n[a.c]\nd=2\n",
			map[string]any{"a": []any{map[string]any{"b": 1.0, "c": map[string]any{"d": 1.0}}, map[string]any{"b": 2.0, "c": map[string]any{"d": 2.0}}}}},
		{"toml super-table defined after its child", "a.toml", "[a.b]\nc=1\n[a]\nd=2\n",
			map[string]any{"a": map[string]any{"b": map[string]any{"c": 1.0}, "d": 2.0}}},
		{"toml dotted keys share a table", "a.toml", "a.b=1\na.c=2\n", map[string]any{"a": map[string]any{"b": 1.0, "c": 2.0}}},
		{"toml numbers", "a.toml", "a=1_000\nb=-0.5e+3\nc=0xff\nd=0o17\ne=0b101\nf=+3\ng=inf\nh=-nan\ni=6.02E23\n",
			map[string]any{"a": 1000.0, "b": -500.0, "c": 255.0, "d": 15.0, "e": 5.0, "f": 3.0, "g": "inf", "h": "-nan", "i": 6.02e23}},
		{"toml dates stay strings", "a.toml", "a=1979-05-27T07:32:00Z\nb=07:32:00\nc=1979-05-27\n",
			map[string]any{"a": "1979-05-27T07:32:00Z", "b": "07:32:00", "c": "1979-05-27"}},
	} {
		got, ok := ParseFile(c.file, []byte(c.src))
		if !ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %#v (ok %v), want %#v", c.name, got, ok, c.want)
		}
	}
}

// TOML 1.0 lets a header add a sub-table under tables dotted keys made, and walk through them; it
// may not define one of them again (TestHostileTOMLRefused).
func TestDottedTablesTakeSubTables(t *testing.T) {
	for _, src := range []string{
		"[f]\napple.color=1\n[f.apple.texture]\nsmooth=true\n",
		"a.b.c=1\n[a.b.d]\ne=2\n",
		"[a.b]\nc=1\n[a]\nd=2\n",
	} {
		if _, ok := ParseFile("a.toml", []byte(src)); !ok {
			t.Errorf("%q refused", src)
		}
	}
}
