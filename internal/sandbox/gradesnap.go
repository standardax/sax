package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// GradeSnapshotDir is where the grading snapshot is kept in the agent's environment: a folder of
// root's, 0700 but while the agent's copy step writes or reads it, so the agent's user can't reach
// the copy (which is its own) to list, read or change it. Root here has no capabilities (the
// sandbox drops them all), so it only makes and locks the folder; the copy and the restore run as
// the agent's user (gradeWorker), the only one that can read and replace everything the agent
// wrote, and only once no other process of that user runs.
const GradeSnapshotDir = "/var/lib/sax-grade"

// The root steps, each with $1 the snapshot folder: make it, writable (not readable) by others
// for the copy step to make its own stage folder in (mkdir refuses a folder already there: the
// agent can't write /var/lib); lock it; unlock it, searchable only, for a restore. A lock checks it
// took.
const (
	gradeMakeScript   = `set -eu; /bin/mkdir -m 0703 -- "$1"`
	gradeLockScript   = `set -eu; /bin/chmod 0700 -- "$1"; [ "$(/usr/bin/stat -c %a -- "$1")" = 700 ]`
	gradeUnlockScript = `set -eu; /bin/chmod 0701 -- "$1"`
)

// gradeWorker is the grading snapshot's work done as the agent's user, a Python program run
// isolated (python3 -I -S: no environment variables, user site or working folder of the agent's
// reach it) with argv verb and the snapshot folder. Every verb first checks that no other process
// of the agent's user runs (the runner stopped them all), reading every thread's status, and fails
// the step if one does, or if a process that's still there can't be read.
//
// snapshot walks the whole filesystem but /proc, /sys, /dev/mqueue and the snapshot folder, never
// following a symlink, and sorts what it finds:
//   - trees: an entry the agent's user owns (a symlink included), saved whole by cp -a (cloned
//     where the storage can) below the stage folder's tree/ at its own path, and not walked
//     further: the workspace, the home, its entries in /tmp. One that is or holds a mount (its
//     device differs from its folder's, or /proc/self/mountinfo lists it) fails the step, at the
//     snapshot and at each restore (the sandbox mounts none of the agent's; a restore empties a
//     tree and must never reach the host). Entries in a tree the agent made unreadable to itself are made readable for the copy
//     and given their modes back right after, so the first command sees them as they were; the
//     modes are kept (modes.json) and set again after every restore.
//   - shared: a folder the agent can write but doesn't own (/tmp, /var/tmp, /run/lock, /dev/shm),
//     walked for the agent's entries; others' in it stay. One that isn't sticky and holds others'
//     entries (which the agent could remove or rename) fails the step.
//
// Something the agent can write that isn't its own and isn't a folder (a file its group or
// everyone may write), or a folder it can search but not list (it could write there by name,
// unseen), fails the step: the restore couldn't put it back.
//
// restore removes the agent's entries in each shared folder, then puts each tree back: one in a
// folder the agent can't write (the workspace and the home, in root's / and /home) is emptied,
// its extended attributes (ACLs included) removed, and refilled from the saved copy, cp -a giving
// it the copy's mode and attributes; a file there is rewritten in place the same way; one replaced by another kind of entry
// is removed and copied back; any other is copied back where the removal left nothing. Then the saved modes are set again. An entry in a
// tree that wasn't the agent's comes back as the agent's (it was the agent's to replace).
//
// ipc removes the agent's System V IPC objects and POSIX message queues (state a process could
// leave for a later command, which no file snapshot holds) and checks none is left.
const gradeWorker = `import json, os, re, shutil, stat, subprocess, sys
verb, base = sys.argv[1], sys.argv[2]
stage = base + "/s"
me = os.getuid()
env = {"PATH": "/usr/bin:/bin", "LC_ALL": "C"}

def fail(msg):
    sys.stderr.write(msg + "\n")
    sys.exit(1)

def show(p):
    return os.fsdecode(p)[:200]

def alone():
    for d in os.listdir("/proc"):
        if not d.isdigit() or int(d) == os.getpid():
            continue
        # Only a process (or task) that's gone is passed over; one that can't be read fails the step.
        try:
            tasks = os.listdir("/proc/" + d + "/task")
        except (FileNotFoundError, ProcessLookupError):
            continue
        except OSError as e:
            fail("can't tell whose process %s is: %s" % (d, e))
        # Every task (thread), not only the process: its main thread can be a zombie (pthread_exit)
        # while another runs, and a thread can change its own uids.
        for t in tasks:
            try:
                with open("/proc/" + d + "/task/" + t + "/status") as f:
                    fields = dict(l.split(":", 1) for l in f if ":" in l)
            except (FileNotFoundError, ProcessLookupError):
                continue
            except OSError as e:
                fail("can't tell whose process %s is: %s" % (d, e))
            # Any of its uids (real, effective, saved, filesystem): /proc's owner can be root's for
            # a process that made itself undumpable.
            if str(me) in fields.get("Uid", "").split() and fields.get("State", "").split()[:1] != ["Z"]:
                fail("a process of the agent's user is running (pid %s)" % d)

def mine(st):
    return st.st_uid == me

def cp(*args):
    r = subprocess.run(["/bin/cp", "-a", "--reflink=auto"] + list(args), env=env, stdin=subprocess.DEVNULL,
                       stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
    if r.returncode != 0:
        fail("copying: " + r.stderr.decode(errors="replace").strip()[-300:])

def save(name, paths):
    with open(stage + "/" + name, "w") as f:
        json.dump([os.fsencode(p).hex() if isinstance(p, str) else [os.fsencode(p[0]).hex(), p[1]] for p in paths], f)

def load(name):
    with open(stage + "/" + name) as f:
        return [os.fsdecode(bytes.fromhex(p)) if isinstance(p, str) else (os.fsdecode(bytes.fromhex(p[0])), p[1]) for p in json.load(f)]

def readable(tree, modes):
    # Entries of the agent's it can't read (or list and enter): made so before they're read.
    stack = [tree]
    while stack:
        p = stack.pop()
        st = os.lstat(p)
        if stat.S_ISLNK(st.st_mode) or not mine(st):
            if stat.S_ISDIR(st.st_mode) and os.access(p, os.R_OK | os.X_OK):
                stack.extend(os.path.join(p, n) for n in os.listdir(p))
            continue
        want = stat.S_IRUSR | (stat.S_IXUSR if stat.S_ISDIR(st.st_mode) else 0)
        if st.st_mode & want != want:
            modes.append((p, stat.S_IMODE(st.st_mode)))
            os.chmod(p, stat.S_IMODE(st.st_mode) | want)
        if stat.S_ISDIR(st.st_mode):
            stack.extend(os.path.join(p, n) for n in os.listdir(p))

def setmodes(modes):
    for p, m in sorted(modes, key=lambda pm: -pm[0].count("/")):
        os.chmod(p, m)

def writable(tree):
    # The agent's folders made writable to it, so what's in them can go.
    for root, dirs, files in os.walk(tree):
        for n in dirs:
            p = os.path.join(root, n)
            st = os.lstat(p)
            if mine(st) and not stat.S_ISLNK(st.st_mode) and st.st_mode & 0o700 != 0o700:
                os.chmod(p, stat.S_IMODE(st.st_mode) | 0o700)

def remove(p):
    st = os.lstat(p)
    if stat.S_ISDIR(st.st_mode):
        if mine(st):
            os.chmod(p, stat.S_IMODE(st.st_mode) | 0o700)
        writable(p)
        shutil.rmtree(p)
    else:
        os.unlink(p)

def mounted(trees):
    # A mount at or under a tree: a copy would leave out what's mounted, and a restore would empty it.
    with open("/proc/self/mountinfo", "rb") as f:
        points = [os.fsdecode(re.sub(rb"\\([0-7]{3})", lambda m: bytes([int(m.group(1), 8)]), l.split()[4])) for l in f if l.strip()]
    for t in trees:
        for m in points:
            if m == t or m.startswith(t + "/"):
                fail("%s is a mount: the snapshot copies no mounted folder of the agent's" % show(m))

def unattr(p):
    for n in os.listxattr(p, follow_symlinks=False):
        os.removexattr(p, n, follow_symlinks=False)

def snapshot():
    os.mkdir(stage, 0o700)
    os.mkdir(stage + "/tree", 0o700)
    trees, shared = [], []
    skip = {"/proc", "/sys", "/dev/mqueue", base}
    stack = ["/"]
    while stack:
        d = stack.pop()
        try:
            names = sorted(os.listdir(d))
        except PermissionError:
            if os.access(d, os.X_OK):
                fail("the agent can search a folder it can't list: " + show(d))
            continue
        for n in names:
            p = os.path.join(d, n)
            if p in skip:
                continue
            try:
                st = os.lstat(p)
            except OSError:
                continue
            if stat.S_ISCHR(st.st_mode) or stat.S_ISBLK(st.st_mode):
                continue
            if mine(st):
                parent = os.lstat(d)
                if parent.st_dev != st.st_dev:
                    fail("%s is a mount: the snapshot copies no mounted folder of the agent's" % show(p))
                trees.append(p)
                continue
            if stat.S_ISLNK(st.st_mode):
                continue
            if stat.S_ISDIR(st.st_mode):
                if os.access(p, os.W_OK):
                    shared.append(p)
                stack.append(p)
            elif os.access(p, os.W_OK):
                fail("the agent can write what isn't its own and the snapshot can't put back: " + show(p))
    for s in shared:
        st = os.lstat(s)
        if not st.st_mode & stat.S_ISVTX and any(not mine(os.lstat(os.path.join(s, n))) for n in os.listdir(s)):
            fail("%s is shared, not sticky, and holds entries that are not the agent's" % show(s))
    mounted(trees)
    modes = []
    for t in trees:
        readable(t, modes)
    save("modes.json", modes)
    save("trees.json", trees)
    save("shared.json", shared)
    for t in trees:
        os.makedirs(stage + "/tree" + os.path.dirname(t), 0o700, exist_ok=True)
        cp("--one-file-system", "--", t, stage + "/tree" + t)
    setmodes(modes)

def restore():
    trees, shared, modes = load("trees.json"), load("shared.json"), load("modes.json")
    mounted(trees)
    for s in shared:
        for n in os.listdir(s):
            p = os.path.join(s, n)
            if mine(os.lstat(p)):
                remove(p)
    for t in trees:
        c = stage + "/tree" + t
        cs = os.lstat(c)
        if not os.path.lexists(t):
            cp("--", c, t)
            continue
        ts = os.lstat(t)
        if stat.S_ISDIR(ts.st_mode) and stat.S_ISDIR(cs.st_mode):
            os.chmod(t, stat.S_IMODE(ts.st_mode) | 0o700)
            for n in os.listdir(t):
                remove(os.path.join(t, n))
            unattr(t)
            cp("--", c + "/.", t + "/")
        elif stat.S_ISREG(ts.st_mode) and stat.S_ISREG(cs.st_mode):
            os.chmod(t, stat.S_IMODE(ts.st_mode) | 0o600)
            unattr(t)
            cp("--", c, t)
        else:
            # Replaced by another kind of entry (a folder by a file or a link, say): the saved one goes back.
            remove(t)
            cp("--", c, t)
    setmodes(modes)

def ipc():
    if not os.path.exists("/usr/bin/ipcrm"):
        fail("ipcrm isn't in the image")
    subprocess.run(["/usr/bin/ipcrm", "--all"], env=env, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    for kind in ("shm", "sem", "msg"):
        try:
            with open("/proc/sysvipc/" + kind) as f:
                rows = [l.split() for l in f]
        except FileNotFoundError:
            continue
        col = rows[0].index("uid")
        if any(len(r) > col and r[col] == str(me) for r in rows[1:]):
            fail("the agent's System V %s objects are still there" % kind)
    if os.path.isdir("/dev/mqueue"):
        for n in os.listdir("/dev/mqueue"):
            p = "/dev/mqueue/" + n
            if mine(os.lstat(p)):
                os.unlink(p)

alone()
{"snapshot": snapshot, "restore": restore, "ipc": ipc}[verb]()
alone()
`

