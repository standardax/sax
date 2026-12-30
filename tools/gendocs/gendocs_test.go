package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain runs sax.Main for renderFlags when the test binary is its child.
func TestMain(m *testing.M) {
	if childCommand() != "" {
		runChild()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// TestGeneratedDocsCurrent renders the generated reference and checks it matches docs/run.
func TestGeneratedDocsCurrent(t *testing.T) {
	root := filepath.Join("..", "..")
	docs, err := render(root, os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range docs {
		got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(d.Path)))
		if err != nil {
			t.Errorf("%s: %v: run go generate ./... from the module root", d.Path, err)
			continue
		}
		if !bytes.Equal(got, d.Content) {
			t.Errorf("%s is out of date: run go generate ./... from the module root", d.Path)
		}
	}
}

// TestRenderDeterministic renders twice and checks both renders match.
func TestRenderDeterministic(t *testing.T) {
	a, err := renderSchemas(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	b, err := renderSchemas(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Error("two renders of schemas.md differ")
	}
}

// undocumentedFields is how many fields schemas.md describes with an empty cell, because their Go
// field has no doc comment. It only goes down: a new field comes with its comment (it is the
// field's description in schemas.md), and a change that documents old ones lowers the number.
const undocumentedFields = 0

// TestSchemaFieldsDocumented holds undocumentedFields: no new field of record.json, verdict.json,
// history or the other files reaches schemas.md without a description.
func TestSchemaFieldsDocumented(t *testing.T) {
	b, err := renderSchemas(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	var empty []string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "| `") && strings.HasSuffix(l, "|   |") {
			empty = append(empty, strings.SplitN(l, " |", 2)[0])
		}
	}
	switch n := len(empty); {
	case n > undocumentedFields:
		t.Errorf("%d fields have no description in schemas.md, over %d: give each new field a doc comment (its description). Undocumented: %s", n, undocumentedFields, strings.Join(empty, ", "))
	case n < undocumentedFields:
		t.Errorf("only %d fields lack a description now: lower undocumentedFields to %d", n, n)
	}
}

// TestReportSchemaRendered checks that report.json's top-level and nested types (including Stage,
// whose MarshalJSON only normalizes nil slices) render as field tables under their results aliases.
func TestReportSchemaRendered(t *testing.T) {
	b, err := renderSchemas(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{"## report.json\n", "### `results.Stage`\n", "### `results.Summary`\n", "### `results.Preflight`\n"} {
		if !strings.Contains(s, want) {
			t.Errorf("schemas.md missing %q", want)
		}
	}
	if strings.Contains(s, "results.Stage.MarshalJSON") {
		t.Error("results.Stage rendered as MarshalJSON instead of its struct fields")
	}
	if strings.Contains(s, "### `runfiles.") {
		t.Error("schemas.md has an unaliased runfiles type heading; alias it in package results")
	}
}
