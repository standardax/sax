// Package saxrev is the revision of sax a binary was built from, for reports' headers and the
// sax_rev field of record.json, classification.json, sax-check's report.json and the probe's report
// (probe.json, each peers.json entry). It reads the binary's build info and imports nothing of sax's.
package saxrev

import (
	"cmp"
	"context"
	"fmt"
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

// Commit, when set at link time beside Stamp (-X github.com/standardax/sax/internal/saxrev.Commit=<sha>),
// is the full commit the binary was built from. A release's binaries carry the release's source
// commit: the one its pins were built from (tools/release), not the tag's own commit, which only adds
// those pins.
var Commit string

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
	c, dirty := strings.CutSuffix(gitCommit(dir), "+dirty")
	if c == "" {
		return ""
	}
	if dirty {
		return short(c) + "+dirty"
	}
	return short(c)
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

// Info is what Line prints: a binary's sax version and the commit it was built from.
type Info struct {
	// Version is a release (v0.2.9) or a Go pseudo-version; "(devel)" for a build from a
	// checkout Go gave no version; Unknown when the binary doesn't hold sax at all.
	Version string
	// Commit is the full commit when known (else a pseudo-version's 12 characters), with "+dirty"
	// for a checkout with uncommitted changes; Unknown when nothing says.
	Commit string
}

// Line is i as -version prints it: "<name> <version> (commit <commit>)".
func (i Info) Line(name string) string {
	return fmt.Sprintf("%s %s (commit %s)", name, i.Version, i.Commit)
}

// Version is this binary's Info (InfoFrom), from its link-time stamps, its build info and, for a
// build from a local copy that neither describes, that copy's checkout.
func Version() Info {
	bi, _ := debug.ReadBuildInfo()
	return InfoFrom(Stamp, Commit, bi, func() string {
		if _, file, _, ok := runtime.Caller(0); ok && filepath.IsAbs(file) {
			return gitCommit(filepath.Dir(file))
		}
		return ""
	})
}

// InfoFrom is the Info of a binary stamped stamp and commit (Stamp, Commit) with build info bi.
// A stamped version is a release build's: its commit is commit, else Unknown, and nothing else is
// read. Otherwise, when sax is the main module, its version and VCS revision ("+dirty" moved from
// the version Go derives to the commit), or a pseudo-version's commit; when sax is a dependency (a
// suite's binary), its version, or its replacement's. checkout (the full commit of the local copy
// sax was compiled from, "" when there is none) is asked only for a build from a local copy that
// names no commit (a "(devel)" version with no VCS revision: go run, go test, a replace with a
// directory), never for a tagged or pseudo-versioned module, whose source isn't a checkout of sax.
func InfoFrom(stamp, commit string, bi *debug.BuildInfo, checkout func() string) Info {
	if stamp != "" {
		return Info{Version: stamp, Commit: cmp.Or(commit, Unknown)}
	}
	i := Info{Version: Unknown, Commit: cmp.Or(commit, Unknown)}
	if bi == nil {
		return i
	}
	var v string
	found := false
	if bi.Main.Path == module {
		found, v = true, bi.Main.Version
		var dirty bool
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				if i.Commit == Unknown && fullCommit.MatchString(s.Value) {
					i.Commit = s.Value
				}
			case "vcs.modified":
				dirty = s.Value == "true"
			}
		}
		if i.Commit != Unknown && dirty {
			i.Commit += "+dirty"
			v = strings.TrimSuffix(v, "+dirty")
		}
	} else {
		for _, d := range bi.Deps {
			if d.Path != module {
				continue
			}
			found, v = true, d.Version
			if d.Replace != nil {
				v = d.Replace.Version // never its Path: a local folder or a fork's address
			}
		}
	}
	if !found {
		return i
	}
	v = strings.TrimSuffix(v, "+incompatible")
	if v == "" || v == "(devel)" {
		i.Version = "(devel)"
		if i.Commit == Unknown && checkout != nil {
			if c := checkout(); c != "" {
				i.Commit = c
			}
		}
		return i
	}
	i.Version = v
	if m := pseudo.FindStringSubmatch(v); m != nil && i.Commit == Unknown {
		i.Commit = m[1]
	}
	return i
}

// fullCommit is a full commit, as a version line prints one.
var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// gitCommit is the full commit of the checkout holding dir, with "+dirty" when tracked files
// changed; "" when dir isn't in a checkout or git isn't there.
func gitCommit(dir string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "HEAD").Output()
	r := strings.TrimSpace(string(out))
	if err != nil || !fullCommit.MatchString(r) {
		return ""
	}
	if st, err := exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain", "--untracked-files=no").Output(); err == nil && len(strings.TrimSpace(string(st))) > 0 {
		r += "+dirty"
	}
	return r
}
