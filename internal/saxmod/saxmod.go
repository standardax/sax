// Package saxmod writes the Go module sax builds its own commands from (sax-check's proxy build,
// the release check that proves it, and the blind probe's vendor suite): a go.mod requiring sax at
// a version (Released), or replacing it with a checkout (Checkout), and the go.sum lines a build
// with -mod=readonly needs: sax's dependencies' as sax's own go.sum gives them, and for a released
// sax, its own two.
package saxmod

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Module is sax's module path.
const Module = "github.com/standardax/sax"

// download is what `go mod download -json` prints for one module.
type download struct {
	Path, Version, Error, Dir string
	GoMod, Sum, GoModSum      string
}

// Released writes dir's go.mod, requiring sax at version, and its go.sum lines, read from `go mod
// download -json` (the module cache's copy when `go install` put it there, so offline; else
// fetched by the go command). wantSum is the binary's own sum for the module's zip
// (debug.BuildInfo's Main.Sum), "" when unknown: when given, the downloaded zip must match it, and
// the checksum database isn't asked for this module (the binary's sum is the stronger check, and a
// warm cache then builds with GOPROXY=off). The go.mod's go line is the downloaded go.mod's.
// sax's dependencies are required too (as indirect), and their go.sum lines are sax's own go.sum's,
// read from the downloaded module, which the zip's sum (wantSum, or the checksum database's)
// covers. Any go.sum already in dir is replaced. env, when non-nil, is the go command's environment in
// place of os.Environ() (tests).
func Released(ctx context.Context, dir, version, wantSum string, env []string) error {
	mod, sum, err := ReleasedFiles(ctx, version, wantSum, env)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), mod, 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "go.sum"), sum, 0o600)
}

// ReleasedFiles is Released's go.mod and go.sum, for a caller that writes them itself (through an
// os.Root on its folder).
func ReleasedFiles(ctx context.Context, version, wantSum string, env []string) (mod, sum []byte, err error) {
	if env == nil {
		env = os.Environ()
	}
	tmp, err := os.MkdirTemp("", "saxmod-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(tmp)
	cmd := exec.CommandContext(ctx, "go", "mod", "download", "-json", Module+"@"+version)
	cmd.Dir = tmp // no go.mod here: the download is of the module alone
	e := append(append([]string(nil), env...), "GOFLAGS=", "GOWORK=off", "GO111MODULE=on")
	if wantSum != "" {
		e = append(e, "GONOSUMDB="+joinList(lookup(env, "GONOSUMDB"), Module))
	}
	cmd.Env = e
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, runErr := cmd.Output()
	var d download
	if err := json.Unmarshal(out, &d); err != nil && runErr == nil {
		return nil, nil, fmt.Errorf("reading go mod download's answer for sax %s: %w", version, err)
	}
	switch {
	case d.Error != "":
		return nil, nil, fmt.Errorf("sax %s isn't in the module cache and couldn't be fetched: %s", version, d.Error)
	case runErr != nil:
		return nil, nil, fmt.Errorf("sax %s isn't in the module cache and couldn't be fetched: %v: %s", version, runErr, strings.TrimSpace(stderr.String()))
	case d.Sum == "" || d.GoModSum == "":
		return nil, nil, fmt.Errorf("go mod download gave no checksums for sax %s", version)
	case wantSum != "" && d.Sum != wantSum:
		return nil, nil, fmt.Errorf("sax %s in the module cache (%s) isn't the one this binary was built from (%s)", version, d.Sum, wantSum)
	}
	goLine := "1.27"
	if b, err := os.ReadFile(d.GoMod); err == nil {
		goLine = cmp.Or(goDirective(b), goLine)
	}
	var deps []string
	if b, err := os.ReadFile(d.GoMod); err == nil {
		deps = Requires(b)
	}
	depSum := ""
	if len(deps) > 0 {
		b, err := os.ReadFile(filepath.Join(d.Dir, "go.sum"))
		if err != nil {
			return nil, nil, fmt.Errorf("reading sax %s's go.sum for its dependencies: %w", version, err)
		}
		depSum = string(b)
	}
	mod = fmt.Appendf(nil, "module sax-check-build\n\ngo %s\n\nrequire %s %s\n%s", goLine, Module, version, IndirectRequires(deps))
	sum = fmt.Appendf(nil, "%s %s %s\n%s %s/go.mod %s\n%s", Module, version, d.Sum, Module, version, d.GoModSum, depSum)
	return mod, sum, nil
}

// Checkout is the go.mod and go.sum of a module named module that builds sax's commands from the
// checkout in saxDir: it requires sax v0.0.0, replaced with the checkout (its absolute path,
// quoted: a folder name may hold a space), and the checkout's requirements as indirect, with the
// checkout's go.sum for their lines (a replaced module needs none of its own). sum is nil when the
// checkout has no go.sum. The go line is the checkout's.
func Checkout(module, saxDir string) (mod, sum []byte, err error) {
	abs, err := filepath.Abs(saxDir)
	if err != nil {
		return nil, nil, err
	}
	ck, err := os.ReadFile(filepath.Join(abs, "go.mod"))
	if err != nil {
		return nil, nil, err
	}
	mod = fmt.Appendf(nil, "module %s\n\ngo %s\n\nrequire %s v0.0.0\n%s\nreplace %s => %s\n", module,
		cmp.Or(goDirective(ck), "1.27"), Module, IndirectRequires(Requires(ck)), Module, strconv.Quote(abs))
	sum, err = os.ReadFile(filepath.Join(abs, "go.sum"))
	if errors.Is(err, os.ErrNotExist) {
		return mod, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	return mod, sum, nil
}

// Requires are a go.mod's requirements, "<path> <version>" each, from require lines and blocks.
func Requires(mod []byte) []string {
	var out []string
	block := false
	sc := bufio.NewScanner(bytes.NewReader(mod))
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "//")
		f := strings.Fields(line)
		switch {
		case block && len(f) == 1 && f[0] == ")":
			block = false
		case block && len(f) == 2:
			out = append(out, f[0]+" "+f[1])
		case len(f) == 2 && f[0] == "require" && f[1] == "(":
			block = true
		case len(f) == 3 && f[0] == "require":
			out = append(out, f[1]+" "+f[2])
		}
	}
	return out
}

// IndirectRequires is a go.mod require block holding reqs (Requires' form) as indirect, "" for none.
func IndirectRequires(reqs []string) string {
	if len(reqs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nrequire (\n")
	for _, r := range reqs {
		b.WriteString("\t" + r + " // indirect\n")
	}
	b.WriteString(")\n")
	return b.String()
}

// goDirective is a go.mod's go line's version, or "".
func goDirective(mod []byte) string {
	sc := bufio.NewScanner(bytes.NewReader(mod))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && f[0] == "go" {
			return f[1]
		}
	}
	return ""
}

func lookup(env []string, k string) string {
	v := ""
	for _, kv := range env {
		if name, val, ok := strings.Cut(kv, "="); ok && name == k {
			v = val // the last one wins, as exec does
		}
	}
	return v
}

func joinList(list, item string) string {
	if list == "" {
		return item
	}
	return list + "," + item
}
