package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var (
	sumA = strings.Repeat("a", 64)
	sumB = strings.Repeat("b", 64)
)

// fourPins are v's release-sums lines (eight: sax and sax-check for each target), each binary pinned to sum.
func fourPins(v, sum string) string {
	var b strings.Builder
	for _, bin := range releaseBinaries() {
		b.WriteString(v + " " + sum + " " + bin + "\n")
	}
	return b.String()
}

// fourSums is a build's SHA256SUMS, each binary with sum.
func fourSums(sum string) string {
	var b strings.Builder
	for _, bin := range releaseBinaries() {
		b.WriteString(sum + "  " + bin + "\n")
	}
	return b.String()
}

// parsePins reads install-sax-check.sh's grammar and refuses what it refuses: a malformed line
// (leading zeros, a short sum, an extra field), a binary pinned twice, two min lines.
func TestParsePins(t *testing.T) {
	file := "# comment\n\n  # indented\nmin v1.0.0\n" + fourPins("v1.2.2", sumB) + fourPins("v1.2.3", sumA)
	pf, err := parsePins([]byte(file))
	if err != nil || pf.min != "v1.0.0" || len(pf.tags["v1.2.3"]) != 8 || pf.tags["v1.2.2"]["sax-check-linux-arm64"] != sumB {
		t.Fatalf("%+v, %v", pf, err)
	}
	for name, c := range map[string]struct{ file, want string }{
		"bad sum":       {file + "v1.2.3 zz sax-check-linux-amd64\n", "malformed line"},
		"leading zero":  {"v1.02.3 " + sumA + " sax-check-linux-amd64\n", "malformed line"},
		"nine digits":   {"v123456789.0.0 " + sumA + " sax-check-linux-amd64\n", "malformed line"},
		"extra field":   {"v1.2.3 " + sumA + " sax-check-linux-amd64 x\n", "malformed line"},
		"pinned twice":  {file + "v1.2.2 " + sumA + " sax-check-linux-amd64\n", "pins sax-check-linux-amd64 for v1.2.2 twice"},
		"two mins":      {"min v1.0.0\nmin v1.1.0\n", "two min lines"},
		"malformed min": {"min 1.0.0\n", "malformed line"},
	} {
		if _, err := parsePins([]byte(c.file)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// releasePins is what a checkout of v's commit would install: all eight of v's binaries, v the
// highest pinned release (numerically), and v at or above min.
func TestReleasePins(t *testing.T) {
	file := "min v1.0.0\n" + fourPins("v1.2.2", sumB) + fourPins("v1.2.3", sumA)
	if pins, err := releasePins([]byte(file), "v1.2.3"); err != nil || pins["sax-check-darwin-arm64"] != sumA {
		t.Errorf("v1.2.3: %v, %v", pins, err)
	}
	seven := strings.Join(strings.Split(fourPins("v1.2.4", sumA), "\n")[:7], "\n") + "\n"
	for name, c := range map[string]struct{ file, v, want string }{
		"unpinned":        {file, "v1.2.4", "doesn't pin v1.2.4's sax-darwin-amd64, sax-darwin-arm64"},
		"seven of eight":  {file + seven, "v1.2.4", "doesn't pin v1.2.4's sax-check-linux-arm64:"},
		"an unknown name": {file + strings.ReplaceAll(fourPins("v1.2.4", sumA), " sax-check-", " sax-old-"), "v1.2.4", "malformed line"},
		"not highest":     {file, "v1.2.2", "pins v1.2.3, above v1.2.2"},
		"below min":       {"min v1.3.0\n" + fourPins("v1.2.3", sumA), "v1.2.3", "min is v1.3.0, above v1.2.3"},
		"numeric order":   {fourPins("v1.10.0", sumA) + fourPins("v1.9.0", sumA), "v1.9.0", "pins v1.10.0, above v1.9.0"},
		"malformed file":  {file + "junk\n", "v1.2.3", "malformed line"},
	} {
		if _, err := releasePins([]byte(c.file), c.v); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// requirePins reads the module's own release-sums.
func TestRequirePins(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(releaseSums), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(releaseSums, []byte(fourPins("v1.2.3", sumA)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := requirePins("v1.2.3"); err != nil {
		t.Errorf("pinned: %v", err)
	}
	if _, err := requirePins("v1.2.4"); err == nil || !strings.Contains(err.Error(), "go run ./tools/release prepare v1.2.4") {
		t.Errorf("unpinned: %v", err)
	}
}

// samePins: a build's (or a published) SHA256SUMS must list the pinned sum for every binary.
func TestSamePins(t *testing.T) {
	pins := map[string]string{}
	for _, bin := range releaseBinaries() {
		pins[bin] = sumA
	}
	if err := samePins("v1.2.3", pins, []byte(fourSums(sumA))); err != nil {
		t.Errorf("same sums: %v", err)
	}
	if err := samePins("v1.2.3", pins, []byte(strings.ReplaceAll(fourSums(sumA), "  sax", " *sax"))); err != nil {
		t.Errorf("binary-mode markers: %v", err)
	}
	other := strings.Replace(fourSums(sumA), sumA+"  sax-check-darwin-arm64", sumB+"  sax-check-darwin-arm64", 1)
	if err := samePins("v1.2.3", pins, []byte(other)); err == nil || !strings.Contains(err.Error(), "sax-check-darwin-arm64 is "+sumB) {
		t.Errorf("one sum differs: %v", err)
	}
	missing := strings.Replace(fourSums(sumA), sumA+"  sax-check-linux-amd64\n", "", 1)
	if err := samePins("v1.2.3", pins, []byte(missing)); err == nil || !strings.Contains(err.Error(), "sax-check-linux-amd64 is missing") {
		t.Errorf("a binary missing: %v", err)
	}
}

// appendPins adds v's lines in a fixed order after what's there, and refuses a release already
// pinned, a build missing a binary, or a result a checkout of v wouldn't install from.
func TestAppendPins(t *testing.T) {
	old := "min v1.0.0\n" + fourPins("v1.2.2", sumB)
	got, err := appendPins([]byte(strings.TrimSuffix(old, "\n")), "v1.2.3", []byte(fourSums(sumA)))
	if err != nil {
		t.Fatal(err)
	}
	if want := old + fourPins("v1.2.3", sumA); string(got) != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if _, err := appendPins(got, "v1.2.3", []byte(fourSums(sumA))); err == nil || !strings.Contains(err.Error(), "already pins v1.2.3") {
		t.Errorf("pinned again: %v", err)
	}
	missing := strings.Replace(fourSums(sumA), sumA+"  sax-check-linux-arm64\n", "", 1)
	if _, err := appendPins([]byte(old), "v1.2.3", []byte(missing)); err == nil || !strings.Contains(err.Error(), "no sum for sax-check-linux-arm64") {
		t.Errorf("a build missing a binary: %v", err)
	}
	if _, err := appendPins([]byte(old), "v1.2.1", []byte(fourSums(sumA))); err == nil || !strings.Contains(err.Error(), "above v1.2.1") {
		t.Errorf("below a pinned release: %v", err)
	}
}

// setSAXRef pins every SAX_REF, a job's override too, keeps each line's comment, and never takes
// the next line for an empty value.
func TestSetSAXRef(t *testing.T) {
	commit := strings.Repeat("c", 40)
	in := "env:\n  SAX_REF: " + strings.Repeat("0", 40) + " # the sax commit\njobs:\n  full:\n    env:\n      SAX_REF: main\n"
	got, err := setSAXRef([]byte(in), commit)
	if err != nil {
		t.Fatal(err)
	}
	want := "env:\n  SAX_REF: " + commit + " # the sax commit\njobs:\n  full:\n    env:\n      SAX_REF: " + commit + "\n"
	if string(got) != want {
		t.Errorf("got\n%s", got)
	}
	if got, err := setSAXRef([]byte("env:\n  SAX_REF:\n  NEXT: x\n"), commit); err != nil || string(got) != "env:\n  SAX_REF: "+commit+"\n  NEXT: x\n" {
		t.Errorf("an empty SAX_REF: %q, %v", got, err)
	}
	if _, err := setSAXRef([]byte("env:\n  X: y\n"), commit); err == nil || !strings.Contains(err.Error(), "no SAX_REF") {
		t.Errorf("no SAX_REF: %v", err)
	}
	if _, err := setSAXRef([]byte(in), "main"); err == nil {
		t.Error("a branch accepted as the pin")
	}
}

// releaseRepo is a temporary repository at the module's root with release-sums and the CI example,
// and origin/main at its first commit; git runs git there.
func releaseRepo(t *testing.T, pins string) (git func(args ...string) string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Chdir(t.TempDir())
	git = func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	for _, d := range []string{filepath.Dir(releaseSums), filepath.Dir(ciExample)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, releaseSums, pins)
	writeFile(t, ciExample, "env:\n  SAX_REF: "+strings.Repeat("0", 40)+"\n")
	writeFile(t, "a.go", "package a\n")
	git("add", "-A")
	git("commit", "-q", "-m", "one")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	return git
}

func writeFile(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// prepare refuses before building anything: a bad version, a dirty tree, an existing tag, a
// release already pinned, a commit that isn't main's head.
func TestPrepareRefuses(t *testing.T) {
	git := releaseRepo(t, fourPins("v1.2.3", sumA))
	for args, want := range map[string]string{
		"":            "usage",
		"v1.2.3 dist": "usage",
		"1.2.3":       "isn't a release version",
		"v1.02.3":     "isn't a release version",
		"v1.2.3":      "already pins v1.2.3",
	} {
		if err := prepare(strings.Fields(args)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", args, err, want)
		}
	}
	git("tag", "v1.2.4")
	if err := prepare([]string{"v1.2.4"}); err == nil || !strings.Contains(err.Error(), "tag v1.2.4 exists") {
		t.Errorf("an existing tag: %v", err)
	}
	if err := prepare([]string{"v1.2.0"}); err == nil || !strings.Contains(err.Error(), "isn't above the latest release v1.2.4") {
		t.Errorf("a version below the latest: %v", err)
	}
	writeFile(t, "b.go", "package a\n")
	if err := prepare([]string{"v1.2.5"}); err == nil || !strings.Contains(err.Error(), "working tree has changes") {
		t.Errorf("a dirty tree: %v", err)
	}
	git("add", "-A")
	git("commit", "-q", "-m", "two")
	if err := prepare([]string{"v1.2.5"}); err == nil || !strings.Contains(err.Error(), "HEAD isn't origin/main") {
		t.Errorf("a commit ahead of main: %v", err)
	}
}

// root and check refuse a release whose tree changed since the commit SAX_REF pins, but for the
// pins (and backends/modal, for check), and an example pinning two commits.
func TestOnlyPinsSince(t *testing.T) {
	git := releaseRepo(t, fourPins("v1.2.2", sumB))
	m := git("rev-parse", "HEAD")
	writeFile(t, ciExample, "env:\n  SAX_REF: "+m+"\n")
	writeFile(t, releaseSums, fourPins("v1.2.2", sumB)+fourPins("v1.2.3", sumA))
	git("commit", "-q", "-am", "pins")
	if err := onlyPinsSince(false); err != nil {
		t.Errorf("only the pins changed: %v", err)
	}
	if err := os.MkdirAll(modalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(modalDir, "go.mod"), "module m\n")
	git("add", "-A")
	git("commit", "-q", "-m", "modal")
	if err := onlyPinsSince(true); err != nil {
		t.Errorf("the pins and backends/modal changed, for check: %v", err)
	}
	if err := onlyPinsSince(false); err == nil || !strings.Contains(err.Error(), "backends/modal/go.mod") {
		t.Errorf("backends/modal changed, for root: %v", err)
	}
	writeFile(t, "a.go", "package a\n\nfunc A() {}\n")
	git("commit", "-q", "-am", "code")
	if err := onlyPinsSince(true); err == nil || !strings.Contains(err.Error(), "files changed since "+m[:12]+", the commit the pins were built from: a.go") {
		t.Errorf("code changed: %v", err)
	}
	writeFile(t, ciExample, "env:\n  SAX_REF: "+m+"\njobs:\n  x:\n    env:\n      SAX_REF: "+strings.Repeat("1", 40)+"\n")
	if err := onlyPinsSince(true); err == nil || !strings.Contains(err.Error(), "pins SAX_REF "+m+" and ") {
		t.Errorf("two commits pinned: %v", err)
	}
}

// published downloads SHA256SUMS and each binary, and refuses a sum other than the pinned one, a
// binary listed twice or not at all, or an asset that isn't there.
func TestPublished(t *testing.T) {
	bins := map[string]string{}
	pins := ""
	for _, bin := range releaseBinaries() {
		bins[bin] = "binary " + bin
		pins += "v1.2.3 " + sha(([]byte)(bins[bin])) + " " + bin + "\n"
	}
	sums := ""
	for _, bin := range releaseBinaries() {
		sums += sha([]byte(bins[bin])) + "  " + bin + "\n"
	}
	serve := map[string]string{"SHA256SUMS": sums}
	for k, v := range bins {
		serve[k] = v
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/v1.2.3/")
		body, ok := serve[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(body))
	}))
	defer srv.Close()
	old := releaseURL
	releaseURL = srv.URL + "/"
	defer func() { releaseURL = old }()
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(releaseSums), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, releaseSums, pins)
	if err := published([]string{"v1.2.3"}); err != nil {
		t.Fatalf("matching release: %v", err)
	}
	if err := published([]string{"v1.2.4"}); err == nil || !strings.Contains(err.Error(), "doesn't pin v1.2.4") {
		t.Errorf("unpinned: %v", err)
	}
	serve["sax-check-linux-arm64"] = "replaced"
	if err := published([]string{"v1.2.3"}); err == nil || !strings.Contains(err.Error(), "published sax-check-linux-arm64 of v1.2.3 is") {
		t.Errorf("a replaced binary: %v", err)
	}
	serve["sax-check-linux-arm64"] = bins["sax-check-linux-arm64"]
	serve["SHA256SUMS"] = sums + sha([]byte(bins["sax-check-linux-arm64"])) + "  sax-check-linux-arm64\n"
	if err := published([]string{"v1.2.3"}); err == nil || !strings.Contains(err.Error(), "lists sax-check-linux-arm64 2 times") {
		t.Errorf("listed twice: %v", err)
	}
	serve["SHA256SUMS"] = strings.Replace(sums, sha([]byte(bins["sax-check-darwin-amd64"])), sumB, 1)
	if err := published([]string{"v1.2.3"}); err == nil || !strings.Contains(err.Error(), "published SHA256SUMS") {
		t.Errorf("another sum listed: %v", err)
	}
	delete(serve, "SHA256SUMS")
	if err := published([]string{"v1.2.3"}); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("no SHA256SUMS: %v", err)
	}
}
