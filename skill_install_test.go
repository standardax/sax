package sax

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// installFixture is a sax checkout and a fake curl on PATH that serves files from a folder by the
// URL's last path element, for v9.9.9 only, or fails (as curl -f does on a 404) when there's none.
type installFixture struct {
	sax, serve, path string
}

func newInstallFixture(t *testing.T, releaseSums string) installFixture {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("sax runs on macOS and Linux only")
	}
	for _, tool := range []string{"sh", "awk"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s isn't installed", tool)
		}
	}
	_, e1 := exec.LookPath("sha256sum")
	_, e2 := exec.LookPath("shasum")
	if e1 != nil && e2 != nil {
		t.Skip("neither sha256sum nor shasum is installed")
	}
	root := t.TempDir()
	f := installFixture{sax: filepath.Join(root, "sax"), serve: filepath.Join(root, "serve")}
	bin := filepath.Join(root, "bin")
	for _, d := range []string{filepath.Join(f.sax, "skills", "sax-setup"), f.serve, bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeInstallFile(t, filepath.Join(f.sax, "go.mod"), "module github.com/standardax/sax\n\ngo 1.27\n")
	script, err := os.ReadFile("skills/sax-setup/install-sax-check.sh")
	if err != nil {
		t.Fatal(err)
	}
	writeInstallFile(t, f.script(), string(script))
	if releaseSums != "" {
		writeInstallFile(t, filepath.Join(f.sax, "skills", "sax-setup", "release-sums"), releaseSums)
	}
	// The fake curl: curl <flags> -o <out> <url>.
	curl := "#!/bin/sh\nout=; url=\n" +
		"while [ $# -gt 0 ]; do case $1 in -o) out=$2; shift ;; *) url=$1 ;; esac; shift; done\n" +
		"case \"$url\" in https://github.com/standardax/sax/releases/download/v9.9.9/*) ;; *) exit 22 ;; esac\n" +
		"src=\"" + f.serve + "/${url##*/}\"\n[ -f \"$src\" ] || exit 22\ncp \"$src\" \"$out\"\n"
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	f.path = bin + string(os.PathListSeparator) + os.Getenv("PATH")
	return f
}

// script is the checkout's own copy of install-sax-check.sh, which the script requires.
func (f installFixture) script() string {
	return filepath.Join(f.sax, "skills", "sax-setup", "install-sax-check.sh")
}

func writeInstallFile(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// installAsset is the release's sax-check binary for this machine, as the script names it.
func installAsset() string {
	return "sax-check-" + runtime.GOOS + "-" + runtime.GOARCH
}

// installSaxAsset is the release's sax binary for this machine.
func installSaxAsset() string {
	return "sax-" + runtime.GOOS + "-" + runtime.GOARCH
}

// run runs the checkout's script on the checkout (or on args) from the checkout's parent, with an
// exported CDPATH that must not change which folder an argument names.
func (f installFixture) run(t *testing.T, shell string, args ...string) (int, string) {
	t.Helper()
	return f.runScript(t, shell, f.script(), args...)
}

func (f installFixture) runScript(t *testing.T, shell, script string, args ...string) (int, string) {
	t.Helper()
	if args == nil {
		args = []string{f.sax}
	}
	cmd := exec.Command(shell, append([]string{script}, args...)...)
	cmd.Dir = filepath.Dir(f.sax)
	cmd.Env = append(os.Environ(), "PATH="+f.path, "CDPATH="+filepath.Join(f.sax, "skills"))
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, string(out)
	case errors.As(err, &ee):
		return ee.ExitCode(), string(out)
	}
	t.Fatalf("install-sax-check.sh: %v\n%s", err, out)
	return 0, ""
}

func (f installFixture) installed() bool {
	fi, err := os.Lstat(filepath.Join(f.sax, ".bin", "sax-check"))
	return err == nil && fi.Mode().IsRegular()
}

func (f installFixture) installedSax() bool {
	fi, err := os.Lstat(filepath.Join(f.sax, ".bin", "sax"))
	return err == nil && fi.Mode().IsRegular()
}

// installSpec is one case of TestInstallSaxCheck.
type installSpec struct {
	name   string
	pinned string // release-sums; "" has none
	sums   string // the release's SHA256SUMS; "" serves none
	serve  bool   // serve the binaries (sax-check, and sax unless noSax)
	code   int
	noSax  bool // don't serve the sax binary
}

