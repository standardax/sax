package modal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	modal "github.com/modal-labs/modal-client/go"
	"github.com/standardax/sax/internal/sandbox"
)

// execFn starts a command in one container of a sandbox: main's Sandbox.Exec, or a sidecar's.
type execFn func(ctx context.Context, argv []string, p *modal.SandboxExecParams) (*modal.ContainerProcess, error)

func mainExec(sb *modal.Sandbox) execFn {
	return func(ctx context.Context, argv []string, p *modal.SandboxExecParams) (*modal.ContainerProcess, error) {
		return sb.Exec(ctx, argv, p)
	}
}

func sidecarExec(sc *modal.SidecarContainer) execFn {
	return func(ctx context.Context, argv []string, p *modal.SandboxExecParams) (*modal.ContainerProcess, error) {
		var sp *modal.SidecarExecParams
		if p != nil {
			v := modal.SidecarExecParams(*p)
			sp = &v
		}
		return sc.Exec(ctx, argv, sp)
	}
}

// StdinChunk is the largest write to an exec's stdin: Modal fails writes over about 20 MiB, and
// 4–16 MiB ones are the fastest (8–10 MB/s).
const StdinChunk = 8 << 20

// writeChunked copies r to w in writes of at most StdinChunk bytes, never through r's WriteTo or
// w's ReadFrom (which would make one write of everything).
func writeChunked(w io.Writer, r io.Reader) (int64, error) {
	buf := make([]byte, StdinChunk)
	var n int64
	for {
		k, rerr := io.ReadFull(r, buf)
		if k > 0 {
			wk, werr := w.Write(buf[:k])
			n += int64(wk)
			if werr != nil {
				return n, werr
			}
		}
		switch {
		case rerr == nil:
		case errors.Is(rerr, io.EOF), errors.Is(rerr, io.ErrUnexpectedEOF):
			return n, nil
		default:
			return n, rerr
		}
	}
}

// writeStream copies an interactive stdin (a session's) to w as it arrives, each read written
// at once.
func writeStream(w io.Writer, r io.Reader) error {
	buf := make([]byte, 64<<10)
	for {
		k, rerr := r.Read(buf)
		if k > 0 {
			if _, err := w.Write(buf[:k]); err != nil {
				return err
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}

// guarded is a writer that drops what comes after close: an Exec whose context ended returns
// while the remote process may still write.
type guarded struct {
	mu     sync.Mutex
	w      io.Writer
	closed bool
}

func (g *guarded) Write(p []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return len(p), nil
	}
	return g.w.Write(p)
}

func (g *guarded) close() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
}

// proc is one command to run through an execFn.
type proc struct {
	argv    []string
	env     map[string]string
	dir     string
	timeout time.Duration // Modal's own limit on the command (0: none)
	stdin   io.Reader     // copied in chunks, then closed (nil: closed at once)
	stream  bool          // stdin is a session's: written as it's read
	stdout  io.Writer     // receives stdout as it comes (nil: ExecResult.Stdout)
}

// maxStderr is the most of a command's stderr an error quotes.
const maxStderr = 300

// stderrOf is res's stderr for an error message: trimmed, at most maxStderr bytes of it.
func stderrOf(res sandbox.ExecResult) string { return clip(string(res.Stderr), maxStderr) }

// clip is s trimmed and cut to at most n bytes (on a character boundary), marked when cut.
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// waitProc waits for a command's exit code: cp.Wait, which tests replace.
var waitProc = func(ctx context.Context, cp *modal.ContainerProcess) (int, error) { return cp.Wait(ctx, nil) }

// run runs p: a non-zero exit is ExitCode, not an error; the error is for failing to run it at
// all, and for ctx ending (the remote process then lives on until it ends, as with Docker).
func run(ctx context.Context, ex execFn, p proc) (sandbox.ExecResult, error) {
	if len(p.argv) == 0 {
		return sandbox.ExecResult{}, errors.New("modal: empty argv")
	}
	params := &modal.SandboxExecParams{Workdir: p.dir, Timeout: p.timeout, Env: p.env}
	cp, err := ex(ctx, p.argv, params)
	if err != nil {
		return sandbox.ExecResult{}, fmt.Errorf("modal: exec: %w", err)
	}
	// Capped as Docker's are (sandbox.ExecOutputCap): the agent's code writes them.
	var stdout, stderr sandbox.CapBuffer
	out := &guarded{w: &stdout}
	if p.stdout != nil {
		out.w = p.stdout
	}
	errw := &guarded{w: &stderr}
	streams := make(chan struct{})
	var wg sync.WaitGroup
	var outErr, errErr error
	wg.Add(2)
	go func() { defer wg.Done(); _, outErr = io.Copy(out, cp.Stdout) }()
	go func() { defer wg.Done(); _, errErr = io.Copy(errw, cp.Stderr) }()
	go func() { wg.Wait(); close(streams) }()
	var closeOnce sync.Once
	var closeErr error
	closeStdin := func() error {
		closeOnce.Do(func() { closeErr = cp.Stdin.Close() })
		return closeErr
	}
	stdinErr := make(chan error, 1)
	go func() {
		var err error
		switch {
		case p.stdin == nil:
		case p.stream:
			err = writeStream(cp.Stdin, p.stdin)
		default:
			_, err = writeChunked(cp.Stdin, p.stdin)
		}
		if cerr := closeStdin(); err == nil {
			err = cerr
		}
		stdinErr <- err
	}()
	finish := func() {
		out.close()
		errw.close()
	}
	select {
	case <-streams:
	case <-ctx.Done():
		// The command's stdin ends with the call (a session's server sees EOF, as when Docker's
		// CLI is killed); the command itself lives until it ends, Kill or Stop.
		_ = closeStdin()
		finish()
		return sandbox.ExecResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes(), Truncated: stdout.Truncated() || stderr.Truncated()}, ctx.Err()
	}
	code, werr := waitProc(ctx, cp)
	finish()
	res := sandbox.ExecResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes(), ExitCode: code, Truncated: stdout.Truncated() || stderr.Truncated()}
	if werr != nil {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		return res, fmt.Errorf("modal: exec: %w", werr)
	}
	// A stream cut short is output lost, whatever the exit: never a whole result.
	if outErr != nil {
		return res, fmt.Errorf("modal: exec: reading stdout: %w", outErr)
	}
	if errErr != nil {
		return res, fmt.Errorf("modal: exec: reading stderr: %w", errErr)
	}
	select {
	case err := <-stdinErr:
		// A command that exits without reading all its stdin is its own business, as with
		// docker exec; a write that failed while it still ran (a session's input included) is
		// the transport's.
		if err != nil && code == 0 && p.stdin != nil {
			return res, fmt.Errorf("modal: writing stdin: %w", err)
		}
	default:
		// A session's stdin still open when its command ended: the caller's to close.
	}
	return res, nil
}

