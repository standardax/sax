package main

// A release pins its own binaries: the commit tagged vX.Y.Z already holds vX.Y.Z's four lines in
// skills/sax-setup/release-sums, so install-sax-check.sh in a checkout of the tag installs that
// release. prepare makes that commit before the tag; root and check refuse a release that doesn't
// pin itself, or whose code isn't the code the pins were built from; binaries, building at the tag,
// refuses sums other than the pinned ones; published checks the release's assets against them.

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// releaseSums is the setup skill's pins, relative to the module's root.
const releaseSums = "skills/sax-setup/release-sums"

// pinVersion is a version as install-sax-check.sh reads one: no leading zeros, at most 8 digits a part.
const pinVersion = `v(?:0|[1-9][0-9]{0,7})\.(?:0|[1-9][0-9]{0,7})\.(?:0|[1-9][0-9]{0,7})`

var (
	pinVersionRE = regexp.MustCompile(`^` + pinVersion + `$`)
	pinLineRE    = regexp.MustCompile(`^(` + pinVersion + `) ([0-9a-f]{64}) (sax(?:-check)?-[a-z0-9]+-[a-z0-9]+)$`)
	minLineRE    = regexp.MustCompile(`^min (` + pinVersion + `)$`)
	sha256RE     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// setRefRE is a SAX_REF line's key and its value, never reaching past the line.
	setRefRE    = regexp.MustCompile(`(?m)^([ \t]*SAX_REF:)[ \t]*([^\s#]*)`)
	toolchainRE = regexp.MustCompile(`(?m)^toolchain\s+(go\S+)\s*$`)
)

// binaryNames are the names a release publishes the command under: sax, and sax-check, its old
// name, for one release (cmd/sax-check).
var binaryNames = []string{"sax", "sax-check"}

// releaseBinaries are the binaries a release publishes and pins: each name, one per target.
func releaseBinaries() []string {
	var out []string
	for _, n := range binaryNames {
		for _, t := range targets {
			out = append(out, n+"-"+t[0]+"-"+t[1])
		}
	}
	return out
}

// pinFile is release-sums read: each release's sums by binary, and its min ("" without one).
type pinFile struct {
	tags map[string]map[string]string
	min  string
}

// parsePins reads release-sums with install-sax-check.sh's grammar: comments and blank lines,
// at most one "min <vX.Y.Z>", and "<vX.Y.Z> <sha256> <binary>" lines, a binary at most once a
// release. Anything else is an error, as it is for the script (exit 4).
func parsePins(file []byte) (pinFile, error) {
	pf := pinFile{tags: map[string]map[string]string{}}
	sc := bufio.NewScanner(bytes.NewReader(file))
	for sc.Scan() {
		l := sc.Text()
		f := strings.Fields(l)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if m := minLineRE.FindStringSubmatch(strings.Join(f, " ")); m != nil && len(f) == 2 {
			if pf.min != "" {
				return pf, fmt.Errorf("%s has two min lines", releaseSums)
			}
			pf.min = m[1]
			continue
		}
		m := pinLineRE.FindStringSubmatch(strings.Join(f, " "))
		if m == nil || len(f) != 3 {
			return pf, fmt.Errorf("%s has a malformed line: %q", releaseSums, l)
		}
		if pf.tags[m[1]] == nil {
			pf.tags[m[1]] = map[string]string{}
		}
		if _, dup := pf.tags[m[1]][m[3]]; dup {
			return pf, fmt.Errorf("%s pins %s for %s twice", releaseSums, m[3], m[1])
		}
		pf.tags[m[1]][m[3]] = m[2]
	}
	return pf, sc.Err()
}

// releasePins are what install-sax-check.sh in a checkout of v's commit would install: refused
// unless release-sums pins all of v's binaries, v is the highest release it pins (a higher one
// would be installed instead), and v isn't below its min (nothing would be installed).
func releasePins(file []byte, v string) (map[string]string, error) {
	pf, err := parsePins(file)
	if err != nil {
		return nil, err
	}
	pins := pf.tags[v]
	var missing []string
	for _, bin := range releaseBinaries() {
		if pins[bin] == "" {
			missing = append(missing, bin)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%s doesn't pin %s's %s: a release's own commit pins its binaries (go run ./tools/release prepare %s)",
			releaseSums, v, strings.Join(missing, ", "), v)
	}
	for t := range pf.tags {
		if semverLess(v, t) {
			return nil, fmt.Errorf("%s pins %s, above %s: a checkout of %s would install %s", releaseSums, t, v, v, t)
		}
	}
	if pf.min != "" && semverLess(v, pf.min) {
		return nil, fmt.Errorf("%s's min is %s, above %s: a checkout of %s would install nothing", releaseSums, pf.min, v, v)
	}
	return pins, nil
}

// requirePins is releasePins of the release-sums at the module's root.
func requirePins(v string) (map[string]string, error) {
	b, err := os.ReadFile(filepath.FromSlash(releaseSums))
	if err != nil {
		return nil, err
	}
	return releasePins(b, v)
}