// TestInstallSaxCheck: the setup skill's install-sax-check.sh installs the highest release that
// the checkout's release-sums pins sax-check for on this platform, with that release's sax beside
// it, and only when each binary matches its pinned sum and the release's SHA256SUMS lists it once,
// on a two-field line with its exact name, with the same sum (exit 4, neither installed,
// otherwise). A release that pins no sax, or nothing to get, exits 3, neither installed. The
// script is POSIX sh: it runs under each of sh, dash and bash installed.
func TestInstallSaxCheck(t *testing.T) {
	binary := "#!/bin/sh\necho sax-check from the release\n"
	sum := sha256.Sum256([]byte(binary))
	good := hex.EncodeToString(sum[:])
	saxSum := sha256.Sum256([]byte(installSaxBinary))
	saxGood := hex.EncodeToString(saxSum[:])
	bad := strings.Repeat("0", 64)
	asset, saxAsset := installAsset(), installSaxAsset()
	saxPin := "v9.9.9 " + saxGood + " " + saxAsset + "\n"
	saxListed := saxGood + "  " + saxAsset + "\n"
	pin := "# a comment\n\n  # an indented one\nv9.9.9 " + good + " " + asset + "\n" + saxPin
	listed := good + "  " + asset + "\n" + saxListed
	cases := []installSpec{
		{name: "matching sums", pinned: pin, sums: listed, serve: true},
		{name: "binary-mode marker", pinned: pin, sums: good + " *" + asset + "\n" + saxGood + " *" + saxAsset + "\n", serve: true},
		{name: "highest pinned release wins", pinned: "v9.1.0 " + bad + " " + asset + "\n" + pin + "v9.10.0 " + bad + " sax-check-plan9-amd64\n", sums: listed, serve: true},
		{name: "numeric, not lexical, order", pinned: pin + "v9.10.0 " + good + " " + asset + "\nv9.10.0 " + saxGood + " " + saxAsset + "\n", sums: listed, serve: true, code: 3}, // v9.10.0 isn't served
		{name: "at the minimum", pinned: "min v9.9.9\n" + pin, sums: listed, serve: true},
		{name: "below the minimum", pinned: "min v9.10.0\n" + pin, sums: listed, serve: true, code: 3},
		{name: "two minimums", pinned: "min v9.10.0\nmin v9.0.0\n" + pin, sums: listed, serve: true, code: 4},
		{name: "binary doesn't match", pinned: "v9.9.9 " + bad + " " + asset + "\n" + saxPin, sums: bad + "  " + asset + "\n" + saxListed, serve: true, code: 4},
		{name: "SHA256SUMS disagrees with the pin", pinned: pin, sums: bad + "  " + asset + "\n" + saxListed, serve: true, code: 4},
		{name: "pinned twice", pinned: pin + pin, sums: listed, serve: true, code: 4},
		{name: "not listed", pinned: pin, sums: good + "  sax-check-plan9-amd64\n" + saxListed, serve: true, code: 4},
		{name: "listed in a folder", pinned: pin, sums: good + "  x/" + asset + "\n" + saxListed, serve: true, code: 4},
		{name: "a longer name", pinned: pin, sums: good + "  " + asset + ".sig\n" + saxListed, serve: true, code: 4},
		{name: "three fields", pinned: pin, sums: good + "  " + asset + " extra\n" + saxListed, serve: true, code: 4},
		{name: "listed twice", pinned: pin, sums: listed + listed, serve: true, code: 4},
		{name: "no binary to download", pinned: pin, sums: listed, code: 3},
		{name: "no SHA256SUMS", pinned: pin, serve: true, code: 3},
		{name: "nothing pinned for this platform", pinned: "v9.9.9 " + good + " sax-check-plan9-amd64\n", sums: listed, serve: true, code: 3},
		{name: "a short sum", pinned: pin + "v9.9.8 " + good[:63] + " " + asset + "\n", sums: listed, serve: true, code: 4},
		{name: "a malformed tag", pinned: pin + "v9.9 " + good + " " + asset + "\n", sums: listed, serve: true, code: 4},
		{name: "a leading zero", pinned: pin + "v9.9.09 " + good + " " + asset + "\n", sums: listed, serve: true, code: 4},
		{name: "no release-sums", sums: listed, serve: true, code: 3},
		// sax, beside sax-check: the release sax-check's lines choose must pin it, list it and serve it.
		{name: "a release before sax", pinned: "v9.9.9 " + good + " " + asset + "\n", sums: listed, serve: true, code: 3},
		{name: "sax pinned for another release only", pinned: "v9.9.9 " + good + " " + asset + "\nv9.9.8 " + saxGood + " " + saxAsset + "\n", sums: listed, serve: true, code: 3},
		{name: "sax doesn't match", pinned: "v9.9.9 " + good + " " + asset + "\nv9.9.9 " + bad + " " + saxAsset + "\n", sums: good + "  " + asset + "\n" + bad + "  " + saxAsset + "\n", serve: true, code: 4},
		{name: "SHA256SUMS disagrees on sax", pinned: pin, sums: good + "  " + asset + "\n" + bad + "  " + saxAsset + "\n", serve: true, code: 4},
		{name: "sax not listed", pinned: pin, sums: good + "  " + asset + "\n", serve: true, code: 4},
		{name: "sax not served", pinned: pin, sums: listed, serve: true, noSax: true, code: 3},
	}
	for _, sh := range []string{"sh", "dash", "bash"} {
		if _, err := exec.LookPath(sh); err != nil {
			continue
		}
		for _, c := range cases {
			t.Run(sh+"/"+c.name, func(t *testing.T) { t.Parallel(); installCase(t, sh, c, binary) })
		}
	}
}