// SnapshotForGrading saves every place the agent's user can write in its environment
// (gradeWorker's snapshot), below GradeSnapshotDir, and locks it: the copy each grading command
// after the first starts from (RestoreForGrading). The agent's processes must be stopped first
// (Instance.KillProcesses); the copy step refuses to run beside one. The folder is locked even
// when the copy fails.
func SnapshotForGrading(ctx context.Context, in Instance) error {
	if err := gradeRoot(ctx, in, "making the grading snapshot's folder", gradeMakeScript); err != nil {
		return err
	}
	err := gradeAgent(ctx, in, "making the grading snapshot", "snapshot")
	if lerr := gradeRoot(ctx, in, "locking the grading snapshot", gradeLockScript); lerr != nil {
		return errors.Join(err, lerr)
	}
	return err
}

// RestoreForGrading puts every place SnapshotForGrading saved back as it was saved (gradeWorker's
// restore), unlocking the snapshot for that time only. The agent's processes must be stopped
// first: the restore refuses to run beside one. An error means the environment isn't as saved,
// or the snapshot isn't locked again.
func RestoreForGrading(ctx context.Context, in Instance) error {
	if err := gradeRoot(ctx, in, "unlocking the grading snapshot", gradeUnlockScript); err != nil {
		return err
	}
	err := gradeAgent(ctx, in, "restoring the grading snapshot", "restore")
	if lerr := gradeRoot(ctx, in, "locking the grading snapshot", gradeLockScript); lerr != nil {
		return errors.Join(err, lerr)
	}
	return err
}