// envUnset is Modal's own variables, which every exec in a container inherits and a Docker
// container doesn't have: taken out of the agent's environment (dropTo), with every MODAL_*
// variable the container shows.
var envUnset = []string{"MODAL_CONTAINER_ARGUMENTS_PATH", "MODAL_IMAGE_ID", "MODAL_REGION", "MODAL_SANDBOX_ID",
	"MODAL_TASK_ID", "MODAL_CLOUD_PROVIDER", "MODAL_IDENTITY_TOKEN", "PIP_NO_CACHE_DIR", "PYTHONHASHSEED", "TERM",
	"UV_BREAK_SYSTEM_PACKAGES", "PYTHONPATH", "SSL_CERT_DIR", "PIP_DEFAULT_TIMEOUT", "PIP_ROOT_USER_ACTION",
	"SOURCE_DATE_EPOCH"}

// unsetList is envUnset plus every MODAL_ name in env (a container's `env` output), sorted.
func unsetList(env string) []string {
	seen := map[string]bool{}
	for _, n := range envUnset {
		seen[n] = true
	}
	for _, line := range strings.Split(env, "\n") {
		if k, _, ok := strings.Cut(line, "="); ok && strings.HasPrefix(k, "MODAL_") && validName(k) {
			seen[k] = true
		}
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func validName(k string) bool {
	if k == "" {
		return false
	}
	for i, c := range k {
		if !(c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || i > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// The privilege drop's own programs, by absolute path: they run as root, before the drop, so
// they're never looked up through a PATH (the case's names folders the agent writes to).
const (
	setprivPath = "/usr/bin/setpriv"
	envPath     = "/usr/bin/env"
	shPath      = "/bin/sh"
)

// privPath is the PATH of the backend's own commands run as root (rootSh): system folders only,
// never the image's or the case's.
const privPath = sandbox.SystemPath

// rootSh is script run by /bin/sh as root, with args as its $1…, PATH privPath and nothing of
// the case's environment: the backend's own commands (reading the environment, tar, the CA).
func rootSh(script string, args ...string) proc {
	return proc{argv: append([]string{shPath, "-c", script, "sh"}, args...), env: sandbox.SystemEnv()}
}

// dropTo is argv run by setpriv with flags, then by env as the dropped user: unset's variables
// taken out, env's set. Nothing of the case's reaches a process that runs before the drop: the
// exec's own environment carries none of it (env is set by /usr/bin/env, after setpriv), and
// setpriv and env are named by absolute path, so neither the case's PATH nor its LD_* variables
// choose or change what runs as root. argv[0] is then found through env's PATH, as the user.
func dropTo(flags, unset []string, env map[string]string, argv []string) ([]string, error) {
	if len(argv) == 0 {
		return nil, errors.New("modal: empty argv")
	}
	// env would read either as one of its own arguments, not the command.
	if argv[0] == "-" || strings.Contains(argv[0], "=") {
		return nil, fmt.Errorf("modal: can't run %q: a command named - or with = in its name", argv[0])
	}
	out := append([]string{setprivPath}, flags...)
	out = append(out, "--", envPath)
	for _, n := range unset {
		out = append(out, "-u", n)
	}
	out = append(out, "--")
	keys := make([]string, 0, len(env))
	for k := range env {
		if !validEnvName(k) {
			return nil, fmt.Errorf("modal: bad variable name %q", k)
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.ContainsRune(env[k], 0) {
			return nil, fmt.Errorf("modal: the variable %s holds a NUL byte", k)
		}
		out = append(out, k+"="+env[k])
	}
	return append(out, argv...), nil
}

// validEnvName is a name env can set: not empty, no = and no NUL.
func validEnvName(k string) bool { return k != "" && !strings.ContainsAny(k, "=\x00") }

// asUser is argv run as user (its own groups) with env, with no capabilities, none to gain back
// (no_new_privs: a setuid binary can't), and unset (Modal's variables) taken out.
func asUser(user string, unset []string, env map[string]string, argv []string) ([]string, error) {
	return dropTo([]string{"--reuid=" + user, "--regid=" + user, "--init-groups", "--no-new-privs", "--bounding-set=-all"}, unset, env, argv)
}

// asRoot is argv run as root with every capability dropped, as Docker's ExecRoot runs it: files
// it makes are root's, and it can't override the agent's permissions.
func asRoot(unset []string, env map[string]string, argv []string) ([]string, error) {
	return dropTo([]string{"--no-new-privs", "--bounding-set=-all", "--inh-caps=-all"}, unset, env, argv)
}

// merge is base overlaid with over.
func merge(base, over map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(over))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}
