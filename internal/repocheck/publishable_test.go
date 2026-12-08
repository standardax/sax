package repocheck

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The names sax's published files must not hold (the organization it was built in, its internal
// tooling, the vendors it was first measured on) aren't listed here, since listing them would
// publish them. They're in a file kept outside this repository, which the environment variable
// SAX_PRIVATE_NAMES names; without it TestNoPrivateNames checks only home folders and skips.
// Whoever keeps a private copy of sax sets the variable in that copy's CI: sax's own ci.yml
// writes the list from the SAX_PRIVATE_NAMES_LIST secret (TestCIChecksPrivateNames). The file
// holds one name per line, matched ignoring case; blank lines are skipped and # starts a comment;
// "name = path, path" lists the files where the name may appear because the mention is public and
// meant (a real SDK the proxy must work with). A path ending in / covers a folder.

// privateNamesEnv names the file of private names.
const privateNamesEnv = "SAX_PRIVATE_NAMES"

// privateName is one name not to publish and the files allowed to mention it.
type privateName struct {
	name  string
	allow []string
}

// readPrivateNames parses a private-names file.
func readPrivateNames(r io.Reader) ([]privateName, error) {
	var out []privateName
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#") // a comment, a whole line's or after an entry
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		name, allow, _ := strings.Cut(line, "=")
		n := privateName{name: strings.TrimSpace(name)}
		for _, p := range strings.Split(allow, ",") {
			if p = strings.TrimSpace(p); p != "" {
				n.allow = append(n.allow, p)
			}
		}
		if n.name != "" {
			out = append(out, n)
		}
	}
	return out, sc.Err()
}

// homeFolder is a path from someone's machine: never published, whatever the private list says.
// Matched with its case, since "/users/" is a common URL path.
var homeFolder = regexp.MustCompile(regexp.QuoteMeta("/Users/"))

// covers says whether the allowance p (a file, or a folder ending in /) covers file f.
func covers(p, f string) bool {
	return p == f || strings.HasSuffix(p, "/") && strings.HasPrefix(f, p)
}

// privateNameFindings are the files that hold a private name outside its allowed files, or a
// home folder, and the allowances no file needs any more (a stale one would let the name back
// in). files are slash-separated paths relative to the module, read by read; self is skipped.
func privateNameFindings(files []string, names []privateName, read func(string) ([]byte, error), self string) []string {
	var out []string
	res := make([]*regexp.Regexp, len(names))
	for i, n := range names {
		res[i] = regexp.MustCompile(`(?i)` + regexp.QuoteMeta(n.name))
	}
	used := map[[2]int]bool{} // {name, allowance} pairs some file needs
	for _, f := range files {
		if f == self {
			continue
		}
		b, err := read(f)
		if err != nil {
			continue // a tracked file deleted in the working tree
		}
		if homeFolder.Match(b) || homeFolder.MatchString(f) {
			out = append(out, f+" names a home folder (/Users/), which must not be published")
		}
		for i, n := range names {
			if !res[i].Match(b) && !res[i].MatchString(f) {
				continue
			}
			ok := false
			for j, p := range n.allow {
				if covers(p, f) {
					ok, used[[2]int{i, j}] = true, true
				}
			}
			if !ok {
				out = append(out, f+" holds the private name "+maskName(n.name)+", which must not be published (or allow it in the list, with its reason)")
			}
		}
	}
	for i, n := range names {
		for j, p := range n.allow {
			if !used[[2]int{i, j}] {
				out = append(out, "the allowance of "+maskName(n.name)+" in "+p+" is stale: drop it")
			}
		}
	}
	return out
}

// maskName shows enough of a private name to find it in the list without spelling it out in a CI
// log.
func maskName(s string) string {
	r := []rune(s)
	if len(r) <= 2 {
		return strings.Repeat("*", len(r))
	}
	return string(r[:2]) + strings.Repeat("*", len(r)-2)
}