// ClearAgentIPC removes the agent's System V IPC objects and POSIX message queues, and checks
// none is left (gradeWorker's ipc). The agent's processes must be stopped first.
func ClearAgentIPC(ctx context.Context, in Instance) error {
	return gradeAgent(ctx, in, "removing the agent's IPC objects", "ipc")
}

// gradeRoot runs script as root in in, by absolute path with the system's environment, with $1
// GradeSnapshotDir.
func gradeRoot(ctx context.Context, in Instance, what, script string) error {
	re, ok := in.(RootExecer)
	if !ok {
		return errors.New("sandbox: " + what + ": the backend can't run commands as root")
	}
	res, err := re.ExecRoot(ctx, []string{"/bin/sh", "-c", script, "sh", GradeSnapshotDir}, ExecOptions{Dir: "/", Env: SystemEnv()})
	return gradeResult(what, res, err)
}

// gradeArgv is gradeWorker's command line for verb.
func gradeArgv(verb string) []string {
	return []string{"/usr/bin/python3", "-I", "-S", "-c", gradeWorker, verb, GradeSnapshotDir}
}

// gradeAgent runs gradeWorker's verb as the agent's user in in, by absolute path with the
// system's environment.
func gradeAgent(ctx context.Context, in Instance, what, verb string) error {
	res, err := in.Exec(ctx, gradeArgv(verb), ExecOptions{Dir: "/", Env: SystemEnv()})
	return gradeResult(what, res, err)
}

func gradeResult(what string, res ExecResult, err error) error {
	if err != nil {
		return fmt.Errorf("sandbox: %s: %w", what, err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("sandbox: %s: exit %d: %s", what, res.ExitCode, lastLine(res.Stderr))
	}
	return nil
}

// lastLine is b's last non-empty line, at most 300 bytes: a failed step's reason.
func lastLine(b []byte) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	s := strings.TrimSpace(lines[len(lines)-1])
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}
