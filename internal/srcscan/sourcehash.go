// Source hashes of a case and of the code that builds the suite's cases, for sax.lock.

package srcscan

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// SourceHash hashes a case's literal and every package-level declaration it reaches (functions,
// variables, constants, types), by file name relative to the suite and text, so moving code
// around a file doesn't change it but editing what the case uses does.
func (p *Pkg) SourceHash(c *Case) string { return p.hashReach([]ast.Node{c.lit}) }

// SuiteSourceHash hashes the code that builds the suite's cases, for a case with no literal of
// its own (one built from config in a loop): each declaration holding a sax.NewSuite or sax.Cases
// call, each case literal without a constant ID and its Drive, Check and Grade (literals and
// assignments), and every package-level declaration they reach. Coarse: an edit to any of it
// changes every such case's hash. "" when there's none of it.
func (p *Pkg) SuiteSourceHash() string {
	var roots []ast.Node
	for _, call := range p.calls {
		if d := p.enclosingDecl(call); d != nil {
			roots = append(roots, d)
		} else {
			roots = append(roots, call)
		}
	}
	for _, c := range p.cases {
		if c.id != "" && c.lit != nil {
			continue
		}
		for _, e := range []ast.Expr{c.lit, c.drive, c.check, c.grade} {
			if e != nil && !isNilExpr(e) {
				roots = append(roots, e)
			}
		}
	}
	if len(roots) == 0 {
		return ""
	}
	return p.hashReach(roots)
}

// isNilExpr guards against a typed nil in an interface: an *ast.CompositeLit that's nil.
func isNilExpr(e ast.Expr) bool {
	cl, ok := e.(*ast.CompositeLit)
	return ok && cl == nil
}

// enclosingDecl is the package-level declaration holding n, or nil.
func (p *Pkg) enclosingDecl(n ast.Node) ast.Node {
	for _, f := range p.files {
		if n.Pos() < f.Pos() || n.Pos() >= f.End() {
			continue
		}
		for _, d := range f.Decls {
			if n.Pos() >= d.Pos() && n.End() <= d.End() {
				return d
			}
		}
	}
	return nil
}

