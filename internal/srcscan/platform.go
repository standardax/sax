package srcscan

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// A suite's case hash must read the same on every platform (an acceptance made on a Mac is read
// on Linux CI). The Go files a build leaves out depend on the platform, so a suite package with
// any file that only some platforms build (a constrained file) is hashed coarsely: every Go file
// of the package whole, on every platform alike (FilesHash), in place of the declarations a case
// reaches (SourceHash), which this platform's build decides.

// knownOS and knownArch are the GOOS and GOARCH values a file name's suffix can name (go/build's
// lists).
var (
	knownOS = []string{"aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos", "ios", "js", "linux",
		"nacl", "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows", "zos"}
	knownArch = []string{"386", "amd64", "amd64p32", "arm", "armbe", "arm64", "arm64be", "loong64", "mips", "mipsle",
		"mips64", "mips64le", "mips64p32", "mips64p32le", "ppc", "ppc64", "ppc64le", "riscv", "riscv64", "s390",
		"s390x", "sparc", "sparc64", "wasm"}
)

// goFiles are dir's Go files a build may read (not tests, not ones go ignores by name), sorted.
func goFiles(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		n := e.Name()
		if !e.Type().IsRegular() || !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") ||
			strings.HasPrefix(n, "_") || strings.HasPrefix(n, ".") {
			continue
		}
		out = append(out, n)
	}
	sort.Strings(out)
	return out, nil
}

// constrainedFile reports whether some platforms or build tags leave the Go file out: a GOOS or
// GOARCH suffix in its name, a //go:build or // +build line, or cgo (import "C").
func constrainedFile(dir, name string) (bool, error) {
	parts := strings.Split(strings.TrimSuffix(name, ".go"), "_")
	if n := len(parts); n > 1 {
		last := parts[n-1]
		if slices.Contains(knownOS, last) || slices.Contains(knownArch, last) {
			return true, nil
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return false, err
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "package ") {
			break
		}
		if constraint.IsGoBuild(line) || constraint.IsPlusBuild(line) {
			return true, nil
		}
	}
	af, err := parser.ParseFile(token.NewFileSet(), name, b, parser.ImportsOnly)
	if err != nil {
		return false, fmt.Errorf("reading %s: %w", filepath.Join(dir, name), err)
	}
	for _, is := range af.Imports {
		if p, _ := strconv.Unquote(is.Path.Value); p == "C" {
			return true, nil
		}
	}
	return false, nil
}

// constrainedFiles are dir's Go files some platform or build tag leaves out.
func constrainedFiles(dir string) ([]string, error) {
	all, err := goFiles(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range all {
		c, err := constrainedFile(dir, f)
		if err != nil {
			return nil, err
		}
		if c {
			out = append(out, f)
		}
	}
	return out, nil
}

// embedPatterns are the //go:embed patterns of dir's files, every file's, whichever this build
// reads.
func embedPatterns(dir string, files []string) ([]string, error) {
	var out []string
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			rest, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "//go:embed")
			if !ok || rest == "" || (rest[0] != ' ' && rest[0] != '\t') {
				continue
			}
			for _, p := range strings.Fields(rest) {
				if u, err := strconv.Unquote(p); err == nil {
					p = u
				}
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// Constrained reports whether the suite's package has a Go file some platform or build tag leaves
// out: its case hashes are then FilesHash's, the same on every platform.
func (p *Pkg) Constrained() bool {
	p.platOnce.Do(p.readPlatform)
	return p.constrained
}

// FilesHash hashes every Go file of the suite's package whole (not tests), by name, whichever this
// platform builds: "" when it can't be read (CaseHash's error then comes from DepsHash).
func (p *Pkg) FilesHash() string {
	p.platOnce.Do(p.readPlatform)
	return p.filesHash
}

func (p *Pkg) readPlatform() {
	c, err := constrainedFiles(p.dir)
	p.constrained = err != nil || len(c) > 0 // unreadable: the coarse hash, which never under-covers
	files, err := goFiles(p.dir)
	if err != nil {
		return
	}
	h := sha256.New()
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(p.dir, f))
		if err != nil {
			return
		}
		fmt.Fprintf(h, "file\n%s\n%d\n", f, len(b))
		h.Write(b)
	}
	p.filesHash = hex.EncodeToString(h.Sum(nil))
}

// ModuleVersions are the module versions the suite builds with, from its module's go.mod: each
// require ("path version", indirect ones too: they can change how a check judges) and each
// replace by another module version ("path => target version"; a replace by a local directory is
// the suite's own code, hashed with it). Sorted; nil in sax's own module (its examples) or
// outside any module.
func ModuleVersions(suiteDir string) ([]string, error) {
	root, module, err := moduleOf(suiteDir)
	if err != nil || root == "" || module == saxModule {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, err
	}
	unq := func(s string) string { return strings.Trim(s, `"`+"`") }
	var out []string
	for _, f := range goModLines(b) {
		switch {
		case f[0] == "require" && len(f) >= 3:
			out = append(out, unq(f[1])+" "+f[2])
		case f[0] == "replace":
			i := slices.Index(f, "=>")
			if i < 2 || i+2 >= len(f) {
				continue // a local directory (no version after the target)
			}
			out = append(out, strings.Join(append(append([]string{}, f[1:i]...), "=>", unq(f[i+1]), f[i+2]), " "))
		}
	}
	sort.Strings(out)
	return out, nil
}
