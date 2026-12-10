package conffmt

import (
	"reflect"
	"testing"
)

// A block comment reads as whitespace, so one inside a token makes the file not parse,
// as real JSONC readers do.
func TestJSONCCommentIsWhitespace(t *testing.T) {
	for _, c := range []struct{ name, file, src string }{
		{"jsonc block comment joins numbers", "a.json", `{"x":1/* c */2}`},
		{"jsonc block comment joins true", "a.json", `{"x":tr/* c */ue}`},
	} {
		if v, ok := ParseFile(c.file, []byte(c.src)); ok {
			t.Errorf("%s: parsed %#v", c.name, v)
		}
	}
}

// A comment between tokens still reads.
func TestJSONCCommentBetweenTokens(t *testing.T) {
	for _, c := range []struct {
		name, file, src string
		want            any
	}{
		{"jsonc block comment between tokens", "a.json", "{\"x\":/* c\n */1}", map[string]any{"x": 1.0}},
	} {
		got, ok := ParseFile(c.file, []byte(c.src))
		if !ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %#v (ok %v), want %#v", c.name, got, ok, c.want)
		}
	}
}

// Comments and trailing commas come out in one pass: a comma that only whitespace and comments
// separate from its closer goes, at any depth; a comma, a // or a /* in a string stays; a // comment
// ends at a line feed only; an unterminated block comment fails.
func TestJSONCTrailingCommasAndComments(t *testing.T) {
	for _, c := range []struct {
		src  string
		want any // nil: refused
	}{
		{"[1, /* c */ ]", []any{1.0}},
		{"{\"a\": 1, // c\n}", map[string]any{"a": 1.0}},
		{"[[1,],]", []any{[]any{1.0}}},
		{"[,]", []any{}},
		{"[1,,]", nil},
		{`{"a": ",] // /* x", "b": [2,],}`, map[string]any{"a": ",] // /* x", "b": []any{2.0}}},
		{`{"a": "q\"", "b": 1,}`, map[string]any{"a": `q"`, "b": 1.0}},
		{"{\"a\": 1} // eof", map[string]any{"a": 1.0}},
		{"{\"a\": // c\r 1}", nil},
		{"{\"a\": 1 /* }", nil},
		{"{\"a\": 1 /*/}", nil},
	} {
		got, ok := ParseFile("a.json", []byte(c.src))
		if c.want == nil && ok || c.want != nil && (!ok || !reflect.DeepEqual(got, c.want)) {
			t.Errorf("%q: got %#v (ok %v), want %#v", c.src, got, ok, c.want)
		}
	}
}
