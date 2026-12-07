//go:build docker

package modal

import (
	"bytes"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// zombieLeaderProbe leaves a process whose main thread has exited (pthread_exit) while a worker
// thread keeps running: /proc/<tgid>/status shows State Z, and the live thread is only under
// /proc/<tgid>/task/ (internal/sandbox's TestZombieLeaderSurvivesKill).
const zombieLeaderProbe = `import ctypes, time, threading
libc = ctypes.CDLL("libc.so.6", use_errno=True)
def worker():
    while True:
        try:
            with open("/tmp/sax-rev230b-heartbeat", "w") as f:
                f.write(str(time.time()))
        except OSError:
            pass
        time.sleep(0.05)
threading.Thread(target=worker, daemon=False).start()
time.sleep(0.2)
libc.pthread_exit(None)  # the group leader exits; the worker thread lives on
`

// TestKillScriptReachesAZombieLeadersThreads runs Kill's script, as Modal runs it (root, by
// rootSh), in a local container of a harness image: Modal itself can't be reached at $0, and the
// script is plain shell over /proc.
func TestKillScriptReachesAZombieLeadersThreads(t *testing.T) {
	const image, name = "sax/claude-code:2.1.336-r7", "sax-modal-killscript-test"
	if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
		t.Skipf("no %s: %v", image, err)
	}
	_ = exec.Command("docker", "rm", "-f", name).Run()
	if out, err := exec.Command("docker", "run", "-d", "--name", name, "--init", "--user", "0:0", "--cap-drop", "ALL",
		"--cap-add", "KILL", "--cap-add", "SETUID", "--cap-add", "SETGID", "--security-opt", "no-new-privileges",
		image, "/bin/sleep", "infinity").CombinedOutput(); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
	run := func(user string, argv ...string) (string, int) {
		t.Helper()
		cmd := exec.Command("docker", append([]string{"exec", "-u", user, "-w", "/", "-e", "PATH=" + privPath, name}, argv...)...)
		var o bytes.Buffer
		cmd.Stdout, cmd.Stderr = &o, &o
		err := cmd.Run()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(o.String()), code
	}

	if out, code := run(agentUser, "/bin/sh", "-c", `nohup setsid /usr/bin/python3 -c '`+zombieLeaderProbe+`' >/dev/null 2>&1 & echo ok`); code != 0 {
		t.Fatalf("launch: %s", out)
	}
	time.Sleep(time.Second)
	states, _ := run(agentUser, "/bin/sh", "-c", `for d in /proc/[0-9]*; do [ "$(stat -c %u $d 2>/dev/null)" = "$(id -u)" ] || continue; `+
		`echo "${d#/proc/} $(awk '/^State:/{print $2}' $d/status 2>/dev/null) $(ls $d/task 2>/dev/null | wc -l)"; done`)
	if !strings.Contains(states, " Z 2") {
		t.Fatalf("the probe didn't leave a zombie leader with a live thread:\n%s", states)
	}

	p := rootSh(killScript, agentUser, strconv.Itoa(killTries))
	if out, code := run("root", p.argv...); code != 0 {
		t.Fatalf("killScript: exit %d: %s", code, out)
	}
	a, _ := run("root", "/bin/cat", "/tmp/sax-rev230b-heartbeat")
	time.Sleep(500 * time.Millisecond)
	b, _ := run("root", "/bin/cat", "/tmp/sax-rev230b-heartbeat")
	if a != b {
		t.Errorf("an agent thread is still running after killScript succeeded (heartbeat %s -> %s)", a, b)
	}
}