// installSaxBinary is the fake release's sax binary.
const installSaxBinary = "#!/bin/sh\necho sax from the release\n"

func installCase(t *testing.T, shell string, c installSpec, binary string) {
	f := newInstallFixture(t, c.pinned)
	if c.sums != "" {
		writeInstallFile(t, filepath.Join(f.serve, "SHA256SUMS"), c.sums)
	}
	if c.serve {
		writeInstallFile(t, filepath.Join(f.serve, installAsset()), binary)
		if !c.noSax {
			writeInstallFile(t, filepath.Join(f.serve, installSaxAsset()), installSaxBinary)
		}
	}
	code, out := f.run(t, shell)
	if code != c.code {
		t.Fatalf("exit %d, want %d\n%s", code, c.code, out)
	}
	if f.installed() != (c.code == 0) || f.installedSax() != (c.code == 0) {
		t.Fatalf("installed sax-check %v, sax %v after exit %d\n%s", f.installed(), f.installedSax(), code, out)
	}
	for _, stage := range []string{".sax-check.*", ".sax.*"} {
		if left, _ := filepath.Glob(filepath.Join(f.sax, ".bin", stage)); len(left) > 0 {
			t.Fatalf("a staged download was left behind: %v\n%s", left, out)
		}
	}
	if c.code != 0 {
		return
	}
	for name, want := range map[string]string{"sax-check": "sax-check from the release\n", "sax": "sax from the release\n"} {
		got, err := exec.Command(filepath.Join(f.sax, ".bin", name)).Output()
		if err != nil || string(got) != want {
			t.Fatalf("the installed %s ran %q, %v", name, got, err)
		}
	}
	if !strings.Contains(out, "installed sax-check v9.9.9") || !strings.Contains(out, "installed sax v9.9.9") {
		t.Errorf("output doesn't name the release:\n%s", out)
	}
}

