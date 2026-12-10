package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A run that ended without its teardown (SIGKILL, a crash, a laptop that slept through it) leaves
// its containers and networks on the daemon, the proxy's holding every real value in its
// environment. SweepContainers finds them on whatever daemon the docker CLI reaches (a remote
// one through DOCKER_HOST included) by their labels, never by a file in a run folder, and
// removes them. A live run's are never swept:
//
//   - Every container and network a run makes carries labelOwner, "<host ID>/<owner ID>": the
//     host ID is this machine's (a random ID kept in OwnerDir, so two machines sharing a daemon,
//     or a host name, never mistake each other's runs), the owner ID this process's, whose lock
//     file in OwnerDir it holds locked as long as it runs. On the machine that made them, they're
//     stale exactly when that lock can be taken: the process is gone, whatever its PID became.
//   - A run's labelDeadline is when its time limit, collect and teardown have certainly passed
//     (Spec.Deadline). Another machine's runs are stale once their deadline is past.
//   - What carries neither (another machine's run with no time limit, or one from a sax before
//     these labels) is stale once older than StaleMaxAge.
//
// Two cases fall to the deadline rule though the run is this machine's: another sax on the same
// machine with another XDG_STATE_HOME (another checkout's or user's OwnerDir) has another host ID,
// so its live runs read as another machine's; and on a laptop that slept, Go's monotonic clock
// (macOS) stops while the wall clock runs on, so a run still within its own time limit may be
// past labelDeadline. A sweep by such a process may then remove a live run's containers.
const (
	labelRun      = "ai.standardax.sax.run"
	labelExec     = "ai.standardax.sax.exec"
	labelOwner    = "ai.standardax.sax.owner"
	labelDeadline = "ai.standardax.sax.deadline"
)

// StaleMaxAge is how old a sax container or network must be to be swept when nothing says
// whether its run is alive: another machine's run with no deadline, or one from before the
// owner labels. On a host without file locks (owner_other.go: not Unix, which sax doesn't build
// on), a run would have no owner label, so its own run with no time limit would be swept past this
// age too, live or not.
var StaleMaxAge = 12 * time.Hour

// OwnerDir holds this machine's host ID and the lock file of every running sax process that
// started a sandbox ("" for sax/owners in $XDG_STATE_HOME, else the user's config folder). Never
// a cache folder: a cleaner that purges a live run's lock file would get its containers swept.
var OwnerDir = ""

func ownerDir() (string, error) {
	if OwnerDir != "" {
		return OwnerDir, nil
	}
	if d := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(d) {
		return filepath.Join(d, "sax", "owners"), nil
	}
	c, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(c, "sax", "owners"), nil
}

var owner struct {
	once     sync.Once
	host, id string
	err      error
	f        *os.File // held, locked, for the process's life
}

// ownerLabels are the labels marking a run's containers and networks as this process's, with
// the run's deadline when it has one. Without an owner (OwnerDir can't be written), only the
// deadline and the age decide.
func ownerLabels(deadline time.Time) []string {
	var out []string
	if host, id, err := ownerID(); err == nil {
		out = append(out, "--label", labelOwner+"="+host+"/"+id)
	}
	if !deadline.IsZero() {
		out = append(out, "--label", labelDeadline+"="+strconv.FormatInt(deadline.Unix(), 10))
	}
	return out
}

// ownerID is this machine's host ID and this process's owner ID, its lock file made and locked
// on first use.
func ownerID() (string, string, error) {
	owner.once.Do(func() {
		dir, err := ownerDir()
		if err == nil {
			err = os.MkdirAll(dir, 0o700)
		}
		if err == nil {
			owner.host, err = hostID(dir)
		}
		if err != nil {
			owner.err = err
			return
		}
		owner.id = randID()
		// Locked under a temporary name, then renamed: a file named <id>.lock is always locked
		// from the moment it appears, so a sweep never takes a starting process for a dead one.
		tmp := filepath.Join(dir, owner.id+".lock.tmp")
		f, err := os.OpenFile(tmp, os.O_CREATE|os.O_RDWR|os.O_EXCL, 0o600)
		if err == nil {
			if err = lockFile(f); err == nil {
				err = os.Rename(tmp, filepath.Join(dir, owner.id+".lock"))
			}
			if err != nil {
				f.Close()
				os.Remove(tmp)
			}
		}
		owner.f, owner.err = f, err
		if err == nil {
			pruneOwners(dir)
		}
	})
	return owner.host, owner.id, owner.err
}

// pruneOwners removes the lock files of processes that are gone, so dir doesn't grow with every
// process that started a sandbox.
func pruneOwners(dir string) {
	es, _ := os.ReadDir(dir)
	for _, e := range es {
		id, ok := strings.CutSuffix(e.Name(), ".lock")
		if !ok || len(id) != 24 || id == owner.id {
			continue
		}
		f, err := os.OpenFile(filepath.Join(dir, e.Name()), os.O_RDWR, 0)
		if err != nil {
			continue
		}
		if held, err := lockHeld(f); err == nil && !held {
			os.Remove(f.Name())
		}
		f.Close()
	}
}

// hostID is this machine's random ID, made once in dir. A file that doesn't hold one (truncated,
// corrupt) is replaced.
func hostID(dir string) (string, error) {
	p := filepath.Join(dir, "host-id")
	if id, ok := readHostID(p); ok {
		return id, nil
	}
	id := randID()
	tmp := p + "." + randID()
	if err := os.WriteFile(tmp, []byte(id+"\n"), 0o600); err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	// Two processes making it at once: the first link wins, and both read the winner.
	if err := os.Link(tmp, p); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	if id, ok := readHostID(p); ok {
		return id, nil
	}
	// The file there is bad: ours replaces it.
	if err := os.Rename(tmp, p); err != nil {
		return "", err
	}
	if id, ok := readHostID(p); ok {
		return id, nil
	}
	return "", fmt.Errorf("sandbox: %s doesn't hold a host ID", p)
}

