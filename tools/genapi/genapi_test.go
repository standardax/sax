package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestGeneratedRootCurrent renders the root's declarations and checks they match sax.go and funcs.go.
func TestGeneratedRootCurrent(t *testing.T) {
	root := filepath.Join("..", "..")
	files, err := render(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		got, err := os.ReadFile(filepath.Join(root, f.Path))
		if err != nil || !bytes.Equal(got, f.Content) {
			t.Errorf("%s is out of date (%v): run go generate ./... from the module root", f.Path, err)
		}
	}
}

// TestRenderShapes: grouped, unnamed and variadic parameters are forwarded, a generic type is
// aliased with its parameters, constants keep every comment, and unexported names stay out.
func TestRenderShapes(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "internal", "sax")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := `package sax

import "time"

// Set is a set.
type Set[E any, F comparable] struct{ e E; f F }

type hidden int

// Kinds are kinds.
const (
	// A is a.
	A = "a"
	B Kind = 2 // B is b.
	c = 3
)

// Kind is a kind.
type Kind int

// Block blocks.
func Block(name, method string, to ...time.Duration) Kind { return 0 }

// Each takes an unnamed parameter.
func Each(Kind) {}

func lower() {}
`
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	files, err := render(root)
	if err != nil {
		t.Fatal(err)
	}
	got := string(files[0].Content) + string(files[1].Content)
	for _, want := range []string{
		"type Set[E any, F comparable] = sax.Set[E, F]\n",
		"\t// A is a.\n\tA = sax.A\n", "\tB = sax.B // B is b.\n", "// Kind is a kind.\ntype Kind = sax.Kind\n",
		"func Block(name, method string, to ...time.Duration) Kind {\n\treturn sax.Block(name, method, to...)\n}",
		"func Each(p0 Kind) {\n\tsax.Each(p0)\n}", "\t\"time\"\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("render lacks %q:\n%s", want, got)
		}
	}
	for _, not := range []string{"hidden", "lower", "sax.c"} {
		if strings.Contains(got, not) {
			t.Errorf("render holds unexported %s", not)
		}
	}
}

// TestRenderRefuses what a re-export can't keep: an exported variable (the root's copy would
// diverge from internal/sax's) and a generic function.
func TestRenderRefuses(t *testing.T) {
	for _, src := range []string{"var V = 1", "func G[T any](t T) T { return t }"} {
		root := t.TempDir()
		dir := filepath.Join(root, "internal", "sax")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package sax\n\n"+src+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := render(root); err == nil {
			t.Errorf("render accepted %q", src)
		}
	}
}