// No tracked file holds a private name (outside the files the list allows) or a home folder. The
// private names come from the file SAX_PRIVATE_NAMES names; without it only home folders are
// checked, and the test skips.
func TestNoPrivateNames(t *testing.T) {
	chdirRoot(t)
	files := trackedFiles(t)
	if len(files) < 100 {
		t.Fatalf("only %d files found", len(files))
	}
	var names []privateName
	if path := os.Getenv(privateNamesEnv); path != "" {
		f, err := os.Open(path)
		if err != nil {
			t.Fatalf("%s: %v", privateNamesEnv, err)
		}
		names, err = readPrivateNames(f)
		f.Close()
		if err != nil {
			t.Fatalf("%s: %v", privateNamesEnv, err)
		}
		if len(names) == 0 {
			t.Fatalf("%s names a file with no names in it", privateNamesEnv)
		}
	}
	for _, f := range privateNameFindings(files, names, os.ReadFile, "internal/repocheck/publishable_test.go") {
		t.Error(f)
	}
	if len(names) == 0 {
		t.Skipf("home folders checked; set %s to a private-names file to check names too", privateNamesEnv)
	}
}

// CI runs TestNoPrivateNames with the list, in the required fast tier: a job of its own, fast-names,
// writes the SAX_PRIVATE_NAMES_LIST secret to a file under $RUNNER_TEMP that only the runner's user
// can read, removed when the step ends, never echoing it, and points SAX_PRIVATE_NAMES at it. Only a
// pull request may lack the secret (a fork's): its step passes with a notice; any other run in this
// repository fails without it. The release workflow's call of ci.yml hands the secret on.
func TestCIChecksPrivateNames(t *testing.T) {
	chdirRoot(t)
	b, err := os.ReadFile(".github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	ci := string(b)
	i := strings.Index(ci, "\n  fast-names:\n")
	if i < 0 {
		t.Fatal("ci.yml has no fast-names job")
	}
	job := ci[i+1:]
	if j := regexp.MustCompile(`\n  [\w-]+:\n`).FindStringIndex(job[1:]); j != nil {
		job = job[:j[0]+1]
	}
	if n := strings.Count(job, "\n      - "); n != 3 || !strings.Contains(job, "\n      - name: no private names\n") {
		t.Errorf("fast-names must be checkout, setup-go and the names step alone (%d steps)", n)
	}
	step := job[strings.Index(job, "\n      - name: no private names\n"):]
	for _, want := range []string{
		"LIST: ${{ secrets.SAX_PRIVATE_NAMES_LIST }}",
		`if [ -z "$LIST" ]; then`,
		`if [ "$REPO" = standardax/sax ] && [ "$EVENT" != pull_request ]; then`,
		`f="$RUNNER_TEMP/private-names.txt"`,
		`trap 'rm -f "$f"' EXIT`,
		`(umask 077 && printf '%s\n' "$LIST" > "$f")`,
		"unset LIST\n",
		`SAX_PRIVATE_NAMES="$f" go test -count=1 -run '^TestNoPrivateNames$' ./internal/repocheck/`,
	} {
		if !strings.Contains(step, want) {
			t.Errorf("the private-names step doesn't have %q", want)
		}
	}
	for _, never := range []string{"cat ", "echo \"$LIST", "echo $LIST", "set -x", "set -v", "printenv", "upload-artifact", "tee ", " env ", "GITHUB_ENV", "GITHUB_OUTPUT", "GITHUB_STEP_SUMMARY", " -v"} {
		if strings.Contains(step, never) {
			t.Errorf("the private-names step has %q, which could show the list", never)
		}
	}
	if strings.Count(ci, "secrets.SAX_PRIVATE_NAMES_LIST") != 1 {
		t.Error("ci.yml reads the private-names secret outside its one step")
	}
	if !regexp.MustCompile(`(?m)^    needs: \[[^\]]*\bfast-names\b[^\]]*\]$`).MatchString(ci) || !strings.Contains(ci, `[ "$NAMES" = success ]`) {
		t.Error("the fast job doesn't need fast-names to pass")
	}
	if !regexp.MustCompile(`(?m)^  workflow_call:\n    secrets:\n      SAX_PRIVATE_NAMES_LIST:\n        required: false$`).MatchString(ci) {
		t.Error("ci.yml's workflow_call doesn't declare SAX_PRIVATE_NAMES_LIST (optional)")
	}
	rel, err := os.ReadFile(".github/workflows/release-images.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rel), "    uses: ./.github/workflows/ci.yml\n    secrets:\n      SAX_PRIVATE_NAMES_LIST: ${{ secrets.SAX_PRIVATE_NAMES_LIST }}\n") ||
		strings.Contains(string(rel), "secrets: inherit") {
		t.Error("the release workflow's call of ci.yml doesn't hand on SAX_PRIVATE_NAMES_LIST alone")
	}
}

// The check itself, on made-up names: a name found outside its allowed files, in any case and in
// a file's name too; a folder allowance; a stale allowance; a home folder but not a /users/ URL.
func TestPrivateNameFindings(t *testing.T) {
	// A # after a name or its allowances starts a comment: a stale allowance's path is printed, and
	// a reason written beside it mustn't be read as part of it.
	list := "# made-up names\n\ninitech # a reason\nglobex corp = docs/a.md, examples/ # its SDK\nhooli = README.md\n"
	names, err := readPrivateNames(strings.NewReader(list))
	if err != nil || len(names) != 3 || names[0].name != "initech" || names[1].name != "globex corp" ||
		!slices.Equal(names[1].allow, []string{"docs/a.md", "examples/"}) {
		t.Fatalf("readPrivateNames = %+v, %v", names, err)
	}
	files := map[string]string{
		"main.go":             "// built at Initech",
		"docs/a.md":           "Globex Corp's SDK",
		"examples/x/b.go":     "GLOBEX CORP",
		"docs/c.md":           "globex corp",
		"initech-notes.txt":   "nothing",
		"docs/home.md":        "see /Users/someone/x",
		"docs/urls.md":        "https://example.com/users/1",
		"README.md":           "no mention",
		"publishable_test.go": "initech",
	}
	var paths []string
	for p := range files {
		paths = append(paths, p)
	}
	read := func(p string) ([]byte, error) { return []byte(files[p]), nil }
	got := strings.Join(privateNameFindings(paths, names, read, "publishable_test.go"), "\n")
	for _, want := range []string{"main.go holds", "docs/c.md holds", "initech-notes.txt holds", "docs/home.md names a home folder", "allowance of ho*** in README.md is stale"} {
		if !strings.Contains(got, want) {
			t.Errorf("findings miss %q:\n%s", want, got)
		}
	}
	for _, not := range []string{"docs/a.md", "examples/x/b.go", "docs/urls.md", "publishable_test.go", "name initech", "name globex"} {
		if strings.Contains(got, not) {
			t.Errorf("findings name %q:\n%s", not, got)
		}
	}
}

// trackedFiles are the module's files git tracks, relative to it; without git (an exported tree),
// every file under it.
func trackedFiles(t *testing.T) []string {
	t.Helper()
	if out, err := exec.Command("git", "ls-files", "-z", ".").Output(); err == nil && len(out) > 0 {
		return strings.Split(strings.TrimRight(string(out), "\x00"), "\x00")
	}
	var files []string
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.IsDir() {
			files = append(files, filepath.ToSlash(p))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// The notes a private review leaves in code are kept out of the published files: review codes
// (an uppercase letter, a number and a finding, as in "Q3b-7"), references to pull requests and
// their reviews ("#123", "review of #123"), numbered plans, decisions and review rounds, and file
// names after review rounds ("x_round2_test.go"). Why a choice was made belongs in the comment
// itself, or in docs/internals/history.md, in words.
var (
	processCode = regexp.MustCompile(`\b[AVWZ][0-9]+[a-z]?-[0-9]+[a-z]?\b`)
	processNote = regexp.MustCompile(`(?i)(?:^|[\s(\[])#[0-9]{3}\b|\breview(?:ed)? (?:of )?(?:PR )?#[0-9]+|\b(?:fix list|decision|sweep|review round|queue item)[ -][0-9]+\b|\bPR [0-9]{3}\b` +
		`|\bclosed gap\s*\([0-9]+[a-z]?\)|\b(?:first|second|third|fourth|fifth|independent) review\b|\breview's (?:probes?|attack)|\b(?:the|a) reviewer's\b|\breviewers proved\b|\ba review found\b` +
		`|(?:^|[^a-z0-9])rev[0-9]{3}[a-z]?(?:[^a-z0-9]|$)`)
	// A finding code in parentheses: "(N12)", "(F.S3)". Case-sensitive, after no identifier, and a
	// plain one has two digits, so "(S3)", "(V1)", "(S256)" and calls such as f(A12) pass.
	findingCode = regexp.MustCompile(`(?:^|[\s\[,;:])\((?:[A-Z]\.[A-Z]{1,2}[0-9]+|[A-Z][0-9]{2})[a-z]?\)`)
	processFile = regexp.MustCompile(`(?:^|[-_])(?:sweep[0-9]+|p[0-9]+|review[0-9]+|rev[0-9]{3}[a-z]?)(?:[-_.]|$)`)
	// A test file named after a review ("review_test.go", "x_review_test.go").
	reviewTestFile = regexp.MustCompile(`(?:^|[-_])review_test\.go$`)
)

// processNoteFindings are the files whose name or text holds a review's note. files are
// slash-separated paths relative to the module, read by read; self is skipped.
func processNoteFindings(files []string, read func(string) ([]byte, error), self string) []string {
	var out []string
	for _, f := range files {
		if processFile.MatchString(path.Base(f)) || reviewTestFile.MatchString(path.Base(f)) {
			out = append(out, f+" is named after a review round: name it after what it holds")
		}
		if f == self {
			continue
		}
		b, err := read(f)
		if err != nil || bytes.IndexByte(b, 0) >= 0 {
			continue // deleted in the working tree, or binary
		}
		for i, line := range strings.Split(string(b), "\n") {
			note := processNote.FindString(line)
			if note == "" {
				note = findingCode.FindString(line)
			}
			for _, loc := range processCode.FindAllStringIndex(line, -1) {
				if loc[0] == 0 || line[loc[0]-1] != '-' { // "BK-A5-24" is a product code
					note = line[loc[0]:loc[1]]
					break
				}
			}
			if note != "" {
				out = append(out, fmt.Sprintf("%s:%d holds a review's note (%s): say what it means in words", f, i+1, strings.TrimSpace(note)))
			}
		}
	}
	return out
}

// No tracked file holds a review code, a pull request reference or a numbered plan, and none is
// named after a review round.
func TestNoProcessNotes(t *testing.T) {
	chdirRoot(t)
	for _, f := range processNoteFindings(trackedFiles(t), os.ReadFile, "internal/repocheck/publishable_test.go") {
		t.Error(f)
	}
}

// The check itself, on made-up text: what it finds, and the look-alikes it leaves alone (a product
// code, a color, an HTML character reference, a line anchor, a version).
func TestProcessNoteFindings(t *testing.T) {
	files := map[string]string{
		"a.go":                     "// guarded (W3b-7)\n",
		"b.go":                     "x := 1 // W12-3\n",
		"c.md":                     "Fixed in #123, after the review of #45.\n",
		"d.go":                     "// as fix list 12 says\n",
		"e.go":                     "// decision 7 and sweep 2\n",
		"f.md":                     "From PR 230's probe.\n",
		"x/round_sweep2_test.go":   "package x\n",
		"x/p8_test.go":             "package x\n",
		"x/review238-matrix.txt":   "data\n",
		"g.go":                     "// the third review's probes\n",
		"h.go":                     "// Closed gap (9z): x\n",
		"i.go":                     "// as the reviewer's file shows\n",
		"j.go":                     "// path /tmp/x-rev404q-y\n",
		"k.go":                     "// guarded (Q.R7) and (K42)\n",
		"l.md":                     "Queue item 12 says.\n",
		"m.go":                     "// the sweep-9 scope\n",
		"x/pricing_review_test.go": "package x\n",
		"ok2.go":                   "// a preview's prefix, an S3 (S3) bucket, f(A12), (V1), revision 3, rev2, a review of the code\n",
		"ok.go":                    "// sku BK-A5-24, color #fff and #000000, &#123;, see a.go#L120, v1.2.3, CVE-2026-1234\n",
		"ok.md":                    "A 1080p video; the p8 key; step 3 of the sweep; an HTTP 302.\n",
		"x/report_test.go":         "package x\n",
		"publishable_test.go":      "// W1-1\n",
	}
	var paths []string
	for p := range files {
		paths = append(paths, p)
	}
	read := func(p string) ([]byte, error) { return []byte(files[p]), nil }
	got := strings.Join(processNoteFindings(paths, read, "publishable_test.go"), "\n")
	for _, want := range []string{"a.go:1", "b.go:1", "c.md:1", "d.go:1", "e.go:1", "f.md:1", "round_sweep2_test.go is named", "p8_test.go is named", "review238-matrix.txt is named",
		"g.go:1", "h.go:1", "i.go:1", "j.go:1", "k.go:1", "l.md:1", "m.go:1", "pricing_review_test.go is named"} {
		if !strings.Contains(got, want) {
			t.Errorf("findings miss %q:\n%s", want, got)
		}
	}
	for _, not := range []string{"ok.go", "ok.md", "ok2.go", "report_test.go", "publishable_test.go"} {
		if strings.Contains(got, not) {
			t.Errorf("findings name %q:\n%s", not, got)
		}
	}
}

// IDs from real runs (session, conversation and message IDs a harness printed) aren't published:
// every UUID in a tracked file or its name is made up, its last group starting with seven zeros
// ("0199a213-81c0-7000-8000-000000000001"), or is one of the well-known examples below.
var (
	uuidRE     = regexp.MustCompile(`(?i)(?:^|[^0-9a-f])([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-([0-9a-f]{12}))(?:[^0-9a-f]|$)`)
	knownUUIDs = map[string]bool{
		"550e8400-e29b-41d4-a716-446655440000": true, // RFC 4122's and Wikipedia's examples
		"123e4567-e89b-12d3-a456-426614174000": true,
		"0f8fad5b-d9cb-469f-a165-70867728950e": true,
		"deadbeef-0123-4567-89ab-cdef01234567": true,
	}
)

// realIDFindings are the files whose name or text holds a UUID that isn't made up.
func realIDFindings(files []string, read func(string) ([]byte, error), self string) []string {
	var out []string
	check := func(where, s string) {
		for _, m := range uuidRE.FindAllStringSubmatch(s, -1) {
			if u := strings.ToLower(m[1]); !knownUUIDs[u] && !strings.HasPrefix(strings.ToLower(m[2]), "0000000") {
				out = append(out, where+" holds the UUID "+u[:8]+"…, which looks real: use a made-up one (its last group starting 0000000)")
			}
		}
	}
	for _, f := range files {
		check(f+" (its name)", f)
		if f == self {
			continue
		}
		b, err := read(f)
		if err != nil || bytes.IndexByte(b, 0) >= 0 {
			continue
		}
		check(f, string(b))
	}
	return out
}

// No tracked file holds an ID that looks like it came from a real run.
func TestNoRealIDs(t *testing.T) {
	chdirRoot(t)
	for _, f := range realIDFindings(trackedFiles(t), os.ReadFile, "internal/repocheck/publishable_test.go") {
		t.Error(f)
	}
}

// The check itself: a random-looking UUID is found in a file's text, after an underscore, and in
// its name; made-up and well-known ones aren't.
func TestRealIDFindings(t *testing.T) {
	files := map[string]string{
		"a.jsonl": `{"session_id":"e35c7d20-2a82-43e8-a0a7-7a8c939c93ee"}`,
		"b.jsonl": `ctco_01a24206-bad4-7dc1-9279-74bf70bd693a`,
		"x/rollout-01a242cf-534a-7c00-a1b2-9f3c2d1e0a4b.jsonl": "{}",
		"ok.go": `"0199a213-81c0-7000-8000-000000000001", "0199a213-0000-0000-0000-000000000000", "550e8400-e29b-41d4-a716-446655440000"`,
	}
	var paths []string
	for p := range files {
		paths = append(paths, p)
	}
	read := func(p string) ([]byte, error) { return []byte(files[p]), nil }
	got := strings.Join(realIDFindings(paths, read, "publishable_test.go"), "\n")
	for _, want := range []string{"a.jsonl holds", "b.jsonl holds", "(its name) holds"} {
		if !strings.Contains(got, want) {
			t.Errorf("findings miss %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "ok.go") {
		t.Errorf("findings name ok.go:\n%s", got)
	}
}
