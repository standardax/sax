package saxrev

import (
	"regexp"
	"runtime/debug"
	"strings"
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

func TestInfoFrom(t *testing.T) {
	const full = "0123456789abcdef0123456789abcdef01234567"
	const other = "89abcdef0123456789abcdef0123456789abcdef"
	dep := func(v string, r *debug.Module) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Path: "example.com/suite"},
			Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: other}}, // the suite's, never sax's
			Deps:     []*debug.Module{{Path: "example.com/other", Version: "v1.0.0"}, {Path: module, Version: v, Replace: r}}}
	}
	main := func(v string, settings ...string) *debug.BuildInfo {
		bi := &debug.BuildInfo{Main: debug.Module{Path: module, Version: v}}
		for i := 0; i+1 < len(settings); i += 2 {
			bi.Settings = append(bi.Settings, debug.BuildSetting{Key: settings[i], Value: settings[i+1]})
		}
		return bi
	}
	for _, c := range []struct {
		name          string
		stamp, commit string
		bi            *debug.BuildInfo
		checkout      string // what the local copy's checkout says; "" none
		want          Info
		asks          bool // the checkout is asked
	}{
		{"release build", "v0.2.9", full, main("(devel)"), full, Info{"v0.2.9", full}, false},
		{"release build, no commit stamp", "v0.2.9", "", main("(devel)"), full, Info{"v0.2.9", Unknown}, false},
		{"checkout build", "", "", main("(devel)", "vcs.revision", full, "vcs.modified", "false"), other, Info{"(devel)", full}, false},
		{"checkout build, Go's version, dirty", "", "", main("v0.2.9-0.20261214120000-0123456789ab+dirty", "vcs.revision", full, "vcs.modified", "true"), "",
			Info{"v0.2.9-0.20261214120000-0123456789ab", full + "+dirty"}, false},
		{"checkout build, no version", "", "", main("", "vcs.revision", full), "", Info{"(devel)", full}, false},
		{"go run (no VCS stamp)", "", "", main("(devel)"), full + "+dirty", Info{"(devel)", full + "+dirty"}, true},
		{"go install at a tag", "", "", &debug.BuildInfo{Main: debug.Module{Path: module, Version: "v0.2.9", Sum: "h1:x"}}, other, Info{"v0.2.9", Unknown}, false},
		{"go install at a pseudo-version", "", "", main("v0.2.10-0.20261214120000-0123456789ab"), other,
			Info{"v0.2.10-0.20261214120000-0123456789ab", "0123456789ab"}, false},
		{"suite on a tag", "", "", dep("v0.2.9", nil), other, Info{"v0.2.9", Unknown}, false},
		{"suite on a pseudo-version", "", "", dep("v0.0.0-20261207120000-abcdef123456", nil), other,
			Info{"v0.0.0-20261207120000-abcdef123456", "abcdef123456"}, false},
		{"suite on a local copy", "", "", dep("v0.2.9", &debug.Module{Path: "/home/someone/sax"}), full, Info{"(devel)", full}, true},
		{"suite on a fork's tag", "", "", dep("v0.2.9", &debug.Module{Path: "example.com/fork", Version: "v0.2.10"}), other, Info{"v0.2.10", Unknown}, false},
		{"suite on a fork's pseudo-version", "", "", dep("v0.2.9", &debug.Module{Path: "example.com/fork", Version: "v0.0.0-20261207120000-abcdef123456"}), other,
			Info{"v0.0.0-20261207120000-abcdef123456", "abcdef123456"}, false},
		{"no sax in the build", "", "", &debug.BuildInfo{Main: debug.Module{Path: "example.com/x"}}, other, Info{Unknown, Unknown}, false},
		{"no build info", "", "", nil, other, Info{Unknown, Unknown}, false},
	} {
		asked := false
		got := InfoFrom(c.stamp, c.commit, c.bi, func() string { asked = true; return c.checkout })
		if got != c.want || asked != c.asks {
			t.Errorf("%s: got %+v (checkout asked: %t), want %+v (%t)", c.name, got, asked, c.want, c.asks)
		}
		if strings.Contains(got.Line("x"), "someone") || strings.Contains(got.Line("x"), "fork") {
			t.Errorf("%s: %q names a replacement's path", c.name, got.Line("x"))
		}
	}
	if got := (Info{"v0.2.9", full}).Line("sax-check"); got != "sax-check v0.2.9 (commit "+full+")" {
		t.Errorf("Line = %q", got)
	}
}

func TestVersionUnderTest(t *testing.T) {
	// Under go test nothing is stamped and Go records no VCS revision: the checkout's commit.
	got := Version()
	if got.Version != "(devel)" || !regexp.MustCompile(`^([0-9a-f]{40}(\+dirty)?|unknown)$`).MatchString(got.Commit) {
		t.Fatalf("Version() = %+v", got)
	}
}
