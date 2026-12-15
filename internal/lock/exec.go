package lock

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Exec is locks a command of the operator's holds: exec:///abs/path/to/hook. A hosted service
// that runs sax on many machines implements the hook against its own lock service; sax passes it
// nothing secret and keeps no state of its own. The protocol (docs/extend/storage.md, "A lock
// hook"):
//
//   - Acquire starts `<hook> acquire <name>...` (the names sorted, without repeats), its stdin a
//     pipe, in a process group of its own, with only PATH, HOME, TMPDIR and the SAX_LOCK_*
//     variables of sax's environment (never a key a run reads).
//   - The hook prints a line `held` once it holds every name. Until then sax waits, and when its
//     context ends it kills the hook's group: Acquire fails and nothing is held. A hook that exits,
//     or prints anything else, before `held` fails Acquire: a hook that can't be reached never
//     lets a run go ahead.
//   - While the names are held, a line `lost <name>` or the hook exiting means a lock is lost: the
//     run holding it is stopped (Losable).
//   - Release closes the hook's stdin; the hook releases every name and exits. sax waits for it
//     ReleaseWait (30 s), then kills its group. sax ending in any way closes the stdin too, so the
//     hook must release on end of input. A machine that vanishes takes the hook with it: the
//     hook's own service must expire what a silent holder holds.
type Exec struct {
	// Path is the hook: an absolute path to a regular, executable file no other user may write.
	Path string
	// ReleaseWait is how long Release waits for the hook to exit before killing it (0 for 30 s).
	ReleaseWait time.Duration
}

// An exec hook's locks can be lost while held (its service's lease expired).
var _ Losable = (*Exec)(nil)

// openExec opens exec:///abs/path: the path must name a hook Exec may run.
func openExec(spec string) (Locker, error) {
	path, ok := strings.CutPrefix(spec, "exec://")
	if !ok || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?# \t") || strings.ContainsFunc(path, unicode.IsControl) {
		return nil, fmt.Errorf("locks %q: give exec:///absolute/path/to/hook (no arguments)", spec)
	}
	if path != filepath.Clean(path) {
		return nil, fmt.Errorf("locks %q: the hook's path isn't clean", spec)
	}
	if err := hookFile(path); err != nil {
		return nil, fmt.Errorf("locks %q: %w", spec, err)
	}
	return &Exec{Path: path}, nil
}

// hookFile refuses a hook that isn't a regular executable file, or that another user may write
// (they could make it say `held` for names it never took).
func hookFile(path string) error {
	fi, err := os.Stat(path)
	switch {
	case err != nil:
		return fmt.Errorf("the lock hook: %w", err)
	case !fi.Mode().IsRegular():
		return errors.New("the lock hook isn't a regular file")
	case fi.Mode().Perm()&0o111 == 0:
		return errors.New("the lock hook isn't executable")
	case fi.Mode().Perm()&0o022 != 0:
		return errors.New("the lock hook is writable by others")
	}
	if err := ownedFile(path, fi); err != nil {
		return err
	}
	// Its folder too: another user who may write there could put another hook in its place.
	if di, err := os.Stat(filepath.Dir(path)); err != nil || di.Mode().Perm()&0o022 != 0 && di.Mode()&os.ModeSticky == 0 {
		return errors.New("the lock hook's folder is writable by others")
	}
	return nil
}

// Acquire takes every name through the hook (AcquireLosable, a loss unreported).
func (e *Exec) Acquire(ctx context.Context, names []string) (func(), error) {
	return e.AcquireLosable(ctx, names, nil)
}

// AcquireLosable starts the hook for names and waits for its `held`; lost is told of the first
// lock the hook loses before release.
func (e *Exec) AcquireLosable(ctx context.Context, names []string, lost func(name string)) (func(), error) {
	if len(names) == 0 {
		return func() {}, nil
	}
	ns := slices.Compact(slices.Sorted(slices.Values(names)))
	for _, n := range ns {
		if n == "" || strings.HasPrefix(n, "-") || strings.ContainsFunc(n, unicode.IsControl) || len(n) > 200 {
			return nil, fmt.Errorf("Exclusive %q: a lock hook takes names of up to 200 characters, not starting with '-', with no control character", n)
		}
	}
	if err := hookFile(e.Path); err != nil { // as it is now, not as it was when opened
		return nil, err
	}
	h, err := startHook(e.Path, ns)
	if err != nil {
		return nil, err
	}
	what := "Exclusive " + strings.Join(quoteAll(ns), ", ")
	select {
	case l, ok := <-h.lines:
		switch {
		case ok && l == "held":
		case ok:
			h.stop()
			return nil, fmt.Errorf("%s: the lock hook answered %q, not held", what, clip(l))
		default:
			h.stop()
			return nil, fmt.Errorf("%s: the lock hook ended without holding them (%v)%s", what, h.waitErr, h.stderr.firstLine())
		}
	case <-h.done:
		// It exited, so it holds nothing; but a line it printed before exiting may not have been
		// read yet (its exit can be seen first). Read it, so the error gives its answer: until its
		// stdout ends, or a second (something it started may hold the pipe open).
		select {
		case l, ok := <-h.lines:
			if ok && l != "held" {
				h.stop()
				return nil, fmt.Errorf("%s: the lock hook answered %q, not held", what, clip(l))
			}
		case <-time.After(exitedLineWait):
		}
		h.stop()
		return nil, fmt.Errorf("%s: the lock hook ended without holding them (%v)%s", what, h.waitErr, h.stderr.firstLine())
	case <-ctx.Done():
		h.stop()
		return nil, fmt.Errorf("waiting for %s: %w", what, ctx.Err())
	}
	// lost runs under mu, so release (which takes mu first) never returns while it runs, as
	// Losable promises; like every Losable's, it must not block (the runner's cancels the run).
	var mu sync.Mutex
	releasing, told := false, false
	tell := func(name string) {
		mu.Lock()
		defer mu.Unlock()
		if releasing || told {
			return
		}
		told = true
		if lost != nil {
			lost(name)
		}
	}
	stopWatch := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		for {
			select {
			case l, ok := <-h.lines:
				n, isLost := strings.CutPrefix(l, "lost ")
				switch {
				case ok && isLost && slices.Contains(ns, n):
					tell(n)
				case ok:
					tell(ns[0]) // a line the protocol doesn't have: the names can't be trusted held
				default:
					tell(ns[0]) // its output ended (or couldn't be read): nothing holds the names now
					return
				}
			case <-h.done:
				tell(ns[0]) // the hook ended while holding
				return
			case <-stopWatch:
				return
			}
		}
	}()
	wait := e.ReleaseWait
	if wait <= 0 {
		wait = 30 * time.Second
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			mu.Lock()
			releasing = true
			mu.Unlock()
			close(stopWatch)
			<-watched
			h.stdin.Close()
			select {
			case <-h.done:
			case <-time.After(wait):
			}
			h.stop()
		})
	}
	return release, nil
}