// hashReach hashes the roots and every package-level declaration they reach, each piece of
// source once, in file and offset order.
func (p *Pkg) hashReach(roots []ast.Node) string {
	type piece struct {
		file     string
		off, end int
		text     []byte
	}
	var pieces []piece
	seen := map[string]bool{}
	for _, root := range roots {
		for _, it := range p.walk(root, p.followAll, nil) {
			n := it.node
			start, end := p.fset.Position(n.Pos()), p.fset.Position(n.End())
			b := p.src[start.Filename]
			if start.Offset < 0 || end.Offset > len(b) || start.Offset > end.Offset {
				continue
			}
			rel, _ := filepath.Rel(p.dir, start.Filename)
			pc := piece{filepath.ToSlash(rel), start.Offset, end.Offset, b[start.Offset:end.Offset]}
			key := fmt.Sprintf("%s:%d:%d", pc.file, pc.off, pc.end)
			if !seen[key] {
				seen[key] = true
				pieces = append(pieces, pc)
			}
		}
	}
	sort.Slice(pieces, func(i, j int) bool {
		if pieces[i].file != pieces[j].file {
			return pieces[i].file < pieces[j].file
		}
		if pieces[i].off != pieces[j].off {
			return pieces[i].off < pieces[j].off
		}
		return pieces[i].end < pieces[j].end
	})
	h := sha256.New()
	for _, pc := range pieces {
		fmt.Fprintf(h, "%s\n%d\n", pc.file, len(pc.text))
		h.Write(pc.text)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// saxModule is sax's own module path. When a suite lives in it (the examples), sax's packages
// are the tool, not the suite's code, so their changes don't stale an acceptance.
const saxModule = "github.com/standardax/sax"

// depsHash hashes what the suite's package builds from beyond its own declarations: the files its
// //go:embed patterns name, and every package of the suite's module it imports, directly or
// through another such package, or of a module go.mod replaces with a local directory (each whole:
// its Go and native source files on every platform and under every build constraint, without
// tests, and its embedded files). The suite's own Go files that this build leaves out (another
// platform's, a build tag's) are hashed whole too, since SourceHash reads only the ones it builds.
// "" when there's none. Other modules are versioned by go.mod and aren't hashed.
func depsHash(suiteDir string) (string, error) {
	suiteDir, err := filepath.Abs(suiteDir)
	if err != nil {
		return "", err
	}
	root, module, err := moduleOf(suiteDir)
	if err != nil || root == "" {
		return "", err
	}
	mods := []localModule{{module, root}}
	reps, err := localReplaces(root)
	if err != nil {
		return "", err
	}
	mods = append(mods, reps...)
	h := sha256.New()
	found := false
	seen := map[string]bool{}
	queue := []string{suiteDir}
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		if seen[dir] {
			continue
		}
		seen[dir] = true
		suite := len(seen) == 1
		bp, err := build.ImportDir(dir, build.ImportComment)
		var noGo *build.NoGoError
		if err != nil && !errors.As(err, &noGo) {
			return "", fmt.Errorf("reading package %s: %w", dir, err)
		}
		// Every platform's Go files, whichever this build reads: what's hashed, imported and
		// embedded must not depend on the platform the hash is made on.
		all, err := goFiles(dir)
		if err != nil {
			return "", err
		}
		imports, err := importsOf(dir, all)
		if err != nil {
			return "", err
		}
		var files []string
		if suite {
			// The suite's own Go files are hashed declaration by declaration (SourceHash), or
			// whole when some are constrained (FilesHash); those only some platforms build are
			// hashed whole here too, on every platform.
			if files, err = constrainedFiles(dir); err != nil {
				return "", err
			}
		} else {
			files = append(files, all...)
			for _, fs := range [][]string{bp.CFiles, bp.CXXFiles, bp.MFiles, bp.HFiles,
				bp.FFiles, bp.SFiles, bp.SwigFiles, bp.SwigCXXFiles, bp.SysoFiles, bp.IgnoredOtherFiles} {
				files = append(files, fs...)
			}
		}
		patterns, err := embedPatterns(dir, all)
		if err != nil {
			return "", err
		}
		for _, pat := range patterns {
			matches, err := filepath.Glob(filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(pat, "all:"))))
			if err != nil {
				return "", err
			}
			for _, m := range matches {
				rel, _ := filepath.Rel(dir, m)
				files = append(files, rel)
			}
		}
		sort.Slice(files, func(i, j int) bool { return filepath.ToSlash(files[i]) < filepath.ToSlash(files[j]) })
		files = slices.Compact(files)
		for _, f := range files {
			rel, err := filepath.Rel(suiteDir, filepath.Join(dir, f))
			if err != nil {
				return "", err
			}
			if err := HashDir(h, suiteDir, rel); err != nil {
				return "", err
			}
			found = true
		}
		for _, imp := range imports {
			if d, ok := importDir(mods, imp); ok {
				queue = append(queue, d)
			}
		}
	}
	if !found {
		return "", nil
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// localModule is a module whose source is on disk: the suite's own, or a local replace's.
type localModule struct{ path, dir string }

// importDir is the directory of imp when it's a package of one of mods (the first match wins:
// the suite's module, then go.mod's local replaces). sax's own packages are the tool, not the
// suite's code, so only its examples count; a directory holding a module of its own isn't one of
// mods' packages.
func importDir(mods []localModule, imp string) (string, bool) {
	for _, m := range mods {
		if imp != m.path && !strings.HasPrefix(imp, m.path+"/") {
			continue
		}
		if m.path == saxModule && !strings.HasPrefix(imp, saxModule+"/examples/") {
			return "", false
		}
		d := filepath.Join(m.dir, filepath.FromSlash(strings.TrimPrefix(strings.TrimPrefix(imp, m.path), "/")))
		if r, _, err := moduleOf(d); err != nil || r != m.dir {
			return "", false // a nested module: versioned on its own
		}
		return d, true
	}
	return "", false
}

// importsOf is the imports of dir's files (Go files this build leaves out, whose imports
// build.ImportDir doesn't list).
func importsOf(dir string, files []string) ([]string, error) {
	var out []string
	fset := token.NewFileSet()
	for _, f := range files {
		af, err := parser.ParseFile(fset, filepath.Join(dir, f), nil, parser.ImportsOnly)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", filepath.Join(dir, f), err)
		}
		for _, is := range af.Imports {
			if p, err := strconv.Unquote(is.Path.Value); err == nil {
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// goModLines are go.mod's lines without comments, block directives ("replace (") flattened so each
// line starts with its verb.
func goModLines(b []byte) [][]string {
	var out [][]string
	block := ""
	for _, line := range strings.Split(string(b), "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		f := strings.Fields(line)
		switch {
		case len(f) == 0:
			continue
		case block != "" && f[0] == ")":
			block = ""
			continue
		case block != "":
			f = append([]string{block}, f...)
		case len(f) == 2 && f[1] == "(":
			block = f[0]
			continue
		}
		out = append(out, f)
	}
	return out
}

// moduleOf is the root and path of the module dir is in ("" root when there's no go.mod above it;
// an error when the go.mod names no module).
func moduleOf(dir string) (root, module string, err error) {
	d, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	for {
		b, err := os.ReadFile(filepath.Join(d, "go.mod"))
		if err == nil {
			for _, f := range goModLines(b) {
				if len(f) == 2 && f[0] == "module" {
					return d, strings.Trim(f[1], `"`+"`"), nil
				}
			}
			return "", "", fmt.Errorf("%s names no module", filepath.Join(d, "go.mod"))
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", "", nil
		}
		d = parent
	}
}

// localReplaces are the modules root's go.mod replaces with a local directory ("=> ../lib").
func localReplaces(root string) ([]localModule, error) {
	b, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, err
	}
	var out []localModule
	for _, f := range goModLines(b) {
		if f[0] != "replace" {
			continue
		}
		i := slices.Index(f, "=>")
		if i < 2 || i+1 >= len(f) {
			continue
		}
		target := strings.Trim(f[i+1], `"`+"`")
		if !strings.HasPrefix(target, "./") && !strings.HasPrefix(target, "../") && !filepath.IsAbs(target) {
			continue // a module version, not a directory
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(root, target)
		}
		out = append(out, localModule{strings.Trim(f[1], `"`+"`"), filepath.Clean(target)})
	}
	return out, nil
}

// HashDir writes every regular file under suiteDir/dir (its path relative to the suite, and its
// content) to h, in path order, and every symbolic link below it (its path and target, not
// followed). A root that is itself a link is followed, so a linked fixture's edits count. .git
// directories are skipped.
func HashDir(h io.Writer, suiteDir, dir string) error {
	root := dir
	if !filepath.IsAbs(dir) { // an absolute World.Repo, Grading or skill Dir is used as is, as the run does
		root = filepath.Join(suiteDir, dir)
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("hashing %s: %w", dir, err)
	}
	type entry struct{ name, path, link string }
	var files []entry
	err = filepath.WalkDir(real, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		in, _ := filepath.Rel(real, p)
		name := in // an absolute directory's names: relative to it, wherever the suite is
		if !filepath.IsAbs(dir) {
			name, _ = filepath.Rel(suiteDir, filepath.Join(root, in))
		}
		switch {
		case d.Type().IsRegular():
			files = append(files, entry{name: name, path: p})
		case d.Type()&fs.ModeSymlink != 0 && p != real:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			files = append(files, entry{name: name, link: target})
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("hashing %s: %w", dir, err)
	}
	// By slash form, so the order is the same on every platform.
	sort.Slice(files, func(i, j int) bool { return filepath.ToSlash(files[i].name) < filepath.ToSlash(files[j].name) })
	for _, f := range files {
		if f.path == "" {
			fmt.Fprintf(h, "link\n%s\n%s\n", filepath.ToSlash(f.name), filepath.ToSlash(f.link))
			continue
		}
		b, err := os.ReadFile(f.path)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "file\n%s\n%d\n", filepath.ToSlash(f.name), len(b))
		h.Write(b)
	}
	return nil
}
