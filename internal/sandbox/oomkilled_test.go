package sandbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Under gVisor a kill for memory stops the whole container, and the exec that hit the limit
// returns before Docker has recorded the stop: OOMKilled, read then, is still false. oomKilled
// waits for the recorded stop (docker wait), and a little after it for OOMKilled, which Docker
// reads from an event of its own; it never waits on a container that still runs a command.
func TestOOMKilledUnderGVisorWaitsForTheStop(t *testing.T) {
	settle := gvisorOOMSettle
	gvisorOOMSettle = 500 * time.Millisecond
	t.Cleanup(func() { gvisorOOMSettle = settle })
	for _, c := range []struct {
		name  string
		alive bool
		// oomAfter: how many reads of OOMKilled after the stop still say false (-1: never true).
		oomAfter int
		want     bool
		waited   bool
	}{
		{"killed for memory, recorded with the stop", false, 0, true, true},
		{"killed for memory, recorded after the stop", false, 2, true, true},
		{"stopped otherwise", false, -1, false, true},
		{"still running", true, 0, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			waited, reads := filepath.Join(dir, "waited"), filepath.Join(dir, "reads")
			alive := "1"
			if c.alive {
				alive = "0"
			}
			// exec fails once the sandbox is gone; OOMKilled reads false until wait has returned
			// and then oomAfter more times, as when Docker hasn't yet handled containerd's events.
			scriptDocker(t, fmt.Sprintf(`case "$1" in
exec) exit %s ;;
wait) : > '%s'; echo 137 ;;
inspect)
  if [ ! -e '%s' ] || [ %d -lt 0 ]; then echo false; exit 0; fi
  n=$(cat '%s' 2>/dev/null || echo 0)
  echo $((n + 1)) > '%s'
  if [ "$n" -ge %d ]; then echo true; else echo false; fi ;;
esac`, alive, waited, waited, c.oomAfter, reads, reads, c.oomAfter))
			if got := oomKilled(context.Background(), "c", "agent", true); got != c.want {
				t.Errorf("oomKilled = %v, want %v", got, c.want)
			}
			if _, err := os.Stat(waited); (err == nil) != c.waited {
				t.Errorf("waited for the stop: %v, want %v", err == nil, c.waited)
			}
		})
	}
}

// Under runc oomKilled reads the cgroup's counter, and Docker's flag only when it can't.
func TestOOMKilledUnderRunc(t *testing.T) {
	scriptDocker(t, `case "$1" in
exec) printf 'low 0\nhigh 0\nmax 3\noom 1\noom_kill 1\n' ;;
*) echo "unexpected: $*" >&2; exit 1 ;;
esac`)
	if !oomKilled(context.Background(), "c", "agent", false) {
		t.Error("the cgroup's oom_kill 1 read as no kill")
	}
	scriptDocker(t, `case "$1" in
exec) echo "no such file" >&2; exit 1 ;;
inspect) echo true ;;
esac`)
	if !oomKilled(context.Background(), "c", "agent", false) {
		t.Error("Docker's OOMKilled true read as no kill")
	}
	scriptDocker(t, `case "$1" in
exec) exit 1 ;;
inspect) echo false ;;
wait) echo "waited under runc" >&2; exit 1 ;;
esac`)
	if oomKilled(context.Background(), "c", "agent", false) {
		t.Error("a container Docker says wasn't killed for memory read as one")
	}
}
