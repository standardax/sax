// Package saxmod writes the Go module a released sax builds its own commands from (sax-check's
// proxy build, and the release check that proves it): a go.mod requiring sax at a version, and
// the two go.sum lines a build with -mod=readonly needs for it. sax has no dependencies, so those
// lines are the whole go.sum.
package saxmod

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Module is sax's module path.
const Module = "github.com/standardax/sax"

// download is what `go mod download -json` prints for one module.
type download struct {
	Path, Version, Error string
	GoMod, Sum, GoModSum string
}

// Released writes dir's go.mod, requiring sax at version, and its go.sum lines, read from `go mod
// download -json` (the module cache's copy when `go install` put it there, so offline; else
// fetched by the go command). wantSum is the binary's own sum for the module's zip
// (debug.BuildInfo's Main.Sum), "" when unknown: when given, the downloaded zip must match it, and
// the checksum database isn't asked for this module (the binary's sum is the stronger check, and a
// warm cache then builds with GOPROXY=off). The go.mod's go line is the downloaded go.mod's.
// Any go.sum already in dir is replaced. env, when non-nil, is the go command's environment in
// place of os.Environ() (tests).
func Released(ctx context.Context, dir, version, wantSum string, env []string) error {
	if env == nil {
		env = os.Environ()
	}
	tmp, err := os.MkdirTemp("", "saxmod-")
	if err != nil {
		return err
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
		return fmt.Errorf("reading go mod download's answer for sax %s: %w", version, err)
	}
	switch {
	case d.Error != "":
		return fmt.Errorf("sax %s isn't in the module cache and couldn't be fetched: %s", version, d.Error)
	case runErr != nil:
		return fmt.Errorf("sax %s isn't in the module cache and couldn't be fetched: %v: %s", version, runErr, strings.TrimSpace(stderr.String()))
	case d.Sum == "" || d.GoModSum == "":
		return fmt.Errorf("go mod download gave no checksums for sax %s", version)
	case wantSum != "" && d.Sum != wantSum:
		return fmt.Errorf("sax %s in the module cache (%s) isn't the one this binary was built from (%s)", version, d.Sum, wantSum)
	}
	goLine := "1.27"
	if b, err := os.ReadFile(d.GoMod); err == nil {
		goLine = cmp.Or(goDirective(b), goLine)
	}
	mod := fmt.Sprintf("module sax-check-build\n\ngo %s\n\nrequire %s %s\n", goLine, Module, version)
	sum := fmt.Sprintf("%s %s %s\n%s %s/go.mod %s\n", Module, version, d.Sum, Module, version, d.GoModSum)
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "go.sum"), []byte(sum), 0o600)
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
