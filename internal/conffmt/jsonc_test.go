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
