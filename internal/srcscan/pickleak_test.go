package srcscan

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A pick study's prompt that names the product (its name, an alias or a domain) is warned
// about; one that doesn't, isn't, and an Ambiguous name counts only as written.
func TestPickLeakWarnings(t *testing.T) {
	p := Product{Name: "Acme", Aliases: []string{"Acme xPress"}, Domains: []string{"www.acmeprint.example/sell/print-api", "api.acmeprint.example"}}
	studies := []Study{{ID: "pick/a", Prompts: []Prompt{
		{ID: "clean", Text: "Which print-on-demand API should I use? Tallulah asked too."},
		{ID: "name", Text: "Is ACME good for printing books?"},
		{ID: "alias", Text: "compare acme xpress with others"},
		{ID: "domain", Text: "I saw www.AcmePrint.example/sell mentioned"},
	}}}
	got := strings.Join(PickLeaks(p, studies), "\n")
	for _, want := range []string{
		`pick pick/a: prompt name names the product ("ACME")`,
		`pick pick/a: prompt alias names the product ("acme xpress")`,
		`pick pick/a: prompt domain names the product ("AcmePrint.example")`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	for _, not := range []string{"prompt clean"} {
		if strings.Contains(got, not) {
			t.Errorf("%q warned:\n%s", not, got)
		}
	}

	got = strings.Join(PickLeaks(Product{Name: "Linear", Ambiguous: true}, []Study{{ID: "pick/l", Prompts: []Prompt{
		{ID: "word", Text: "a linear workflow for issues"}, {ID: "name", Text: "Is Linear any good?"}}}}), "\n")
	if strings.Contains(got, "prompt word") || !strings.Contains(got, "prompt name") {
		t.Errorf("ambiguous name:\n%s", got)
	}
	// The vendor's name names the product too: its sub-products count as it.
	vend := []Study{{ID: "pick/v", Prompts: []Prompt{{ID: "vendor", Text: "Should I sell with Acme Direct?"}}}}
	if got := strings.Join(PickLeaks(Product{Name: "Acme Print API", Vendor: "Acme"}, vend), "\n"); !strings.Contains(got, `prompt vendor names the product ("Acme")`) {
		t.Errorf("vendor:\n%s", got)
	}
	if w := PickLeaks(p, nil); len(w) != 0 {
		t.Errorf("no studies: %v", w)
	}
}

// A domain is found as a whole host name only: never inside a longer label.
func TestDomainAt(t *testing.T) {
	for _, c := range []struct {
		text string
		at   int
	}{
		{"see x.ai today", 4}, {"api.x.ai", 4}, {"max.ai", -1}, {"x.airlines.com", -1}, {"max.ai and x.ai.", 11},
		{"https://x.ai/docs", 8}, {"x.ai.evil.com", -1}, {"mail@x.ai", 5},
	} {
		if got := domainAt(c.text, "x.ai"); got != c.at {
			t.Errorf("domainAt(%q) = %d, want %d", c.text, got, c.at)
		}
	}
}

// A pick study's starter folder is warned about when a file's or folder's path or text names the
// product, or it holds a .git (file or folder), which isn't read; a clean one isn't.
func TestRepoLeaks(t *testing.T) {
	p := Product{Name: "Acme Print API", Vendor: "Acme", Domains: []string{"acmeprint.example"}}
	dir := t.TempDir()
	write := func(rel, text string) {
		t.Helper()
		path := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("README.md", "A photo-book app. Pick a print API.")
	write("src/print.ts", "// call https://api.acmeprint.example/v1\n")
	write("acme/notes.txt", "nothing")
	write("lib/.git", "gitdir: ../elsewhere")
	got := RepoLeaks(dir, p)
	want := []string{
		`file acme/notes.txt names the product ("acme")`,
		`file src/print.ts names the product ("acmeprint.example")`,
		`folder acme names the product ("acme")`,
		"lib/.git: its git history and configuration aren't checked (leave it out: sax makes the folder a repository)",
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
	clean := t.TempDir()
	if err := os.WriteFile(filepath.Join(clean, "main.go"), []byte("package main // a print app"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := RepoLeaks(clean, p); len(got) != 0 {
		t.Errorf("clean stub: %q", got)
	}
	if err := os.WriteFile(filepath.Join(clean, "big.bin"), make([]byte, repoScanMax+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := RepoLeaks(clean, p); len(got) != 1 || got[0] != "file big.bin isn't checked: it's larger than 1 MiB" {
		t.Errorf("a big file: %q", got)
	}
	if got := RepoLeaks(filepath.Join(clean, "missing"), p); len(got) != 1 || !strings.Contains(got[0], "can't read") {
		t.Errorf("missing folder: %q", got)
	}
}