// builtSums reads a SHA256SUMS file ("<sha256>  <file>" lines, a "*" before the file marking binary
// mode), by file.
func builtSums(sums []byte) map[string]string {
	out := map[string]string{}
	for _, l := range strings.Split(string(sums), "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			out[strings.TrimPrefix(f[1], "*")] = strings.ToLower(f[0])
		}
	}
	return out
}

// samePins refuses unless sums lists exactly the pinned sum for every release binary.
func samePins(v string, pins map[string]string, sums []byte) error {
	built := builtSums(sums)
	var diff []string
	for _, bin := range releaseBinaries() {
		if built[bin] != pins[bin] {
			diff = append(diff, fmt.Sprintf("%s is %s, pinned %s", bin, orNone(built[bin]), orNone(pins[bin])))
		}
	}
	if len(diff) > 0 {
		return fmt.Errorf("the binaries' sums for %s aren't the ones %s pins: %s", v, releaseSums, strings.Join(diff, "; "))
	}
	return nil
}

func orNone(s string) string {
	if s == "" {
		return "missing"
	}
	return s
}

// appendPins adds v's four lines, from the build's SHA256SUMS, to release-sums' text, and checks
// the result pins v as releasePins requires.
func appendPins(file []byte, v string, sums []byte) ([]byte, error) {
	pf, err := parsePins(file)
	if err != nil {
		return nil, err
	}
	if len(pf.tags[v]) > 0 {
		return nil, fmt.Errorf("%s already pins %s", releaseSums, v)
	}
	built := builtSums(sums)
	out := append([]byte(nil), file...)
	if len(out) > 0 && out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	for _, bin := range releaseBinaries() {
		sum := built[bin]
		if !sha256RE.MatchString(sum) {
			return nil, fmt.Errorf("the build has no sum for %s", bin)
		}
		out = fmt.Appendf(out, "%s %s %s\n", v, sum, bin)
	}
	if _, err := releasePins(out, v); err != nil {
		return nil, err
	}
	return out, nil
}

// setSAXRef pins every SAX_REF in the CI example's text to commit, keeping the rest of each line.
func setSAXRef(example []byte, commit string) ([]byte, error) {
	if !fullCommitRE.MatchString(commit) {
		return nil, fmt.Errorf("%q isn't a full commit", commit)
	}
	if !setRefRE.Match(example) {
		return nil, fmt.Errorf("%s has no SAX_REF", ciExample)
	}
	return setRefRE.ReplaceAll(example, []byte("${1} "+commit)), nil
}

// pinnedRef is the commit every SAX_REF of the CI example pins, which prepare made the same.
func pinnedRef() (string, error) {
	b, err := os.ReadFile(ciExample)
	if err != nil {
		return "", err
	}
	ref := ""
	for _, m := range saxRefRE.FindAllSubmatch(b, -1) {
		r := string(m[1])
		if ref != "" && r != ref {
			return "", fmt.Errorf("%s pins SAX_REF %s and %s: a release's own commit pins one commit (go run ./tools/release prepare)", ciExample, ref, r)
		}
		ref = r
	}
	if ref == "" {
		return "", fmt.Errorf("%s has no SAX_REF", ciExample)
	}
	if !fullCommitRE.MatchString(ref) {
		return "", fmt.Errorf("%s pins SAX_REF %q, not a full commit", ciExample, ref)
	}
	return ref, nil
}

// onlyPinsSince refuses unless HEAD's tree is the tree of the commit SAX_REF pins, but for the
// two files prepare writes (and backends/modal, with modal): then the binaries the pins were
// built from are HEAD's, and nothing merged in between.
func onlyPinsSince(modal bool) error {
	ref, err := pinnedRef()
	if err != nil {
		return err
	}
	out, err := git("diff", "--name-only", "--no-renames", "--relative", ref, "HEAD")
	if err != nil {
		return err
	}
	var bad []string
	for _, n := range strings.Split(out, "\n") {
		if n == "" || n == releaseSums || n == ciExample || (modal && strings.HasPrefix(n, modalDir+"/")) {
			continue
		}
		bad = append(bad, n)
	}
	if len(bad) > 0 {
		return fmt.Errorf("files changed since %s, the commit the pins were built from: %s (run go run ./tools/release prepare on main's commit again)",
			ref[:12], strings.Join(bad, ", "))
	}
	return nil
}

// checkToolchain refuses unless the go command is go.mod's toolchain: a release's sums are the
// toolchain's, and CI (release-images) builds with go.mod's.
func checkToolchain() error {
	mod, err := os.ReadFile("go.mod")
	if err != nil {
		return err
	}
	m := toolchainRE.FindSubmatch(mod)
	if m == nil {
		return errors.New("go.mod has no toolchain line: a release builds with the toolchain it names")
	}
	cmd := exec.Command("go", "env", "GOVERSION")
	cmd.Env = buildEnv(runtime.GOOS, runtime.GOARCH)
	got, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("go env GOVERSION: %w", err)
	}
	if g := strings.TrimSpace(string(got)); g != string(m[1]) {
		return fmt.Errorf("the go command is %s, go.mod's toolchain %s: build a release with %s", g, m[1], m[1])
	}
	return nil
}