// readHostID reads a host ID file: 24 hex digits.
func readHostID(p string) (string, bool) {
	b, err := os.ReadFile(p)
	if err != nil {
		return "", false
	}
	id := string(bytes.TrimSpace(b))
	if _, err := hex.DecodeString(id); err != nil || len(id) != 24 {
		return "", false
	}
	return id, true
}

func randID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// ownerAlive reports whether the owner label names a live process: known is false when this
// machine can't tell (another machine's, or a label it can't read).
func ownerAlive(label string) (alive, known bool) {
	host, id, ok := strings.Cut(label, "/")
	myHost, myID, err := ownerID()
	if !ok || err != nil || host != myHost || len(id) != 24 || strings.ContainsAny(id, `/\.`) {
		return false, false
	}
	if id == myID {
		return true, true
	}
	dir, _ := ownerDir()
	f, err := os.OpenFile(filepath.Join(dir, id+".lock"), os.O_RDWR, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, true // its lock file is gone with it
	}
	if err != nil {
		return false, false
	}
	defer f.Close()
	held, err := lockHeld(f)
	if err != nil {
		return false, false
	}
	if !held {
		os.Remove(f.Name()) // the process is gone: its lock file goes too
	}
	return held, true
}

// leftover is one sax container or network on the daemon.
type leftover struct {
	name, run, owner, deadline string
	created                    time.Time
}

// stale reports whether l's run is certainly over (see the rules above).
func (l leftover) stale(now time.Time) bool {
	if l.owner != "" {
		if alive, known := ownerAlive(l.owner); known {
			return !alive
		}
	}
	if l.deadline != "" {
		if d, err := strconv.ParseInt(l.deadline, 10, 64); err == nil {
			return now.After(time.Unix(d, 0))
		}
	}
	return !l.created.IsZero() && now.Sub(l.created) > StaleMaxAge
}

// SweepContainers removes the containers and networks of sax runs that ended without their
// teardown, on the daemon the docker CLI reaches, and returns their names. A daemon it can't
// reach is an error; the caller decides whether that matters.
func SweepContainers(ctx context.Context) ([]string, error) {
	now := time.Now()
	var removed []string
	var errs []error
	cs, err := listLeftovers(ctx, "container")
	if err != nil {
		return nil, err
	}
	for _, c := range cs {
		if !c.stale(now) {
			continue
		}
		if out, err := dockerCombined(ctx, "rm", "-f", "-v", c.name); err != nil && !notFound(out) {
			errs = append(errs, fmt.Errorf("removing %s: %v: %s", c.name, err, strings.TrimSpace(string(out))))
			continue
		}
		removed = append(removed, c.name)
	}
	ns, err := listLeftovers(ctx, "network")
	if err != nil {
		return removed, errors.Join(append(errs, err)...)
	}
	for _, n := range ns {
		if !n.stale(now) { // by its own labels: never because one of its run's containers was stale
			continue
		}
		if out, err := dockerCombined(ctx, "network", "rm", n.name); err != nil && !notFound(out) {
			errs = append(errs, fmt.Errorf("removing network %s: %v: %s", n.name, err, strings.TrimSpace(string(out))))
			continue
		}
		removed = append(removed, n.name)
	}
	return removed, errors.Join(errs...)
}

// listLeftovers lists sax's containers (those of runs, and offline commands') or networks.
func listLeftovers(ctx context.Context, kind string) ([]leftover, error) {
	format := `{{.Names}}` + "\t" + `{{.Label "` + labelRun + `"}}` + "\t" + `{{.Label "` + labelOwner + `"}}` + "\t" +
		`{{.Label "` + labelDeadline + `"}}` + "\t" + `{{.CreatedAt}}`
	filters := []string{labelRun, labelExec}
	if kind == "network" {
		format = strings.Replace(format, "{{.Names}}", "{{.Name}}", 1)
		filters = []string{labelRun}
	}
	var out []leftover
	seen := map[string]bool{}
	for _, f := range filters {
		args := []string{"ps", "-a", "--no-trunc", "--filter", "label=" + f, "--format", format}
		if kind == "network" {
			args = []string{"network", "ls", "--no-trunc", "--filter", "label=" + f, "--format", format}
		}
		b, err := docker(ctx, nil, args...)
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(bytes.NewReader(b))
		for sc.Scan() {
			p := strings.Split(sc.Text(), "\t")
			if len(p) != 5 || p[0] == "" || seen[p[0]] || !strings.HasPrefix(p[0], namePrefix) {
				continue
			}
			seen[p[0]] = true
			out = append(out, leftover{name: p[0], run: p[1], owner: p[2], deadline: p[3], created: parseCreated(p[4])})
		}
	}
	return out, nil
}

// parseCreated reads the docker CLI's CreatedAt ("2026-12-05 09:14:05 -0800 PST"); zero when it
// can't, which never counts as old.
func parseCreated(s string) time.Time {
	f := strings.Fields(s)
	if len(f) < 3 {
		return time.Time{}
	}
	t, err := time.Parse("2006-01-02 15:04:05 -0700", f[0]+" "+f[1]+" "+f[2])
	if err != nil {
		return time.Time{}
	}
	return t
}
