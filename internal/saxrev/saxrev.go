// Package saxrev is the revision of sax a binary was built from, for reports' headers and the
// sax_rev field of record.json, classification.json and sax-check's report.json. It reads the
// binary's build info and imports nothing of sax's.
package saxrev

import (
	"regexp"
	"runtime/debug"
	"strings"
)

// module is sax's module path (saxmod.Module; a test keeps them equal).
const module = "github.com/standardax/sax"

// Devel is the revision of a sax built from a local copy: `go test`, `go run`, or a dependency
// under a replace directive.
const Devel = "devel"

// Rev is this binary's sax revision; "" when it has no build info.
func Rev() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return FromBuildInfo(bi)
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
