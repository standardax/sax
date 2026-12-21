package repocheck

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// The public packages a suite's program imports beside sax link no more of sax than they say:
// checks imports no internal package itself (its questions read only the public Record, and
// apianswer's answer classifiers, which import nothing of sax),
// results, which reads a run folder, links only the run folder's types (rec, verdict, runfiles
// and proctrace, leaves that link nothing else of sax, and ready/words, the readiness words
// runfiles says a run's readiness in, which imports nothing) whatever sax's implementation needs, and
// checkconfig imports only the packages listed.
func TestPublicPackagesImportNoInternals(t *testing.T) {
	chdirRoot(t)
	const module = "github.com/standardax/sax"
	list := func(args ...string) []string {
		t.Helper()
		out, err := exec.Command("go", append([]string{"list"}, args...)...).Output()
		if err != nil {
			t.Fatalf("go list %s: %v", strings.Join(args, " "), err)
		}
		return strings.Fields(strings.NewReplacer("[", " ", "]", " ").Replace(string(out)))
	}
	for _, p := range list("-f", "{{.Imports}}", "./checks") {
		if strings.HasPrefix(p, module+"/internal/") {
			t.Errorf("checks imports %s", p)
		}
	}
	var got []string
	for _, p := range list("-deps", "-f", "{{.ImportPath}}", "./results") {
		if p == module || strings.HasPrefix(p, module+"/") {
			got = append(got, strings.TrimPrefix(p, module+"/"))
		}
	}
	slices.Sort(got)
	if want := []string{"internal/proctrace", "internal/rec", "internal/runfiles", "internal/verdict", "ready/words", "results"}; !slices.Equal(got, want) {
		t.Errorf("results links %v, want %v", got, want)
	}
	// ready reads records the way results does (its Request), so hosted and the grader share one
	// reading: it links what results links, the request parser that tells a GraphQL operation
	// (query, with sse for event streams), host patterns (pattern) and the public answer classifiers
	// (apianswer), and what the readiness pack scrubs with: the secret formats and redaction
	// (detect, redact, standin, the public scan), nothing else of sax.
	got = nil
	for _, p := range list("-deps", "-f", "{{.ImportPath}}", "./ready") {
		if p == module || strings.HasPrefix(p, module+"/") {
			got = append(got, strings.TrimPrefix(p, module+"/"))
		}
	}
	slices.Sort(got)
	if want := []string{"apianswer", "internal/detect", "internal/pattern", "internal/proctrace", "internal/query", "internal/rec", "internal/redact",
		"internal/runfiles", "internal/sse", "internal/standin", "internal/verdict", "ready", "ready/words", "results", "scan"}; !slices.Equal(got, want) {
		t.Errorf("ready links %v, want %v", got, want)
	}
	for _, p := range list("-f", "{{.Imports}}", "./ready/words") {
		if p == module || strings.HasPrefix(p, module+"/") {
			t.Errorf("ready/words imports %s: it imports nothing of sax", p)
		}
	}
	for _, p := range list("-f", "{{.Imports}}", "./apianswer") {
		if p == module || strings.HasPrefix(p, module+"/") {
			t.Errorf("apianswer imports %s: it imports nothing of sax", p)
		}
	}
	// checkconfig validates and estimates with the engine's own rules (the pick study's, the
	// harnesses', the proxy's guards, the crawl's scope, the placeholders' declared-prefix rule),
	// so it imports them rather than copying
	// them, and shows a URL in a problem as redact does (redact.ShownURL); through checks it links
	// sax itself. It validates a credential's declared refusals and a task's ready declaration with
	// package ready's own rules. Its own imports are pinned, so a new one is a
	// reviewed change to what the package rests on.
	got = nil
	for _, p := range list("-f", "{{.Imports}}", "./checkconfig") {
		if p == module || strings.HasPrefix(p, module+"/") {
			got = append(got, strings.TrimPrefix(p, module+"/"))
		}
	}
	slices.Sort(got)
	if want := []string{"checks", "internal/checkcatalog", "internal/crawl", "internal/detect", "internal/harness",
		"internal/harness/builtin", "internal/llm", "internal/mcptool", "internal/measure", "internal/pattern",
		"internal/price", "internal/proxy", "internal/redact", "internal/secrets", "internal/srcscan", "internal/standin", "internal/textfmt", "ready", "results"}; !slices.Equal(got, want) {
		t.Errorf("checkconfig imports %v, want %v", got, want)
	}
}

// scan is pure: it links only the detectors, the redactor, the record's types (with the process trace's) and the
// substitute marker of sax,
// nothing that reaches the network or runs a process, and neither it nor those packages import anything that reads
// files or the environment.
func TestScanIsPure(t *testing.T) {
	chdirRoot(t)
	const module = "github.com/standardax/sax"
	list := func(args ...string) []string {
		t.Helper()
		out, err := exec.Command("go", append([]string{"list"}, args...)...).Output()
		if err != nil {
			t.Fatalf("go list %s: %v", strings.Join(args, " "), err)
		}
		return strings.Fields(strings.NewReplacer("[", " ", "]", " ").Replace(string(out)))
	}
	var got []string
	for _, p := range list("-deps", "-f", "{{.ImportPath}}", "./scan") {
		switch {
		case p == module || strings.HasPrefix(p, module+"/"):
			got = append(got, strings.TrimPrefix(p, module+"/"))
		case p == "net" || p == "net/http" || p == "os/exec" || p == "syscall/js":
			t.Errorf("scan links %s", p)
		}
	}
	slices.Sort(got)
	if want := []string{"internal/detect", "internal/proctrace", "internal/rec", "internal/redact", "internal/standin", "scan"}; !slices.Equal(got, want) {
		t.Errorf("scan links %v, want %v", got, want)
	}
	for _, pkg := range []string{"./scan", "./internal/detect", "./internal/proctrace", "./internal/rec", "./internal/redact", "./internal/standin"} {
		for _, p := range list("-f", "{{.Imports}}", pkg) {
			switch p {
			case "os", "io/fs", "path/filepath", "net", "net/http", "os/exec", "syscall", "unsafe":
				t.Errorf("%s imports %s", pkg, p)
			}
		}
	}
}
