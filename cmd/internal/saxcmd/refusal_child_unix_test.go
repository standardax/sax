//go:build unix

package saxcmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"testing"

	"github.com/standardax/sax/internal/refusal"
)

// TestRefusalChildHelper is the child of TestRefusalCrossesIntoChild: a keyed step on a live
// credential given another notice's code, as sax-check runs its steps (runSuite).
func TestRefusalChildHelper(t *testing.T) {
	cfg := os.Getenv("SAX_REFUSAL_CHILD_CONFIG")
	if cfg == "" {
		t.Skip("run by TestRefusalCrossesIntoChild")
	}
	os.Exit(suiteStep(cfg, modeKeyed, []string{"run", "-allow-live", "-max-usd", "3", "-live-notice", "0badc0de", "-yes"}, os.Stderr))
}

// A refusal in a child sax (a step sax-check runs) is written to the file the parent named: the
// variable crosses into the child's environment (childEnv), and the parent reads the child's record.
func TestRefusalCrossesIntoChild(t *testing.T) {
	cfg := liveConfig(t)
	c, err := LoadConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable() // not os.Args[0]: a step run in-process (suiteStep) rewrites os.Args
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(refusal.EnvVar, "")
	var errb bytes.Buffer
	code, r, err := withRefusalFile(func() int {
		cmd := childCommand(context.Background(), exe, "-test.run=^TestRefusalChildHelper$")
		cmd.Env = append(childEnv(c), "SAX_REFUSAL_CHILD_CONFIG="+cfg)
		cmd.Stdout, cmd.Stderr = &errb, &errb
		var ee *exec.ExitError
		if err := cmd.Run(); errors.As(err, &ee) {
			return ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return 0
	})
	if err != nil {
		t.Fatal(err)
	}
	if code != 2 || r == nil {
		t.Fatalf("exit %d, record %v: %s", code, r, errb.String())
	}
	n := noticeFor(t, cfg, 3)
	if r.Kind != refusal.KindLiveNotice || r.Code != "R-LIVE" || !bytes.Contains(errb.Bytes(), []byte(r.Notice)) ||
		!reflect.DeepEqual(r.Codes, []string{n.Code}) || r.NoticeHash != n.Code {
		t.Errorf("%+v\n%s", r, errb.String())
	}
	if os.Getenv(refusal.EnvVar) != "" {
		t.Error("the variable outlived withRefusalFile")
	}
}
