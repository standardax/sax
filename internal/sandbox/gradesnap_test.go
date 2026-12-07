package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// gradeFake records the grading snapshot's commands: root's (ExecRoot) and the agent's (Exec).
type gradeFake struct {
	calls []string
	opts  []ExecOptions
	fail  string // a script containing this fails
}

func (g *gradeFake) run(who string, argv []string, opt ExecOptions) (ExecResult, error) {
	var name, arg string
	switch {
	case who == "root" && len(argv) == 5 && argv[0] == "/bin/sh" && argv[1] == "-c" && argv[3] == "sh":
		name = map[string]string{gradeMakeScript: "make", gradeLockScript: "lock", gradeUnlockScript: "unlock"}[argv[2]]
		arg = argv[4]
	case who == "agent" && len(argv) == 7 && slices.Equal(argv[:5], []string{"/usr/bin/python3", "-I", "-S", "-c", gradeWorker}):
		name, arg = argv[5], argv[6]
	default:
		return ExecResult{}, errors.New("unexpected argv")
	}
	g.calls = append(g.calls, who+" "+name+" "+arg)
	g.opts = append(g.opts, opt)
	if g.fail != "" && name == g.fail {
		return ExecResult{ExitCode: 1, Stderr: []byte("first\n" + name + " broke\n")}, nil
	}
	return ExecResult{}, nil
}

type gradeRootFake struct {
	Instance // nil: only Exec and ExecRoot are called
	*gradeFake
}

func (g gradeRootFake) ExecRoot(_ context.Context, argv []string, opt ExecOptions) (ExecResult, error) {
	return g.run("root", argv, opt)
}
func (g gradeRootFake) Exec(_ context.Context, argv []string, opt ExecOptions) (ExecResult, error) {
	return g.run("agent", argv, opt)
}

// gradeNoRoot is an Instance without ExecRoot.
type gradeNoRoot struct{ Instance }

// Root only makes and locks the snapshot's folder; the copy, the restore and the IPC cleanup run
// as the agent's user, the only one that can read everything the agent wrote. Every step runs
// /bin/sh by absolute path with the system's environment. The folder is locked again even when
// the copy or the restore fails.
func TestGradeSnapshotSteps(t *testing.T) {
	ctx := context.Background()
	g := &gradeFake{}
	in := gradeRootFake{gradeFake: g}
	if err := SnapshotForGrading(ctx, in); err != nil {
		t.Fatal(err)
	}
	if err := RestoreForGrading(ctx, in); err != nil {
		t.Fatal(err)
	}
	if err := ClearAgentIPC(ctx, in); err != nil {
		t.Fatal(err)
	}
	want := "root make /var/lib/sax-grade|agent snapshot /var/lib/sax-grade|root lock /var/lib/sax-grade|" +
		"root unlock /var/lib/sax-grade|agent restore /var/lib/sax-grade|root lock /var/lib/sax-grade|agent ipc /var/lib/sax-grade"
	if got := strings.Join(g.calls, "|"); got != want {
		t.Fatalf("steps\n %s\nwant\n %s", got, want)
	}
	for i, o := range g.opts {
		if o.Dir != "/" || o.Env["PATH"] != SystemPath || o.Env["LD_PRELOAD"] != "" || len(o.Env) != len(SystemEnv()) {
			t.Errorf("step %d: %+v", i, o)
		}
	}
	for _, step := range []string{"snapshot", "restore"} {
		g := &gradeFake{fail: step}
		in := gradeRootFake{gradeFake: g}
		var err error
		if step == "snapshot" {
			err = SnapshotForGrading(ctx, in)
		} else {
			err = RestoreForGrading(ctx, in)
		}
		if err == nil || !strings.Contains(err.Error(), step+" broke") || !strings.HasSuffix(g.calls[len(g.calls)-1], "lock /var/lib/sax-grade") {
			t.Errorf("%s failing: %v, steps %v", step, err, g.calls)
		}
	}
	// A lock that fails fails the step.
	g = &gradeFake{fail: "lock"}
	if err := SnapshotForGrading(ctx, gradeRootFake{gradeFake: g}); err == nil || !strings.Contains(err.Error(), "locking") {
		t.Errorf("a failed lock: %v", err)
	}
	// Without root exec there's no snapshot.
	if err := SnapshotForGrading(ctx, gradeNoRoot{}); err == nil || !strings.Contains(err.Error(), "can't run commands as root") {
		t.Errorf("no root exec: %v", err)
	}
}

// The root steps name every program by absolute path; the worker runs only /bin/cp and
// /usr/bin/ipcrm, by absolute path with a fixed PATH; the snapshot's folder is left out of the walk;
// the root steps never make a folder others may write and read.
func TestGradeScriptsUseAbsolutePaths(t *testing.T) {
	for name, s := range map[string]string{"make": gradeMakeScript, "lock": gradeLockScript, "unlock": gradeUnlockScript} {
		for _, f := range strings.Fields(s) {
			f = strings.Trim(f, "$()\"'`;")
			if slices.Contains([]string{"mkdir", "chmod", "stat"}, f) {
				t.Errorf("%s runs %s by name", name, f)
			}
		}
	}
	for _, want := range []string{`["/bin/cp", "-a", "--reflink=auto"]`, `["/usr/bin/ipcrm", "--all"]`, `env = {"PATH": "/usr/bin:/bin", "LC_ALL": "C"}`,
		`skip = {"/proc", "/sys", "/dev/mqueue", base}`, "alone()\n{"} {
		if !strings.Contains(gradeWorker, want) {
			t.Errorf("the worker lacks %q", want)
		}
	}
	if strings.Contains(gradeMakeScript+gradeUnlockScript, "0777") || !strings.Contains(gradeMakeScript, "-m 0703") || !strings.Contains(gradeUnlockScript, "0701") {
		t.Errorf("the snapshot's folder modes: %q %q", gradeMakeScript, gradeUnlockScript)
	}
}