// exitedLineWait is how long Acquire waits, once the hook has exited before `held`, for a line it
// printed and the reader hasn't delivered yet.
const exitedLineWait = time.Second

// linesAfterExit holds each line back until the hook has exited: false but in tests, which use it
// to see the hook's exit before its line.
var linesAfterExit bool

// hook is a running lock hook: its stdout's lines, its stdin, and its end.
type hook struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	out     *os.File // the read end of its stdout
	lines   chan string
	stderr  *capped
	done    chan struct{} // closed once the hook itself has exited (waitErr set)
	waitErr error
	quit    chan struct{} // closed by stop: nothing reads lines any more
	errDone chan struct{} // closed once its stderr is read to the end
	stopped sync.Once
}

// startHook starts `<path> acquire <names>...`. Its stdout and stderr are pipes of sax's own
// rather than exec's copies, so its exit is seen even when something it started keeps them open.
func startHook(path string, ns []string) (*hook, error) {
	cmd := exec.Command(path, append([]string{"acquire"}, ns...)...)
	cmd.Env = hookEnv(os.Environ())
	cmd.Dir = "/"
	setGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = outW, errW
	err = cmd.Start()
	outW.Close()
	errW.Close()
	if err != nil {
		outR.Close()
		errR.Close()
		return nil, fmt.Errorf("the lock hook didn't start: %w", err)
	}
	h := &hook{cmd: cmd, stdin: stdin, out: outR, lines: make(chan string, 16), stderr: &capped{max: 4 << 10}, done: make(chan struct{}), quit: make(chan struct{}), errDone: make(chan struct{})}
	go func() {
		defer close(h.lines)
		send := func(l string) bool {
			if linesAfterExit {
				<-h.done
			}
			select {
			case h.lines <- l:
				return true
			case <-h.quit:
				return false
			}
		}
		r := bufio.NewReaderSize(outR, 4096)
		for {
			l, err := r.ReadSlice('\n')
			if errors.Is(err, bufio.ErrBufferFull) {
				send("\x00a line too long") // never a protocol line: read as one it doesn't have
				return
			}
			if len(l) > 0 && err == nil && !send(strings.TrimSpace(string(l))) {
				return
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		_, _ = io.Copy(h.stderr, errR)
		errR.Close()
		close(h.errDone)
	}()
	go func() {
		h.waitErr = cmd.Wait()
		close(h.done)
	}()
	return h, nil
}

// stop ends the hook: its stdin closed, SIGTERM to its process group, SIGKILL two seconds later
// if it hasn't exited, then SIGKILL to whatever of its group is left, and its stdout closed.
func (h *hook) stop() {
	h.stopped.Do(func() { close(h.quit) })
	h.stdin.Close()
	select {
	case <-h.done:
	default:
		termGroup(h.cmd)
		select {
		case <-h.done:
		case <-time.After(2 * time.Second):
			killGroup(h.cmd)
			<-h.done
		}
	}
	killGroup(h.cmd) // what it started and left behind
	select {         // its last words, for the error (what it left may hold stderr open: not for long)
	case <-h.errDone:
	case <-time.After(time.Second):
	}
	h.out.Close()
}

// hookEnv is what of env the hook gets: PATH, HOME, TMPDIR and SAX_LOCK_* (its own settings).
func hookEnv(env []string) []string {
	var out []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if k == "PATH" || k == "HOME" || k == "TMPDIR" || strings.HasPrefix(k, "SAX_LOCK_") {
			out = append(out, kv)
		}
	}
	return out
}

func quoteAll(ns []string) []string {
	out := make([]string, len(ns))
	for i, n := range ns {
		out[i] = fmt.Sprintf("%q", n)
	}
	return out
}

// clip is a hook's line as an error shows it: printable, at most 200 characters.
func clip(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 200 {
		s = string(r[:199]) + "…"
	}
	return s
}

// capped keeps the first max bytes written to it.
type capped struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := c.max - len(c.b); room > 0 {
		c.b = append(c.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// firstLine is ": <the hook's first stderr line>", or "" when it wrote none.
func (c *capped) firstLine() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	l, _, _ := strings.Cut(strings.TrimSpace(string(c.b)), "\n")
	if l == "" {
		return ""
	}
	return ": " + clip(l)
}
