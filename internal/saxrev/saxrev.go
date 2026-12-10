// Package saxrev is the revision of sax a binary was built from, for reports' headers and the
// sax_rev field of record.json, classification.json and sax-check's report.json. It reads the
// binary's build info and imports nothing of sax's.
package saxrev

import (
	"context"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

// module is sax's module path (saxmod.Module; a test keeps them equal).
const module = "github.com/standardax/sax"

// Devel is what the build info says of a sax built from a local copy (`go test`, `go run`, a
// dependency under a replace directive): no revision. Rev resolves it further.
const Devel = "devel"

// Unknown is Rev's answer when no revision could be found at all.
const Unknown = "unknown"

// Stamp, when set at link time (-ldflags "-X github.com/standardax/sax/internal/saxrev.Stamp=<rev>"),
// is the revision, whatever the build info says.
var Stamp string

var (
	once sync.Once
	rev  string
)

// Rev is this binary's sax revision: Stamp when set; else the build info's (FromBuildInfo); and
// when that has none (a local copy), the commit of the git checkout this package's source was
// compiled from, cut to 8 characters, "+dirty" with uncommitted changes to tracked files. Unknown
// when none of these works. Worked out once per process.
func Rev() string {
	once.Do(func() { rev = resolve() })
	return rev
}

func resolve() string {
	if Stamp != "" {
		return Stamp
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		if r := FromBuildInfo(bi); r != "" && r != Devel {
			return r
		}
	}
	if _, file, _, ok := runtime.Caller(0); ok && filepath.IsAbs(file) {
		if r := gitRev(filepath.Dir(file)); r != "" {
			return r
		}
	}
	return Unknown
}

// gitRev is the commit of the checkout holding dir, cut to 8 characters, with "+dirty" when
// tracked files changed; "" when dir isn't in a checkout or git isn't there.
func gitRev(dir string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "HEAD").Output()
	r := strings.TrimSpace(string(out))
	if err != nil || len(r) < 8 {
		return ""
	}
	r = short(r)
	if st, err := exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain", "--untracked-files=no").Output(); err == nil && len(strings.TrimSpace(string(st))) > 0 {
		r += "+dirty"
	}
	return r
}

// Label is a revision as a report's header shows it: "sax 1a2b3c4d", "sax (unknown revision)"
// for Unknown or Devel, and "" for no revision at all (runs from before sax recorded one).
func Label(rev string) string {
	switch rev {
	case "":
		return ""
	case Unknown, Devel:
		return "sax (unknown revision)"
	}
	return "sax " + rev
}

// FromBuildInfo is the sax revision bi describes. When sax is the main module: its VCS revision
// cut to 8 characters, with "+dirty" when the tree was modified; else its version. When sax is a
// dependency: a tag as it is (v0.4.1), a pseudo-version's commit hash cut to 8, or Devel under a
// replace. "" when sax isn't in bi at all.
func FromBuildInfo(bi *debug.BuildInfo) string {
	if bi.Main.Path == module {
		var rev, dirty string
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = s.Value
			case "vcs.modified":
				if s.Value == "true" {
					dirty = "+dirty"
				}
			}
		}
		if rev != "" {
			return short(rev) + dirty
		}
		return version(bi.Main.Version)
	}
	for _, d := range bi.Deps {
		if d.Path != module {
			continue
		}
		if d.Replace != nil {
			if d.Replace.Version == "" {
				return Devel // a local directory
			}
			return version(d.Replace.Version)
		}
		return version(d.Version)
	}
	return ""
}

// pseudo matches a Go pseudo-version's tail: a 14-digit timestamp and a 12-character commit
// hash (vX.0.0-yyyymmddhhmmss-abcdef123456, vX.Y.Z-pre.0.yyyymmddhhmmss-…, vX.Y.(Z+1)-0.…),
// with an optional +incompatible.
var pseudo = regexp.MustCompile(`[-.]\d{14}-([0-9a-f]{12})(\+incompatible)?$`)

func version(v string) string {
	switch v {
	case "", "(devel)":
		return Devel
	}
	if m := pseudo.FindStringSubmatch(v); m != nil {
		return short(m[1])
	}
	return strings.TrimSuffix(v, "+incompatible")
}

func short(rev string) string {
	if len(rev) > 8 {
		return rev[:8]
	}
	return rev
}
