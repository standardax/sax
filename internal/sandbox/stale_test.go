package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A dead run's containers and networks are found by their labels on the daemon and removed,
// whoever started them; a live run's never are, on this machine (its owner's lock is held) or
// another (its deadline hasn't passed).
func TestSweepContainers(t *testing.T) {
	host, me, err := ownerID()
	if err != nil {
		t.Fatal(err)
	}
	// A dead process of this machine: its lock file is there, unlocked. A live one: locked.
	dead, live := randID(), randID()
	for _, id := range []string{dead, live} {
		if err := os.WriteFile(filepath.Join(OwnerDir, id+".lock"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lf, err := os.OpenFile(filepath.Join(OwnerDir, live+".lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	if err := lockFile(lf); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	created := func(ago time.Duration) string { return now.Add(-ago).Format("2006-01-02 15:04:05 -0700 MST") }
	unix := func(d time.Duration) string { return strconv.FormatInt(now.Add(d).Unix(), 10) }
	line := func(name, run, owner, deadline, made string) string {
		return strings.Join([]string{name, run, owner, deadline, made}, "\t") + "\n"
	}
	ps := line("dev-dead-proxy", "dead", host+"/"+dead, "", created(time.Minute)) +
		line("dev-gone-agent", "gone", host+"/"+randID(), "", created(time.Minute)) + // its lock file is gone with it
		line("dev-live-agent", "live", host+"/"+live, "", created(20*time.Hour)) +
		line("dev-mine-agent", "mine", host+"/"+me, "", created(20*time.Hour)) +
		line("dev-far-agent", "far", "otherhost000000000000000/"+randID(), unix(time.Hour), created(20*time.Hour)) +
		line("dev-late-agent", "late", "otherhost000000000000000/"+randID(), unix(-time.Minute), created(time.Hour)) +
		line("dev-old-agent", "old", "", "", created(13*time.Hour)) +
		line("dev-new-agent", "new", "", "", created(time.Hour)) +
		line("other-agent", "x", "", "", created(100*time.Hour)) // not sax's name
	nets := line("dev-dead-int", "dead", host+"/"+dead, "", created(time.Minute)) +
		line("dev-live-int", "live", host+"/"+live, "", created(20*time.Hour)) +
		line("dev-old2-int", "old2", "", "", created(13*time.Hour)) // a network whose containers are gone
	dir := t.TempDir()
	write := func(n, s string) string {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	psf, netf, log := write("ps", ps), write("nets", nets), filepath.Join(dir, "log")
	script := `#!/bin/sh
case "$1" in
ps) case "$*" in *sax.run*) cat "` + psf + `" ;; esac ;;
network) case "$2" in ls) cat "` + netf + `" ;; rm) echo "$*" >> "` + log + `" ;; esac ;;
rm) echo "$*" >> "` + log + `" ;;
esac
`
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	write("bin/docker", script)
	os.Chmod(filepath.Join(bin, "docker"), 0o755)
	fakeDockerPath(t, bin)

	gone, err := SweepContainers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"dev-dead-proxy", "dev-gone-agent", "dev-late-agent", "dev-old-agent", "dev-dead-int", "dev-old2-int"}
	if strings.Join(gone, ",") != strings.Join(want, ",") {
		t.Errorf("swept %v, want %v", gone, want)
	}
	b, _ := os.ReadFile(log)
	for _, kept := range []string{"live", "mine", "far", "new", "other-agent"} {
		if strings.Contains(string(b), "dev-"+kept+"-") || strings.Contains(string(b), kept+"-agent ") {
			t.Errorf("a live or unknown run's %s was removed:\n%s", kept, b)
		}
	}
	if _, err := os.Stat(filepath.Join(OwnerDir, dead+".lock")); err == nil {
		t.Error("a dead owner's lock file was left")
	}
	if _, err := os.Stat(filepath.Join(OwnerDir, live+".lock")); err != nil {
		t.Error("a live owner's lock file was removed")
	}
}

// TestMain keeps the package's tests' owner files out of the user's cache folder.
func TestMain(m *testing.M) {
	if d := os.Getenv("SAX_TEST_OWNER_DIR"); d != "" { // a child of TestSweepSparesLiveRunsDocker
		OwnerDir = d
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("", "sax-owners-")
	if err != nil {
		panic(err)
	}
	OwnerDir = dir
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// A process's lock file appears already locked, and starting prunes the dead ones' files.
func TestOwnerFiles(t *testing.T) {
	if _, _, err := ownerID(); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(OwnerDir, owner.id+".lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if held, err := lockHeld(f); err != nil || !held {
		t.Errorf("this process's lock file isn't locked: %v %v", held, err)
	}
	dead := filepath.Join(OwnerDir, randID()+".lock")
	os.WriteFile(dead, nil, 0o600)
	pruneOwners(OwnerDir)
	if _, err := os.Stat(dead); err == nil {
		t.Error("a dead process's lock file was kept")
	}
	if _, err := os.Stat(f.Name()); err != nil {
		t.Error("this process's lock file was pruned")
	}
}

func TestOwnerLabels(t *testing.T) {
	d := time.Unix(1800000000, 0)
	got := strings.Join(ownerLabels(d), " ")
	if !strings.Contains(got, "--label "+labelDeadline+"=1800000000") {
		t.Errorf("labels %q", got)
	}
	if strings.Contains(strings.Join(ownerLabels(time.Time{}), " "), labelDeadline) {
		t.Error("a run with no limit has a deadline")
	}
}

// The owners' folder is never under the user's cache, which a cleaner may purge while a run is
// live.
func TestOwnerDirNotACache(t *testing.T) {
	defer func(d string) { OwnerDir = d }(OwnerDir)
	OwnerDir = ""
	t.Setenv("XDG_STATE_HOME", "")
	d, err := ownerDir()
	if err != nil {
		t.Fatal(err)
	}
	if c, err := os.UserCacheDir(); err == nil && strings.HasPrefix(d, c+string(filepath.Separator)) {
		t.Errorf("owners in the cache: %s", d)
	}
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	if d, _ := ownerDir(); d != filepath.Join(state, "sax", "owners") {
		t.Errorf("with XDG_STATE_HOME: %s", d)
	}
}

// A truncated or corrupt host-id file is replaced by a real ID, never read as one.
func TestCorruptHostIDReplaced(t *testing.T) {
	for _, bad := range []string{"", "short\n", "zzzzzzzzzzzzzzzzzzzzzzzz\n"} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "host-id"), []byte(bad), 0o600)
		id, err := hostID(dir)
		if err != nil || len(id) != 24 || strings.Trim(id, "0123456789abcdef") != "" {
			t.Errorf("%q: %q %v", bad, id, err)
		}
		if again, _ := hostID(dir); again != id {
			t.Errorf("%q: the replacement didn't stick: %q then %q", bad, id, again)
		}
	}
}
