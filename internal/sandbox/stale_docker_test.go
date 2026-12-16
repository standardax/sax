//go:build docker

package sandbox

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestSweepChildDocker is TestSweepSparesLiveRunsDocker's child: it starts a sandbox, says so,
// and waits to be killed, as a run killed outright would be.
func TestSweepChildDocker(t *testing.T) {
	bin := os.Getenv("SAX_SWEEP_CHILD")
	if bin == "" {
		t.Skip("run by TestSweepSparesLiveRunsDocker")
	}
	id := fixedID(t)
	spec := testSpec(t, bin)
	spec.Mounts, spec.MCPTap = nil, false
	if _, err := Start(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	os.Stdout.WriteString("started " + id + "\n")
	time.Sleep(10 * time.Minute)
}

// A run's containers survive every other process's sweep while the run's process lives, and go
// at the first sweep once it's killed outright: the orphan a SIGKILL'd run leaves on a remote
// daemon is found by its labels, not by any file of the run's.
func TestSweepSparesLiveRunsDocker(t *testing.T) {
	requireImages(t)
	bin := buildTestProxy(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	// This process's own live sandbox is never swept.
	mine := fixedID(t)
	spec := testSpec(t, bin)
	spec.Mounts, spec.MCPTap = nil, false
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.WithoutCancel(ctx))

	child := exec.Command(os.Args[0], "-test.run=^TestSweepChildDocker$", "-test.v", "-test.timeout=15m")
	// The child is a second sax process on the host: only one traces (this one holds the socket).
	child.Env = append(os.Environ(), "SAX_SWEEP_CHILD="+bin, "SAX_TEST_OWNER_DIR="+OwnerDir, TraceOffEnv+"=off")
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Process.Kill()
	var theirs string
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		if id, ok := strings.CutPrefix(sc.Text(), "started "); ok {
			theirs = id
			break
		}
	}
	if theirs == "" {
		t.Fatal("the child didn't start its sandbox")
	}
	defer func() {
		cctx, ccancel := context.WithTimeout(context.Background(), time.Minute)
		defer ccancel()
		_, _ = dockerCombined(cctx, "rm", "-f", "-v", namePrefix+theirs+"-agent", namePrefix+theirs+"-proxy")
	}()

	// Both live: nothing of either is swept.
	gone, err := SweepContainers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range gone {
		if strings.Contains(g, mine) || strings.Contains(g, theirs) {
			t.Errorf("a live run's %s was swept", g)
		}
	}
	if leftovers(t, theirs) == "" || leftovers(t, mine) == "" {
		t.Fatal("a live run's containers are gone")
	}

	// The child is killed outright: its run's containers and networks go at the next sweep.
	child.Process.Kill()
	child.Wait()
	gone, err = SweepContainers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if left := leftovers(t, theirs); left != "" {
		t.Errorf("a dead run's leftovers survived the sweep (swept %v):\n%s", gone, left)
	}
	if leftovers(t, mine) == "" {
		t.Error("this process's live run was swept with the dead one")
	}
}
