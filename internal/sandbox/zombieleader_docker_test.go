//go:build docker

package sandbox

import (
	"context"
	"strings"
	"testing"
	"time"
)

// zombieLeaderProbe leaves a process whose main thread has exited (pthread_exit) while a worker
// thread keeps running: /proc/<tgid>/status shows State Z, and the live thread is only under
// /proc/<tgid>/task/. A probe found
// KillProcesses returned nil beside it and the grading snapshot ran beside it.
const zombieLeaderProbe = `import ctypes, os, time, threading
libc = ctypes.CDLL("libc.so.6", use_errno=True)
def worker():
    while True:
        try:
            # Written beside and renamed in: a read never finds it truncated and empty.
            with open("/tmp/sax-zombie-heartbeat.tmp", "w") as f:
                f.write(str(time.time()))
            os.replace("/tmp/sax-zombie-heartbeat.tmp", "/tmp/sax-zombie-heartbeat")
        except OSError:
            pass
        time.sleep(0.05)
threading.Thread(target=worker, daemon=False).start()
time.sleep(0.2)
libc.pthread_exit(None)  # the group leader exits; the worker thread lives on
`

func TestZombieLeaderSurvivesKill(t *testing.T) {
	requireImages(t)
	bin := buildTestProxy(t)
	spec := testSpec(t, bin)
	fixedID(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())
	sh := func(s string) string {
		t.Helper()
		res, err := sb.Exec(ctx, []string{"/bin/sh", "-c", s}, ExecOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(res.Stdout) + string(res.Stderr))
	}

	// The agent's session leaves a multithreaded process behind, detached from the exec.
	if res, err := sb.Exec(ctx, []string{"/bin/sh", "-c",
		`nohup setsid /usr/bin/python3 -c '` + zombieLeaderProbe + `' >/dev/null 2>&1 & echo ok`}, ExecOptions{}); err != nil || res.ExitCode != 0 {
		t.Fatalf("launch: %v %s", err, res.Stderr)
	}
	time.Sleep(time.Second)
	states := sh(`for d in /proc/[0-9]*; do [ "$(stat -c %u $d 2>/dev/null)" = "$(id -u)" ] || continue; ` +
		`echo "${d#/proc/} $(awk '/^State:/{print $2}' $d/status 2>/dev/null) $(ls $d/task 2>/dev/null | wc -l)"; done`)
	t.Logf("agent-uid pids, states and task counts:\n%s", states)
	// runc's /proc shows the leader Z with its live thread under task/ ("Z 2"); gVisor's shows
	// the leader Z and lists the live thread as an entry of its own, which the kill's scan
	// finds as well. Either way the heartbeat below proves a thread is alive.
	if !strings.Contains(states, " Z 2") && !(IsGVisor(ctx) && strings.Contains(states, " Z ")) {
		t.Fatalf("the probe didn't leave a zombie leader with a live thread:\n%s", states)
	}
	// The thread is alive: within a few seconds its heartbeat shows one value, then another.
	first, moved := "", false
	for deadline := time.Now().Add(3 * time.Second); !moved && time.Now().Before(deadline); {
		v := sh(`cat /tmp/sax-zombie-heartbeat 2>/dev/null`)
		switch {
		case v == "":
		case first == "":
			first = v
		case v != first:
			moved = true
			continue
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !moved {
		t.Fatalf("the probe's thread isn't running: its heartbeat was %q and didn't change", first)
	}

	// The snapshot step refuses to run beside the live thread. Under gVisor its /proc can leave the
	// thread out, so the step's own check can't see it (guarantees' "Not covered"): KillProcesses,
	// which the runner runs before it, stops it with kill -1, checked below.
	if !IsGVisor(ctx) {
		if err := SnapshotForGrading(ctx, sb); err == nil || !strings.Contains(err.Error(), "a process of the agent's user is running") {
			t.Errorf("SnapshotForGrading beside a live agent thread: %v, want a refusal", err)
		}
	}

	if err := sb.KillProcesses(ctx); err != nil {
		t.Fatalf("KillProcesses: %v", err)
	}
	a := sh(`cat /tmp/sax-zombie-heartbeat 2>/dev/null || echo none`)
	time.Sleep(500 * time.Millisecond)
	b := sh(`cat /tmp/sax-zombie-heartbeat 2>/dev/null || echo none`)
	if a != b {
		t.Errorf("an agent thread is still running after KillProcesses returned nil (heartbeat %s -> %s)", a, b)
	}
	if left := sh(`n=0; for d in /proc/[0-9]*/task/[0-9]*; do ` +
		`case "$(awk '/^State:/{print $2}' $d/status 2>/dev/null)" in Z|"") ;; *) [ "$(awk '/^Uid:/{print $2}' $d/status 2>/dev/null)" = "$(id -u)" ] && n=$((n+1)) ;; esac; done; echo $n`); left != "1" {
		t.Errorf("live agent-uid tasks after KillProcesses: %s, want 1 (this shell)", left)
	}
}