// TestInstallSaxCheckRefuses: anything but one sax checkout (another repository, a folder that
// isn't one, an empty or a second argument) is a usage error, and so is a folder or a link where
// the binary goes; nothing is installed.
func TestInstallSaxCheckRefuses(t *testing.T) {
	binary := "#!/bin/sh\necho ok\n"
	sum := hex.EncodeToString(func() []byte { s := sha256.Sum256([]byte(binary)); return s[:] }())
	f := newInstallFixture(t, "v9.9.9 "+sum+" "+installAsset()+"\nv9.9.9 "+sum+" "+installSaxAsset()+"\n")
	writeInstallFile(t, filepath.Join(f.serve, "SHA256SUMS"), sum+"  "+installAsset()+"\n"+sum+"  "+installSaxAsset()+"\n")
	writeInstallFile(t, filepath.Join(f.serve, installAsset()), binary)
	writeInstallFile(t, filepath.Join(f.serve, installSaxAsset()), binary)
	other := t.TempDir() // a repository that isn't sax
	writeInstallFile(t, filepath.Join(other, "go.mod"), "module example.com/vendor\n")
	for _, args := range [][]string{{}, {""}, {t.TempDir()}, {other}, {filepath.Join(other, "missing")}, {f.sax, f.sax}} {
		if code, out := f.run(t, "sh", args...); code != 2 {
			t.Errorf("args %q: exit %d, want 2\n%s", args, code, out)
		}
	}
	// A relative name that exists only under CDPATH ($sax/skills) names nothing here.
	if code, out := f.run(t, "sh", "sax-setup"); code != 2 {
		t.Errorf("a name only CDPATH finds: exit %d, want 2\n%s", code, out)
	}
	// Another copy of the script, outside the checkout it names.
	elsewhere := filepath.Join(t.TempDir(), "install-sax-check.sh")
	writeInstallFile(t, elsewhere, string(must(os.ReadFile(f.script()))))
	if code, out := f.runScript(t, "sh", elsewhere); code != 2 {
		t.Errorf("a script outside the checkout: exit %d, want 2\n%s", code, out)
	}
	if f.installed() || f.installedSax() {
		t.Fatal("installed after a refusal")
	}
	// A folder where sax goes refuses the install too, sax-check included.
	saxDst := filepath.Join(f.sax, ".bin", "sax")
	if err := os.MkdirAll(saxDst, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, out := f.run(t, "sh"); code != 2 || f.installed() {
		t.Errorf("a folder at .bin/sax: exit %d, want 2, installed %v\n%s", code, f.installed(), out)
	}
	if err := os.Remove(saxDst); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, saxDst); err != nil {
		t.Fatal(err)
	}
	if code, out := f.run(t, "sh"); code != 2 || f.installed() {
		t.Errorf("a link at .bin/sax: exit %d, want 2, installed %v\n%s", code, f.installed(), out)
	}
	if err := os.Remove(saxDst); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(f.sax, ".bin", "sax-check")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, out := f.run(t, "sh"); code != 2 {
		t.Errorf("a folder at .bin/sax-check: exit %d, want 2\n%s", code, out)
	}
	if err := os.Remove(dst); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, dst); err != nil {
		t.Fatal(err)
	}
	if code, out := f.run(t, "sh"); code != 2 {
		t.Errorf("a link at .bin/sax-check: exit %d, want 2\n%s", code, out)
	}
	bin := filepath.Join(f.sax, ".bin")
	if err := os.RemoveAll(bin); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, bin); err != nil {
		t.Fatal(err)
	}
	if code, out := f.run(t, "sh"); code != 2 {
		t.Errorf("a link at .bin: exit %d, want 2\n%s", code, out)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// TestReleaseSums: every line of the setup skill's release-sums but comments, blanks and its
// "min <vX.Y.Z>" is "<vX.Y.Z> <sha256> <name>-<os>-<arch>" (name sax or sax-check), once per tag and
// binary, and every tag pins all four of each name it pins: four binaries (sax-check alone, a
// release before sax) or eight.
func TestReleaseSums(t *testing.T) {
	file, err := os.Open("skills/sax-setup/release-sums")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	part := `(?:0|[1-9][0-9]{0,7})`
	line := regexp.MustCompile(`^(v` + part + `\.` + part + `\.` + part + `) [0-9a-f]{64} ((sax|sax-check)-(?:darwin|linux)-(?:amd64|arm64))$`)
	minLine := regexp.MustCompile(`^min v` + part + `\.` + part + `\.` + part + `$`)
	seen, perTag, mins := map[string]bool{}, map[string]map[string]int{}, 0
	sc := bufio.NewScanner(file)
	for sc.Scan() {
		l := sc.Text()
		if minLine.MatchString(l) {
			mins++
			continue
		}
		if f := strings.Fields(l); len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		m := line.FindStringSubmatch(l)
		if m == nil {
			t.Errorf("release-sums: malformed line %q", l)
			continue
		}
		key := m[1] + " " + m[2]
		if seen[key] {
			t.Errorf("release-sums: %s pinned twice", key)
		}
		seen[key] = true
		if perTag[m[1]] == nil {
			perTag[m[1]] = map[string]int{}
		}
		perTag[m[1]][m[3]]++
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if mins > 1 {
		t.Errorf("release-sums has %d min lines, want at most one", mins)
	}
	if len(perTag) == 0 {
		t.Fatal("release-sums pins no release")
	}
	for tag, names := range perTag {
		for name, n := range names {
			if n != 4 {
				t.Errorf("release-sums: %s pins %d %s binaries, want 4", tag, n, name)
			}
		}
		if names["sax-check"] == 0 {
			t.Errorf("release-sums: %s pins no sax-check binaries, which install-sax-check.sh installs", tag)
		}
	}
}
