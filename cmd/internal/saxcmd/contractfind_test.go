package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/clicontract"
)

// contractDir is testdata/contract, absolute: the tests run in folders of their own.
var contractDir = must(filepath.Abs(filepath.Join("testdata", "contract")))

// exampleAbs is examples/check/vendor.json, absolute.
var exampleAbs = must(filepath.Abs(examplePath))

// contractFixture is a file of testdata/contract.
func contractFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(contractDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// findStub stands in for the operations sax test find and sax test <domain> lower to: the check
// writes the fixture probe.json into its -run-dir, the brief its three files into -out-dir; each
// prints a legacy line on stdout (which the contract discards) and a progress line on stderr, and
// exits code. write false writes nothing (a refusal before any data).
func findStub(t *testing.T, code int, write bool, stderrText string) *[]op {
	t.Helper()
	var ran []op
	old := execOp
	t.Cleanup(func() { execOp = old })
	execOp = func(_ context.Context, o op, stdout, stderr io.Writer) int {
		ran = append(ran, o)
		fmt.Fprint(stdout, "LEGACY STDOUT: the old report")
		if d := argValue(o.Args, "run-dir"); d != "" && !strings.HasPrefix(d, "old") {
			fmt.Fprintf(stdout, " · run dir: %s", d) // the check's footer names its folder
		}
		fmt.Fprintln(stdout)
		fmt.Fprint(stderr, stderrText)
		if !write {
			return code
		}
		files := map[string]string{}
		var dir string
		switch o.Handler {
		case opCheck:
			dir, files["probe.json"] = argValue(o.Args, "run-dir"), "probe.json"
		case opBrief:
			dir = argValue(o.Args, "out-dir")
			files["probe.json"], files["brief.json"], files["brief.md"] = "probe.json", "brief.json", "brief.md"
		default:
			t.Errorf("ran %v", o)
			return 1
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for to, from := range files {
			if err := os.WriteFile(filepath.Join(dir, to), contractFixture(t, from), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return code
	}
	return &ran
}

// fixedClock makes the header's elapsed time 4 s.
func fixedClock(t *testing.T) {
	t.Helper()
	old := contractClock
	t.Cleanup(func() { contractClock = old })
	t0 := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	calls := 0
	contractClock = func() time.Time {
		calls++
		return t0.Add(time.Duration(4*(calls-1)) * time.Second)
	}
}

// inConfigFolder runs the test in a new folder holding one vendor.json.
func inConfigFolder(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	b, err := os.ReadFile(exampleAbs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("vendor.json", b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// versionRE is an envelope's sax_version.
var versionRE = regexp.MustCompile(`"sax_version": "[^"]*"`)

// TestFindContractGolden pins what sax test find and sax test <domain> print, compact, -v and
// --format json, through the real command path (entry: translate, lower, the contract's dispatch)
// with the operation stood in for by one that writes the fixture's files: testdata/contract/
// <name>.txt, .v.txt and .json. go test -run TestFindContractGolden -update rewrites them.
func TestFindContractGolden(t *testing.T) {
	for _, c := range []struct {
		name string
		line []string
	}{
		{"find", []string{"test", "find"}},
		{"find-saved", []string{"test", "find", "--out", "run1"}},
		{"domain", []string{"test", "vellumtide.example"}},
		{"domain-saved", []string{"test", "vellumtide.example", "--out", "brief1"}},
	} {
		for _, m := range []struct {
			suffix string
			pre    []string
			post   []string
		}{{".txt", nil, nil}, {".v.txt", nil, []string{"-v"}}, {".json", []string{"--format", "json"}, nil}} {
			t.Run(c.name+m.suffix, func(t *testing.T) {
				inConfigFolder(t)
				fixedClock(t)
				findStub(t, 0, true, "sax-check: reading Vellumtide's public surfaces (1 request a second per host)…\n")
				var out, errb bytes.Buffer
				args := append(append(append([]string{}, m.pre...), c.line...), m.post...)
				code := entry(context.Background(), args, &out, &errb)
				if code != 0 {
					t.Fatalf("exit %d; stderr %s", code, errb.String())
				}
				if strings.Contains(out.String(), "LEGACY") || strings.Contains(out.String(), os.TempDir()) {
					t.Errorf("stdout has the legacy output or a temporary path:\n%s", out.String())
				}
				if m.suffix == ".json" {
					if errb.Len() != 0 {
						t.Errorf("--format json wrote stderr: %q", errb.String())
					}
					env := oneObject(t, out.String())
					checkFindEnvelope(t, env)
				} else if !strings.Contains(errb.String(), "reading Vellumtide") {
					t.Errorf("text mode's progress isn't on stderr: %q", errb.String())
				}
				// The version is the build's: masked.
				got := versionRE.ReplaceAllString(out.String(), `"sax_version": "(masked)"`)
				compareContractGolden(t, filepath.Join(contractDir, c.name+m.suffix), got)
			})
		}
	}
}

// compareContractGolden compares got with the golden file at path (-update writes it).
func compareContractGolden(t *testing.T, path, got string) {
	t.Helper()
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (go test -run TestFindContractGolden -update writes it)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs (-update rewrites it once the change is intended):\n--- got\n%s\n--- want\n%s", path, got, want)
	}
}

// checkFindEnvelope: one case per real check, never a roll-up; facts always arrays; evidence
// named only when the folder is saved; pricing, OpenAPI and llms.txt carry their observed state.
func checkFindEnvelope(t *testing.T, env clicontract.Envelope) {
	t.Helper()
	if env.Schema != clicontract.SchemaTest || !env.OK || env.Data == nil || len(env.Data.Stages) != 1 {
		t.Fatalf("%+v", env)
	}
	saved := env.Data.Header.Saved != nil
	seen := map[string]bool{}
	for _, c := range env.Data.Cases {
		if strings.Contains(c.Case, "*") || seen[c.Case] || !strings.HasPrefix(c.Case, "find/") {
			t.Errorf("case %q: a roll-up, a repeat or not find's", c.Case)
		}
		seen[c.Case] = true
		if !saved && len(c.Evidence) > 0 {
			t.Errorf("%s names evidence %v with nothing saved", c.Case, c.Evidence)
		}
	}
	states := map[string]bool{}
	for _, f := range env.Data.Stages[0].Facts {
		if len(f.ObservedState) > 0 && string(f.ObservedState) != "null" {
			states[f.ID] = true
		}
		if !saved && len(f.Evidence) > 0 {
			t.Errorf("fact %s names evidence with nothing saved", f.ID)
		}
	}
	for _, id := range []string{"pricing_text", "openapi-findable", "llms_txt"} {
		if !states[id] {
			t.Errorf("fact %s has no observed state", id)
		}
	}
	for _, want := range []string{"find/docs-redirects", "find/no_js_text", "find/mcp-resulttype", "find/mcp-oauth-pkce", "find/stale-pages"} {
		if !seen[want] {
			t.Errorf("no case %s", want)
		}
	}
}

// -v before the command is the same as after it; leading -v before a command with no contract
// view yet is refused, and its own -v is left to it.
func TestContractVerboseFlag(t *testing.T) {
	outputs := map[string]string{}
	for _, line := range [][]string{{"-v", "test", "find"}, {"test", "find", "--verbose"}, {"--verbose=true", "test", "find"}} {
		inConfigFolder(t)
		fixedClock(t)
		findStub(t, 0, true, "")
		var out, errb bytes.Buffer
		if code := entry(context.Background(), line, &out, &errb); code != 0 {
			t.Fatalf("%v: exit %d, %s", line, code, errb.String())
		}
		outputs[strings.Join(line, " ")] = out.String()
	}
	want := string(contractFixture(t, "find.v.txt"))
	for l, got := range outputs {
		if got != want {
			t.Errorf("%s isn't find's -v view:\n%s", l, got)
		}
	}
	inConfigFolder(t)
	ran := findStub(t, 0, true, "")
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"-v", "test", "use", "--list"}, &out, &errb); code != 2 || len(*ran) != 0 || !strings.Contains(errb.String(), "sax test find") {
		t.Errorf("-v test use --list: exit %d, ran %v, stderr %q", code, *ran, errb.String())
	}
}

// A command refused before it wrote anything prints as it always did in text; under --format
// json, stdout is empty and stderr one sax.error.v1. A probe.json from an earlier run in --out's
// folder is no data.
func TestFindContractPreflight(t *testing.T) {
	for _, stale := range []bool{false, true} {
		inConfigFolder(t)
		line := []string{"test", "find"}
		if stale {
			if err := os.MkdirAll("old", 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join("old", "probe.json"), contractFixture(t, "probe.json"), 0o644); err != nil {
				t.Fatal(err)
			}
			past := time.Now().Add(-time.Hour)
			if err := os.Chtimes(filepath.Join("old", "probe.json"), past, past); err != nil {
				t.Fatal(err)
			}
			line = append(line, "--out", "old")
		}
		findStub(t, 2, false, "V-SECRET-REF vendor.json:12 credential.secret isn't a variable's name\n")
		var out, errb bytes.Buffer
		if code := entry(context.Background(), line, &out, &errb); code != 2 || out.String() != "LEGACY STDOUT: the old report\n" ||
			!strings.Contains(errb.String(), "V-SECRET-REF") {
			t.Errorf("text (stale %v): exit %d, stdout %q, stderr %q", stale, code, out.String(), errb.String())
		}
		out.Reset()
		errb.Reset()
		code := entry(context.Background(), append([]string{"--format", "json"}, line...), &out, &errb)
		if code != 2 || out.Len() != 0 {
			t.Fatalf("json (stale %v): exit %d, stdout %q", stale, code, out.String())
		}
		env := oneObject(t, errb.String())
		if env.Schema != clicontract.SchemaError || env.Data != nil || env.Error == nil || env.Error.Code != "V-SECRET-REF" || env.Exit != 2 {
			t.Errorf("json (stale %v): %+v", stale, env)
		}
	}
}

// A run that failed after it wrote its data (the probe couldn't reach the network) has the data
// and its error on the one envelope, exit 1; in text, the results and the error.
func TestFindContractRunFailure(t *testing.T) {
	inConfigFolder(t)
	fixedClock(t)
	findStub(t, 1, true, "sax-check: the probe couldn't reach the network: dial tcp: no route to host\n")
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"--format", "json", "test", "find"}, &out, &errb); code != 1 || errb.Len() != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	env := oneObject(t, out.String())
	if env.OK || env.Data == nil || env.Error == nil || env.Error.Type != clicontract.TypeRun || env.Error.Exit != 1 ||
		!strings.Contains(env.Error.Message, "couldn't reach the network") {
		t.Errorf("%+v", env.Error)
	}
	out.Reset()
	if code := entry(context.Background(), []string{"test", "find"}, &out, &errb); code != 1 || !strings.Contains(out.String(), "couldn't reach the network") ||
		!strings.Contains(out.String(), "exit 1") {
		t.Errorf("text: exit %d:\n%s", code, out.String())
	}
}

// A builder that can't build (the command succeeded but wrote no probe.json) loses nothing: the
// command's own stdout as before, with a warning; under --format json, today's result document.
func TestFindContractBuilderFailure(t *testing.T) {
	inConfigFolder(t)
	findStub(t, 0, false, "")
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"test", "find"}, &out, &errb); code != 0 || out.String() != "LEGACY STDOUT: the old report\n" ||
		!strings.Contains(errb.String(), "warning: sax couldn't build this command's result") {
		t.Errorf("text: exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := entry(context.Background(), []string{"--format", "json", "test", "find"}, &out, &errb); code != 0 {
		t.Fatalf("json: exit %d", code)
	}
	var res result
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || len(res.Output) != 1 || !strings.Contains(strings.Join(res.Warnings, " "), "couldn't build") {
		t.Errorf("json: %v %s", err, out.String())
	}
}

// The old forms never print the contract: sax-check -config F -static-only, the check's own -v
// among its flags, passes its stdout through as it always did.
func TestFindOldFormsUnchanged(t *testing.T) {
	inConfigFolder(t)
	for _, line := range [][]string{{"-config", "vendor.json", "-static-only"}, {"-v", "-config", "vendor.json", "-static-only"},
		{"-config", "vendor.json", "-static-only", "-v"}} {
		ran := findStub(t, 0, false, "")
		var out, errb bytes.Buffer
		if code := entry(context.Background(), line, &out, &errb); code != 0 || out.String() != "LEGACY STDOUT: the old report\n" || len(*ran) != 1 ||
			(*ran)[0].Handler != opCheck || strings.Join((*ran)[0].Args, " ") != strings.Join(line, " ") {
			t.Errorf("%v: exit %d, ran %v, stdout %q, stderr %q", line, code, *ran, out.String(), errb.String())
		}
	}
}

// Under --format json a line the contract prints, refused in its translation, is one sax.error.v1
// on stderr with stdout empty; a leading -v with a value but true or false is refused.
func TestFindContractRefusedLines(t *testing.T) {
	inConfigFolder(t)
	ran := findStub(t, 0, true, "")
	for _, c := range []struct {
		line []string
		code string
	}{{[]string{"--format", "json", "test", "find", "--full"}, "U-FLAG"}, {[]string{"--format", "json", "test", "find", "--out", "a", "-run-dir", "b"}, "U-CONFLICT"},
		{[]string{"--format", "json", "-v=maybe", "test", "find"}, "U-FLAG"}, {[]string{"--format", "json", "test", "find", "extra"}, "U-ARGS"}} {
		var out, errb bytes.Buffer
		if code := entry(context.Background(), c.line, &out, &errb); code != 2 || out.Len() != 0 || len(*ran) != 0 {
			t.Fatalf("%v: exit %d, stdout %q, ran %v", c.line, code, out.String(), *ran)
		}
		if env := oneObject(t, errb.String()); env.Schema != clicontract.SchemaError || env.Error == nil || env.Error.Code != c.code {
			t.Errorf("%v: %+v, want %s", c.line, env, c.code)
		}
	}
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"-v=maybe", "test", "find"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "true or false") {
		t.Errorf("text: exit %d, stderr %q", code, errb.String())
	}
}

// next's commands read back in a shell: a URL with a query is quoted.
func TestShellWord(t *testing.T) {
	for in, want := range map[string]string{"vellumtide.example": "vellumtide.example", "https://x.example/?a=1&b=2": `'https://x.example/?a=1&b=2'`,
		"my runs/a": `'my runs/a'`, "it's": `'it'\''s'`, "": "''"} {
		if got := shellWord(in); got != want {
			t.Errorf("shellWord(%q) = %q, want %q", in, got, want)
		}
	}
}
