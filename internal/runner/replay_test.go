package runner

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// A shim whose template failed is in the run's notes, with the request it was for.
func TestReplayNotesNameFailedShims(t *testing.T) {
	notes := replayNotes([]rec.Request{
		{Method: "POST", URL: "https://api.vendor.test/v1/calc", ShimError: "ground: the body template failed, so the live response was served: x"},
		{Method: "GET", URL: "https://docs.vendor.test/a", Replay: "hit"},
	}, false)
	if len(notes) != 2 || notes[0] != "replay: 1 hit" ||
		!strings.HasPrefix(notes[1], "shim ground: the body template failed") || !strings.HasSuffix(notes[1], "(POST https://api.vendor.test/v1/calc)") {
		t.Errorf("%q", notes)
	}
}

// A pip archive is installed forced (without its dependencies), then again for any it adds; a
// version, or an npm package, is one plain install.
func TestPackageInstallCommands(t *testing.T) {
	got, _ := Package{Manager: "pip", Name: "sdk", File: "/h/sdk-1.2.0-py3-none-any.whl"}.installArgvs("/opt/packages/0/sdk-1.2.0-py3-none-any.whl")
	if len(got) != 2 || !strings.Contains(strings.Join(got[0], " "), "--force-reinstall --no-deps /opt/packages/0/sdk-1.2.0-py3-none-any.whl") ||
		strings.Contains(strings.Join(got[1], " "), "--force-reinstall") {
		t.Errorf("pip archive: %q", got)
	}
	got, _ = Package{Manager: "pip", Name: "sdk", Version: "1.2.0"}.installArgvs("")
	if len(got) != 1 || got[0][len(got[0])-1] != "sdk==1.2.0" || strings.Contains(strings.Join(got[0], " "), "force") {
		t.Errorf("pip version: %q", got)
	}
	got, _ = Package{Manager: "npm", Name: "sdk", File: "/h/sdk.tgz"}.installArgvs("/opt/packages/0/sdk.tgz")
	if len(got) != 1 || got[0][len(got[0])-1] != "/opt/packages/0/sdk.tgz" {
		t.Errorf("npm archive: %q", got)
	}
}

// A package's notes and errors say whose it is: the candidate's, or fix's live side's released
// version; both install the same way.
func TestPackageSide(t *testing.T) {
	c, l := Package{Manager: "npm", Name: "sdk", Version: "2.0.0"}, Package{Manager: "npm", Name: "sdk", Version: "1.9.0", Live: true}
	if c.side() != "candidate's" || l.side() != "live side's" {
		t.Errorf("%q %q", c.side(), l.side())
	}
	ca, _ := c.installArgvs("")
	la, _ := l.installArgvs("")
	if strings.Join(ca[0][:len(ca[0])-1], " ") != strings.Join(la[0][:len(la[0])-1], " ") || la[0][len(la[0])-1] != "sdk@1.9.0" {
		t.Errorf("%q %q", ca, la)
	}
}

// A package name, version or file docker would pass on as a flag is refused.
func TestReplayPackageNotAFlag(t *testing.T) {
	for _, p := range []Package{{Manager: "npm", Name: "--registry=http://evil", Version: "1"}, {Manager: "pip", Name: "x", Version: "-e."}} {
		if _, err := p.installArgvs(""); err == nil {
			t.Errorf("%+v accepted", p)
		}
	}
	if _, err := (Package{Manager: "npm", Name: "left-pad", Version: "1.3.0"}).installArgvs(""); err != nil {
		t.Error(err)
	}
}
