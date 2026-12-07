package saxrev

import (
	"regexp"
	"runtime/debug"
	"testing"

	"github.com/standardax/sax/internal/saxmod"
)

func TestModule(t *testing.T) {
	if module != saxmod.Module {
		t.Fatalf("module %q, saxmod.Module %q", module, saxmod.Module)
	}
}

func TestFromBuildInfo(t *testing.T) {
	dep := func(v string, r *debug.Module) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Path: "example.com/suite"},
			Deps: []*debug.Module{{Path: "example.com/other", Version: "v1.0.0"}, {Path: module, Version: v, Replace: r}}}
	}
	for _, c := range []struct {
		name string
		bi   *debug.BuildInfo
		want string
	}{
		{"main with vcs", &debug.BuildInfo{Main: debug.Module{Path: module, Version: "(devel)"},
			Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "1a2b3c4d5e6f7a8b"}, {Key: "vcs.modified", Value: "false"}}}, "1a2b3c4d"},
		{"main dirty", &debug.BuildInfo{Main: debug.Module{Path: module},
			Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "1a2b3c4d5e6f"}, {Key: "vcs.modified", Value: "true"}}}, "1a2b3c4d+dirty"},
		{"main installed at a tag", &debug.BuildInfo{Main: debug.Module{Path: module, Version: "v0.4.1"}}, "v0.4.1"},
		{"main without vcs", &debug.BuildInfo{Main: debug.Module{Path: module, Version: "(devel)"}}, Devel},
		{"dep tag", dep("v0.4.1", nil), "v0.4.1"},
		{"dep pseudo", dep("v0.0.0-20261207120000-abcdef123456", nil), "abcdef12"},
		{"dep pseudo after pre", dep("v1.2.4-pre.0.20261207120000-abcdef123456", nil), "abcdef12"},
		{"dep pseudo after tag", dep("v1.2.4-0.20261207120000-abcdef123456", nil), "abcdef12"},
		{"dep incompatible", dep("v2.0.0-20261207120000-abcdef123456+incompatible", nil), "abcdef12"},
		{"dep local replace", dep("v0.4.1", &debug.Module{Path: "../sax"}), Devel},
		{"dep replaced by a version", dep("v0.4.1", &debug.Module{Path: "example.com/fork", Version: "v0.4.2"}), "v0.4.2"},
		{"no sax", &debug.BuildInfo{Main: debug.Module{Path: "example.com/x"}}, ""},
	} {
		if got := FromBuildInfo(c.bi); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestRev(t *testing.T) {
	// Under go test the build info has no revision: Rev reads this checkout's commit instead.
	got := Rev()
	if got == "" || got == Devel {
		t.Fatalf("Rev() = %q", got)
	}
	if got != Unknown && !regexp.MustCompile(`^[0-9a-f]{8}(\+dirty)?$`).MatchString(got) {
		t.Fatalf("Rev() = %q, want a short commit", got)
	}
}

func TestLabel(t *testing.T) {
	for in, want := range map[string]string{"": "", "1a2b3c4d": "sax 1a2b3c4d", "v0.4.1": "sax v0.4.1",
		Unknown: "sax (unknown revision)", Devel: "sax (unknown revision)", "1a2b3c4d+dirty": "sax 1a2b3c4d+dirty"} {
		if got := Label(in); got != want {
			t.Errorf("Label(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGitRevOutsideACheckout(t *testing.T) {
	if got := gitRev(t.TempDir()); got != "" {
		t.Fatalf("gitRev outside a checkout = %q", got)
	}
}
