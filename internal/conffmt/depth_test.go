package conffmt

import (
	"runtime/debug"
	"strings"
	"testing"
)

// Deeply nested input an agent writes is refused, not a stack overflow that kills the process.
func TestNestingLimit(t *testing.T) {
	// A small stack makes an unbounded recursion fail here, as a big file would at the default.
	defer debug.SetMaxStack(debug.SetMaxStack(16 << 20))
	n := 400000
	for _, c := range []struct{ name, file, src string }{
		{"toml arrays", "a.toml", "a = " + strings.Repeat("[", n) + "\n"},
		{"toml inline tables", "a.toml", "a = " + strings.Repeat("{b=", n) + "\n"},
		{"yaml flow", "a.yaml", "a: " + strings.Repeat("[", n) + "\n"},
		{"yaml top-level flow", "a.yaml", strings.Repeat("{a: ", n) + "\n"},
		{"yaml flow keys", "a.yaml", "a: " + strings.Repeat("{[", n) + "\n"},
		{"json", "a.json", strings.Repeat("[", n)},
	} {
		if v, ok := ParseFile(c.file, []byte(c.src)); ok {
			t.Errorf("%s: parsed %T", c.name, v)
		}
	}
	// Block nesting past the limit is refused too.
	var sb strings.Builder
	for i := 0; i <= maxDepth+1; i++ {
		sb.WriteString(strings.Repeat(" ", i) + "k:\n")
	}
	sb.WriteString(strings.Repeat(" ", maxDepth+2) + "k: 1\n")
	if _, ok := ParseFile("a.yaml", []byte(sb.String())); ok {
		t.Error("deep block nesting parsed")
	}
	// Nesting within the limit still parses.
	for _, c := range []struct{ file, src string }{
		{"a.toml", "a = " + strings.Repeat("[", 100) + strings.Repeat("]", 100) + "\n"},
		{"a.toml", "a = " + strings.Repeat("{b=", 100) + "1" + strings.Repeat("}", 100) + "\n"},
		{"a.yaml", "a: " + strings.Repeat("[", 100) + strings.Repeat("]", 100) + "\n"},
	} {
		if _, ok := ParseFile(c.file, []byte(c.src)); !ok {
			t.Errorf("%s: nesting of 100 refused", c.file)
		}
	}
}

// The limit is exact: a list or map maxDepth deep (counting from 0) holding a scalar reads; one
// more level doesn't.
func TestNestingBoundary(t *testing.T) {
	list := func(n int) string { return strings.Repeat("[", n) + "1" + strings.Repeat("]", n) }
	obj := func(n int) string { return strings.Repeat(`{"a":`, n) + "1" + strings.Repeat("}", n) }
	for _, c := range []struct {
		name, src string
		ok        bool
	}{
		{"lists at the limit", list(maxDepth + 1), true},
		{"lists past it", list(maxDepth + 2), false},
		{"maps at the limit", obj(maxDepth + 1), true},
		{"maps past it", obj(maxDepth + 2), false},
	} {
		if _, ok := ParseFile("a.json", []byte(c.src)); ok != c.ok {
			t.Errorf("%s: ok %v", c.name, !c.ok)
		}
	}
}

// TOML's dotted keys and headers nest tables in a loop, not by recursion, so they need their own
// limit; so does a header and a dotted key that are each within it but together past it.
func TestDottedNestingLimit(t *testing.T) {
	defer debug.SetMaxStack(debug.SetMaxStack(16 << 20))
	dotted := func(n int) string { return strings.TrimSuffix(strings.Repeat("a.", n), ".") }
	for _, c := range []struct{ name, file, src string }{
		{"dotted key", "a.toml", dotted(400000) + " = 1\n"},
		{"dotted header", "a.toml", "[" + dotted(400000) + "]\nb = 1\n"},
		{"array header", "a.toml", "[[" + dotted(400000) + "]]\nb = 1\n"},
		{"inline dotted key", "a.toml", "x = {" + dotted(400000) + " = 1}\n"},
		{"header and key", "a.toml", "[" + dotted(100) + "]\n" + dotted(100) + " = 1\n"},
		{"key and inline tables", "a.toml", dotted(100) + " = " + strings.Repeat("{b=", 100) + "1" + strings.Repeat("}", 100) + "\n"},
		{"yaml blocks and flow", "a.yaml", deepYAML(100) + strings.Repeat(" ", 101) + "k: " + strings.Repeat("[", 100) + strings.Repeat("]", 100) + "\n"},
		{"json", "a.json", strings.Repeat("[", 1000) + strings.Repeat("]", 1000)},
	} {
		if v, ok := ParseFile(c.file, []byte(c.src)); ok {
			t.Errorf("%s: parsed %T", c.name, v)
		}
	}
	for _, src := range []string{dotted(100) + " = 1\n", "[" + dotted(100) + "]\nb = 1\n"} {
		if _, ok := ParseFile("a.toml", []byte(src)); !ok {
			t.Errorf("%.20q: nesting of 100 refused", src)
		}
	}
}

func deepYAML(n int) string {
	var sb strings.Builder
	for i := 0; i < n; i++ {
		sb.WriteString(strings.Repeat(" ", i) + "k:\n")
	}
	return sb.String()
}

// FuzzParseFile checks that no input panics or overflows the stack, whatever the format.
func FuzzParseFile(f *testing.F) {
	for _, s := range []string{
		"a = [1, [2, {b = 3}]]\n[t]\nx = \"\"\"y\"\"\"\n[[u]]\nv = 1\n",
		"a:\n  - b: 1\n    c: [1, {d: e}]\n  - |\n    text\n",
		"{\"a\": [1, 2,], /* c */ \"b\": {}}",
		"A=1\nexport B=\"x\"\n",
		"a = " + strings.Repeat("[", 200) + "\n",
		"a: " + strings.Repeat("{b: ", 200) + "\n",
	} {
		for _, name := range []string{"a.toml", "a.yaml", "a.json", ".env"} {
			f.Add(name, []byte(s))
		}
	}
	f.Fuzz(func(t *testing.T, name string, b []byte) {
		ParseFile(name, b)
	})
}
