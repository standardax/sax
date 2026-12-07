package modal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	modal "github.com/modal-labs/modal-client/go"
	"github.com/standardax/sax/internal/proxyenv"
	"github.com/standardax/sax/internal/sandbox"
)

// Paths in the proxy's sidecar.
const (
	proxyName   = "proxy"             // the sidecar's name: main reaches the proxy as proxy:<port>
	proxyBinary = "/sax/sax-proxy"    // the binary, copied in before the proxy starts
	proxyGo     = "/sax/.go"          // made once the binary and the mounts are in: the proxy starts
	proxyLog    = "/sax/proxy.log"    // the proxy's output (root's folder: the proxy only writes it)
	proxyPID    = "/sax/proxy.pid"    // the proxy's process, for StopProxy
	proxyStop   = "/sax/.stopping"    // made by StopProxy: the sidecar stays up once the proxy exits
	stopGrace   = 10 * time.Second    // Stop's grace for the proxy, when StopProxy hasn't run
	proxyOut    = sandbox.ProxyOutDir // the proxy's out_dir (the runner's config names it)
	proxyUID    = 65534               // nobody: the proxy runs unprivileged in its sidecar
	agentUser   = "agent"             // the harness images' user
	startWait   = 3 * time.Minute     // the default wait for the proxy's CA (Modal pulls the image)
	stopWait    = 2 * time.Minute     // the longest Stop spends saving the proxy's files
	maxProxyOut = int64(512 << 20)    // the most ReadProxyFile reads of one file
)

// proxyStart is the proxy sidecar's command: it waits for the binary (and the proxy mounts),
// then runs the proxy as nobody, with no capabilities and none to gain, its config read from
// the environment (internal/proxyenv), which only this sidecar has. Its output goes to proxyLog,
// whose tail a failed start reports. sh stays the sidecar's first process, waiting for the proxy:
// a proxy StopProxy stopped leaves the sidecar up, its files readable until Stop; one that exits
// by itself ends the sidecar with its code.
var proxyStart = []string{shPath, "-c", "while [ ! -e " + proxyGo + " ]; do sleep 0.1; done; " +
	"mkdir -p " + proxyOut + " && chown " + strconv.Itoa(proxyUID) + ":" + strconv.Itoa(proxyUID) + " " + proxyOut + " || exit 1; " +
	setprivPath + " --reuid=" + strconv.Itoa(proxyUID) + " --regid=" + strconv.Itoa(proxyUID) + " --clear-groups --no-new-privs --bounding-set=-all -- " +
	proxyBinary + " -config-env >>" + proxyLog + " 2>&1 & echo $! > " + proxyPID + "; wait $!; c=$?; " +
	"[ -e " + proxyStop + " ] && exec sleep infinity; exit $c"}

// stopProxyScript, run as root in the proxy's sidecar with the pid file, the stopping flag and
// the grace in tenths of a second, sends the proxy SIGTERM (its graceful shutdown waits for the
// requests in flight), waits up to the grace for it to exit, then kills it.
const stopProxyScript = `touch "$2"; p=$(cat "$1" 2>/dev/null); [ -n "$p" ] || exit 0
kill -TERM "$p" 2>/dev/null || exit 0
i=0; while kill -0 "$p" 2>/dev/null; do
  if [ "$i" -ge "$3" ]; then kill -KILL "$p" 2>/dev/null; exit 0; fi
  sleep 0.1; i=$((i+1))
done`

// StopProxy stops the proxy gracefully (SIGTERM, then up to grace for its requests in flight),
// leaving its files readable until Stop (sandbox.Instance). Stopping a stopped proxy does
// nothing.
func (in *instance) StopProxy(ctx context.Context, grace time.Duration) error {
	if in.proxy == nil {
		return nil
	}
	tenths := strconv.FormatInt(int64(max(grace, 0)/(100*time.Millisecond)), 10)
	res, err := run(ctx, sidecarExec(in.proxy), rootSh(stopProxyScript, proxyPID, proxyStop, tenths))
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, stderrOf(res))
	}
	if err != nil {
		return fmt.Errorf("modal: stopping the proxy: %w", err)
	}
	return nil
}

// proxyLogTail is the last lines of the proxy's output, for a failed start's error ("" when it
// can't be read). Tests replace it.
var proxyLogTail = func(ctx context.Context, in *instance) string {
	if in.proxy == nil {
		return ""
	}
	tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	var out bytes.Buffer
	res, err := run(tctx, sidecarExec(in.proxy), proc{argv: []string{"tail", "-n", "20", proxyLog}, stdout: &limitWriter{w: &out, n: 16 << 10}})
	if err != nil || res.ExitCode != 0 {
		return ""
	}
	return strings.TrimSpace(out.String())
}

// proxyGoArgv makes the proxy's binary runnable, hands the writable mounts rw to the proxy's user
// and lets it start. The mounts are the script's arguments, never part of its text.
func proxyGoArgv(rw []string) []string {
	script := "set -e; chmod 0755 " + proxyBinary + `; if [ "$#" -gt 0 ]; then chown -R ` +
		strconv.Itoa(proxyUID) + ":" + strconv.Itoa(proxyUID) + ` -- "$@"; fi; touch ` + proxyGo
	return append([]string{"sh", "-c", script, "sh"}, rw...)
}

// instance is one run's sandbox: its main container (the agent's) and the proxy's sidecar.
type instance struct {
	s        settings
	spec     sandbox.Spec
	sb       *modal.Sandbox
	proxy    *modal.SidecarContainer
	group    *group // the run's sidecars, when Start joined them: their Stop ends the sandbox
	port     string
	unset    []string // Modal's variables, taken out of every exec in main
	uid, gid int      // the agent's ids
	outDir   string   // RunDir/proxy/out: the CA, and the proxy's files once Stop saved them
	skipped  atomic.Int64

	stopMu  sync.Mutex // held through Stop: a second Stop waits for the first, then does nothing
	mu      sync.Mutex // stopped
	stopped bool       // Stop saved the proxy's files: ReadProxyFile reads the run folder
	saveErr error      // why Stop couldn't save them all, if it couldn't
	torn    bool       // Stop's teardown finished; until it does, each Stop tries it again
}

// Start starts the run's sandbox (or joins the one its sidecars started), launches the proxy in
// a sidecar from s.ProxyConfig, copies the agent's files in, installs the CA, and self-tests the
// agent's egress. On any error, what it started is stopped.
func (Backend) Start(ctx context.Context, s sandbox.Spec) (_ sandbox.Instance, err error) {
	if s.RunDir == "" || s.Image == "" || s.Workspace == "" || s.Home == "" {
		return nil, errors.New("modal: RunDir, Image, Workspace and Home are required")
	}
	set, err := readSettings()
	if err != nil {
		return nil, err
	}
	port, err := sandbox.ProxyPort(s.ProxyConfig)
	if err != nil {
		return nil, err
	}
	// Stop and ReadProxyFile read the proxy's files from ProxyOutDir: a config writing elsewhere
	// would leave the run with none.
	if err := sandbox.CheckOutDir(s.ProxyConfig); err != nil {
		return nil, err
	}
	// The config holds real values: it goes to the proxy's sidecar in its environment, in Modal's
	// create request, and nowhere on the host's disk. The proxy has no transparent side here: Modal
	// mounts main's /etc/resolv.conf read-only, so the agent's resolver can't point at it.
	pcfg, err := sandbox.OpaqueConfig(s.ProxyConfig)
	if err != nil {
		return nil, err
	}
	penv, err := proxyenv.Encode(pcfg)
	if err != nil {
		return nil, fmt.Errorf("modal: %w", err)
	}
	for _, d := range []*string{&s.RunDir, &s.Workspace, &s.Home} {
		if *d, err = filepath.Abs(*d); err != nil {
			return nil, err
		}
	}
	for _, d := range []string{s.Workspace, s.Home} {
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			return nil, fmt.Errorf("modal: %s is not a directory", d)
		}
	}
	if err := sandbox.CheckProxyMounts(s.ProxyMounts); err != nil {
		return nil, err
	}
	outDir := filepath.Join(s.RunDir, "proxy", "out")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return nil, fmt.Errorf("modal: %w", err)
	}
	caPath := filepath.Join(outDir, "ca.pem")
	if _, err := os.Stat(caPath); err == nil {
		return nil, fmt.Errorf("modal: %s already exists (reused RunDir?)", caPath)
	}
	proxyBin := s.ProxyBinary
	if proxyBin == "" {
		if proxyBin, err = buildAMD64(ctx, s.BuildDir, "sax-proxy"); err != nil {
			return nil, err
		}
	} else if err := checkAMD64(proxyBin); err != nil {
		return nil, err
	}
	tap := ""
	if s.MCPTap {
		if tap, err = buildAMD64(ctx, s.BuildDir, "sax-mcp-tap"); err != nil {
			return nil, err
		}
	}
	proxyImage := s.ProxyImage
	if proxyImage == "" {
		proxyImage = sandbox.DefaultProxyImage
	}

	// Modal and both images first: nothing is created (or billed) before they resolve.
	mc, app, err := connectModal(ctx, set)
	if err != nil {
		return nil, err
	}
	pimg, err := buildImage(ctx, mc, app, proxyImage, set.registry)
	if err != nil {
		return nil, err
	}
	in := &instance{s: set, spec: s, port: port, outDir: outDir}
	defer func() {
		if err != nil {
			if serr := in.Stop(ctx); serr != nil {
				err = fmt.Errorf("%w (and cleanup failed: %v)", err, serr)
			}
		}
	}()
	if s.Sidecars != nil {
		g, ok := s.Sidecars.(*group)
		if !ok {
			return nil, errors.New("modal: the sidecars weren't started by the modal backend")
		}
		if g.image != s.Image {
			return nil, fmt.Errorf("modal: the sidecars' sandbox runs %s, not %s", g.image, s.Image)
		}
		in.group, in.sb = g, g.sb
	} else if in.sb, err = createMainSandbox(ctx, set, s.Image, false, sandboxTimeout(set.timeout, s.Deadline), s.Resources); err != nil {
		return nil, err
	}
	// The proxy's sidecar keeps its own egress (the agent fetches docs and packages through it);
	// the proxy's guards and scopes decide what goes.
	if in.proxy, err = in.sb.ExperimentalSidecars.Create(ctx, proxyName, pimg, &modal.SidecarCreateParams{
		Command: proxyStart,
		Env:     penv,
	}); err != nil {
		return nil, fmt.Errorf("modal: starting the proxy's sidecar: %w", err)
	}
	px := sidecarExec(in.proxy)
	if err := copyIn(ctx, px, proxyBin, proxyBinary, sandbox.OwnedByRoot, 0, 0); err != nil {
		return nil, err
	}
	var rw []string
	for _, m := range s.ProxyMounts {
		if err := copyIn(ctx, px, m.Host, m.Container, sandbox.OwnedByRoot, 0, 0); err != nil {
			return nil, err
		}
		if !m.ReadOnly {
			rw = append(rw, m.Container)
		}
	}
	if res, err := run(ctx, px, proc{argv: proxyGoArgv(rw)}); err != nil || res.ExitCode != 0 {
		return nil, fmt.Errorf("modal: starting the proxy: exit %d %v: %s", res.ExitCode, err, stderrOf(res))
	}
	timeout := s.StartTimeout
	if timeout == 0 {
		timeout = startWait
	}
	ca, err := in.waitForCA(ctx, timeout)
	if err != nil {
		return nil, err
	}
	if err := writeCA(caPath, ca); err != nil {
		return nil, err
	}

	// Main: Modal's variables (the names this container shows), the agent's ids, its files, the
	// CA, and the self-test.
	mx := mainExec(in.sb)
	env, err := run(ctx, mx, rootSh("exec env"))
	if err != nil || env.ExitCode != 0 {
		return nil, fmt.Errorf("modal: reading the agent container's environment: exit %d %v", env.ExitCode, err)
	}
	in.unset = unsetList(string(env.Stdout))
	ids, err := run(ctx, mx, rootSh(`id -u "$1" && id -g "$1"`, agentUser))
	if err == nil && ids.ExitCode == 0 {
		_, err = fmt.Sscan(string(ids.Stdout), &in.uid, &in.gid)
	} else if err == nil {
		err = fmt.Errorf("exit %d: %s", ids.ExitCode, stderrOf(ids))
	}
	if err != nil {
		return nil, fmt.Errorf("modal: the image %s has no user %s: %v", s.Image, agentUser, err)
	}
	if err := copyIn(ctx, mx, s.Workspace, sandbox.AgentWork, sandbox.OwnedByAgent, in.uid, in.gid); err != nil {
		return nil, err
	}
	if err := copyIn(ctx, mx, s.Home, sandbox.AgentHome, sandbox.OwnedByAgent, in.uid, in.gid); err != nil {
		return nil, err
	}
	for _, m := range s.Mounts {
		own := sandbox.OwnedByAgent
		if m.ReadOnly {
			own = sandbox.OwnedByRoot
		}
		if err := copyIn(ctx, mx, m.Host, m.Container, own, in.uid, in.gid); err != nil {
			return nil, err
		}
	}
	if tap != "" {
		if err := copyIn(ctx, mx, tap, sandbox.MCPTapPath, sandbox.ExecOnly, 0, 0); err != nil {
			return nil, err
		}
	}
	install := rootSh(sandbox.InstallCA)
	install.stdin = bytes.NewReader(ca)
	if res, err := run(ctx, mx, install); err != nil || res.ExitCode != 0 {
		return nil, fmt.Errorf("modal: installing the CA: exit %d %v: %s", res.ExitCode, err, stderrOf(res))
	}
	if err := in.importNSS(ctx); err != nil {
		return nil, err
	}
	if err := in.selfTest(ctx); err != nil {
		return nil, err
	}
	return in, nil
}

// waitForCA waits for the proxy to write its CA, failing early if its sidecar exits.
func (in *instance) waitForCA(ctx context.Context, timeout time.Duration) ([]byte, error) {
	deadline := time.Now().Add(timeout)
	var last error // the last read that failed other than for want of the file
	for i := 0; ; i++ {
		b, err := in.readProxy(ctx, "ca.pem")
		if err == nil && bytes.Contains(b, []byte("-----END CERTIFICATE-----")) {
			return b, nil
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			last = err
		}
		if i%5 == 4 {
			if code, err := in.proxy.Poll(ctx, nil); err == nil && code != nil {
				return nil, withTail(withLast(fmt.Errorf("modal: the proxy exited (code %d) before writing ca.pem", *code), last), proxyLogTail(ctx, in))
			}
		}
		if time.Now().After(deadline) {
			return nil, withTail(withLast(fmt.Errorf("modal: the proxy didn't write ca.pem within %s", timeout), last), proxyLogTail(ctx, in))
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// withTail is err, with the proxy's last output when there is some.
func withTail(err error, tail string) error {
	if tail == "" {
		return err
	}
	return fmt.Errorf("%w; the proxy's output ends: %s", err, tail)
}

// withLast is err, with the last failed read when there was one.
func withLast(err, last error) error {
	if last == nil {
		return err
	}
	return fmt.Errorf("%w (last read: %v)", err, last)
}

// readProxy reads one of the proxy's files in its sidecar (fs.ErrNotExist before it's written).
func (in *instance) readProxy(ctx context.Context, name string) ([]byte, error) {
	if in.proxy == nil {
		return nil, fs.ErrNotExist
	}
	var out bytes.Buffer
	lw := &limitWriter{w: &out, n: maxProxyOut}
	res, err := run(ctx, sidecarExec(in.proxy), proc{
		argv:   []string{"sh", "-c", `[ -f "$1" ] || exit 3; exec cat -- "$1"`, "sh", proxyOut + "/" + name},
		stdout: lw,
	})
	if err != nil {
		return nil, err
	}
	switch {
	case res.ExitCode == 3:
		return nil, fmt.Errorf("modal: the proxy's %s: %w", name, fs.ErrNotExist)
	case res.ExitCode != 0:
		return nil, fmt.Errorf("modal: reading the proxy's %s: exit %d: %s", name, res.ExitCode, stderrOf(res))
	case lw.over:
		return nil, fmt.Errorf("modal: the proxy's %s is over %d bytes", name, maxProxyOut)
	}
	return out.Bytes(), nil
}

// limitWriter keeps at most n bytes, noting whether more came.
type limitWriter struct {
	w    *bytes.Buffer
	n    int64
	over bool
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if room := l.n - int64(l.w.Len()); int64(len(p)) > room {
		l.over = true
		if room > 0 {
			l.w.Write(p[:room])
		}
		return len(p), nil
	}
	return l.w.Write(p)
}

// Exec runs argv in main as the agent's user, with no capabilities: the spec's environment, then
// opt's, with Modal's own variables taken out. A non-zero exit is ExitCode, not an error.
// Canceling ctx returns at once; the process lives until it ends, Kill or Stop.
func (in *instance) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	wrapped, err := asUser(agentUser, in.unset, in.env(opt), argv)
	if err != nil {
		return sandbox.ExecResult{}, err
	}
	return run(ctx, mainExec(in.sb), in.execProc(wrapped, opt, sandbox.AgentWork))
}

// writeCA writes the run's CA to the run folder, the owner's alone, as Docker's: a
// CA certificate is public, but nothing else reads it.
func writeCA(path string, ca []byte) error {
	if err := os.WriteFile(path, ca, 0o600); err != nil {
		return fmt.Errorf("modal: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil { // one already there keeps its mode otherwise
		return fmt.Errorf("modal: %w", err)
	}
	return nil
}

// importNSS adds the run's CA to the agent's NSS database: Chromium trusts it, not SSL_CERT_FILE,
// so it goes in before Start returns and nothing the agent launches races it. By absolute path
// with system folders on PATH, never the case's (a folder the files copied in may fill).
func (in *instance) importNSS(ctx context.Context) error {
	opt := sandbox.ExecOptions{Env: merge(sandbox.SystemEnv(), map[string]string{"HOME": sandbox.AgentHome}), Dir: "/"}
	if res, err := in.Exec(ctx, []string{"/bin/sh", "-c", sandbox.NSSImport}, opt); err != nil || res.ExitCode != 0 {
		return fmt.Errorf("modal: adding the CA to the agent's NSS database: exit %d %v: %s", res.ExitCode, err, stderrOf(res))
	}
	return nil
}

// ExecRoot runs argv in main as root with every capability dropped (World.SetupFiles): files it
// makes are root's, which the agent can read but not change.
func (in *instance) ExecRoot(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	wrapped, err := asRoot(in.unset, rootEnv(in.env(opt)), argv)
	if err != nil {
		return sandbox.ExecResult{}, err
	}
	return run(ctx, mainExec(in.sb), in.execProc(wrapped, opt, "/"))
}

// rootEnv is env for a command run as root: PATH fixed to system folders and no LD_* variables
// (the case's dropped, the loader's own set empty, as sandbox.SystemEnv has them, so none the
// image set applies either), so a case's PATH (a folder something else wrote) can't choose or
// change what runs as root.
func rootEnv(env map[string]string) map[string]string {
	out := make(map[string]string, len(env))
	for k, v := range env {
		if !strings.HasPrefix(k, "LD_") {
			out[k] = v
		}
	}
	maps.Copy(out, sandbox.SystemEnv())
	return out
}

// env is a command's environment in main: the spec's, the proxy's variables, then opt's. It's
// set after the privilege drop (dropTo), never in the exec's own environment.
func (in *instance) env(opt sandbox.ExecOptions) map[string]string {
	return merge(merge(in.spec.Env, sandbox.ProxyEnv("http://"+proxyName+":"+in.port)), opt.Env)
}

// execProc is argv (wrapped by asUser or asRoot) run in dir, or opt's, with opt's input and output.
func (in *instance) execProc(argv []string, opt sandbox.ExecOptions, dir string) proc {
	if opt.Dir != "" {
		dir = opt.Dir
	}
	p := proc{argv: argv, dir: dir, timeout: in.s.timeout, stdout: opt.Stdout}
	switch {
	case opt.StdinStream != nil:
		p.stdin, p.stream = opt.StdinStream, true
	case opt.Stdin != nil:
		p.stdin = bytes.NewReader(opt.Stdin)
	}
	return p
}

// CopyIn copies a host file or directory into main at path, root's, readable by the agent but
// not writable.
func (in *instance) CopyIn(ctx context.Context, host, path string) error {
	return copyIn(ctx, mainExec(in.sb), host, path, sandbox.OwnedByRoot, 0, 0)
}

// CopyOut copies the agent's path to host, confined to host (sandbox.ExtractTree).
func (in *instance) CopyOut(ctx context.Context, path, host string) error {
	n, err := copyOut(ctx, mainExec(in.sb), path, host, nil)
	in.skipped.Add(int64(n))
	return err
}

// CopyOutOmitting is CopyOut leaving out what omit names, never written (sandbox.Instance).
func (in *instance) CopyOutOmitting(ctx context.Context, path, host string, omit func(rel string) bool) error {
	n, err := copyOut(ctx, mainExec(in.sb), path, host, omit)
	in.skipped.Add(int64(n))
	return err
}

// CopySkipped is how many files CopyOut skipped since the last call.
func (in *instance) CopySkipped() int { return int(in.skipped.Swap(0)) }

// ReadProxyFile reads one of the proxy's files: from its sidecar while it runs, from the run
// folder once Stop saved them there (every one but the SecretFiles, which are never saved). A
// file missing there after a save that failed is that failure, not fs.ErrNotExist.
func (in *instance) ReadProxyFile(ctx context.Context, name string) ([]byte, error) {
	if !slices.Contains(sandbox.ProxyFiles, name) {
		return nil, fmt.Errorf("modal: %q isn't one of the proxy's files", name)
	}
	in.mu.Lock()
	stopped, saveErr := in.stopped, in.saveErr
	in.mu.Unlock()
	if stopped {
		if sandbox.SecretFile(name) {
			return nil, fmt.Errorf("modal: the proxy's %s: %w", name, fs.ErrNotExist)
		}
		b, err := os.ReadFile(filepath.Join(in.outDir, name))
		if errors.Is(err, fs.ErrNotExist) && saveErr != nil {
			// Not a file the proxy never wrote: one Stop couldn't save.
			return nil, fmt.Errorf("modal: the proxy's %s may not have been saved: %w", name, saveErr)
		}
		return b, err
	}
	return in.readProxy(ctx, name)
}

// killScript ends every process of the user $1 and returns once none is left: pkill -9 -u (which
// reaches what started its own session; kill -9 -1 as the user where the image has no pkill) and
// kill -9 of each process alive() found, then a look through /proc, again until none runs or
// killTries are spent. It refuses root. A process counts as alive while any of its tasks (threads)
// isn't a zombie and has the user among its uids: its main thread can be a zombie (pthread_exit)
// while another runs, and a thread can change its own uids. A zombie, which only its parent can
// reap, counts as gone. It is kept in step with internal/sandbox's killScript.
const killScript = `uid=$(id -u "$1") || exit 1
[ "$uid" != 0 ] || { echo "refusing to kill root's processes" >&2; exit 1; }
alive() {
  live=
  for d in /proc/[0-9]*; do
    for t in "$d"/task/[0-9]*; do
      uids= state=
      while read -r k v rest; do
        case $k in State:) state=$v ;; Uid:) uids=" $v $rest " ;; esac
      done 2>/dev/null <"$t/status" || continue
      [ "$state" != Z ] || continue
      case $uids in *" $uid "*) live="$live ${d#/proc/}"; break ;; esac
    done
  done
  [ -n "$live" ]
}
i=0
while alive; do
  [ "$i" -lt "$2" ] || { echo "the user's processes outlived $2 kills" >&2; exit 1; }
  if command -v pkill >/dev/null 2>&1; then pkill -9 -u "$uid"
  else ` + setprivPath + ` --reuid="$uid" --regid="$(id -g "$1")" --init-groups -- ` + shPath + ` -c 'kill -9 -1'; fi
  kill -9 $live 2>/dev/null
  i=$((i + 1))
  sleep 0.1
done`

// killTries is how many times Kill signals the agent's processes before giving up on one that
// keeps coming back.
const killTries = 50

// Kill ends every process of the agent's user and returns once none is left (killScript);
// Modal's own processes and the proxy keep running, and later Execs run as usual (Grade after
// the agent's last turn, say). Each exec's Modal timeout is the backstop.
func (in *instance) Kill(ctx context.Context) error {
	if in.sb == nil {
		return nil
	}
	p := rootSh(killScript, agentUser, strconv.Itoa(killTries))
	res, err := run(ctx, mainExec(in.sb), p)
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, stderrOf(res))
	}
	if err != nil {
		return fmt.Errorf("modal: killing the agent's processes: %w", err)
	}
	return nil
}

// Stop ends the agent's processes (Kill), saves the proxy's files to the run folder (never the
// SecretFiles) and the proxy's writable mounts back to the host, then ends the proxy's sidecar,
// with its config; the sandbox itself ends here, or with the run's sidecars when it joined them.
// Safe to call more than once and on a partly started instance: the files are saved once, and a
// teardown that failed is tried again by the next Stop.
func (in *instance) Stop(ctx context.Context) error {
	in.stopMu.Lock()
	defer in.stopMu.Unlock()
	if in.torn {
		return nil
	}
	in.mu.Lock()
	saved := in.stopped
	in.mu.Unlock()
	var errs []error
	if !saved && in.proxy != nil {
		// The caller's deadline when it gives one (the runner's is longer: requests.jsonl can be
		// big), else stopWait; never canceled with the run.
		wait := stopWait
		if d, ok := ctx.Deadline(); ok {
			wait = max(time.Until(d), stopWait)
		}
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wait)
		// The agent's processes go first: nothing it left running can make a request after the
		// copy, whose line would then be lost with the sidecar.
		killErr := in.Kill(sctx)
		// Then the proxy, gracefully: a request still in flight writes its line before the copy.
		if err := in.StopProxy(sctx, stopGrace); err != nil {
			errs = append(errs, err)
		}
		for _, name := range sandbox.ProxyFiles {
			if sandbox.SecretFile(name) || name == "ca.pem" {
				continue
			}
			b, err := in.readProxy(sctx, name)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err == nil {
				err = os.WriteFile(filepath.Join(in.outDir, name), b, 0o600)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("modal: saving the proxy's %s: %w", name, err))
			}
		}
		// Only the proxy's own files' save errors make ReadProxyFile doubt a missing file; a mount's
		// copy-back is Stop's error alone.
		fileErrs := len(errs)
		for _, m := range in.spec.ProxyMounts {
			if m.ReadOnly {
				continue
			}
			if _, err := copyOut(sctx, sidecarExec(in.proxy), m.Container, m.Host, nil); err != nil {
				errs = append(errs, fmt.Errorf("modal: copying the proxy's %s back: %w", m.Container, err))
			}
		}
		cancel()
		in.mu.Lock()
		in.saveErr = errors.Join(errs[:fileErrs]...)
		in.mu.Unlock()
		if killErr != nil {
			errs = append(errs, killErr)
		}
	}
	in.mu.Lock()
	in.stopped = true
	in.mu.Unlock()
	terr := in.teardown(ctx)
	in.torn = terr == nil
	return errors.Join(append(errs, terr)...)
}

// teardown ends the sandbox, or, joined to the run's sidecars, the proxy's sidecar and the
// agent's processes.
func (in *instance) teardown(ctx context.Context) error {
	if in.group == nil {
		return terminateSandbox(ctx, in.sb)
	}
	var errs []error
	// Joined: the proxy (and its config) goes now, the agent's processes too; main and the
	// sidecars stay for the run's teardown, which ends the sandbox.
	if in.proxy != nil {
		tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		if _, err := in.proxy.Terminate(tctx, &modal.SidecarTerminateParams{Wait: true}); err != nil && !gone(err) {
			errs = append(errs, fmt.Errorf("modal: ending the proxy's sidecar: %w", err))
		}
		cancel()
	}
	kctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	if err := in.Kill(kctx); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// KillProcesses is Kill (sandbox.Instance): Modal's Kill already ends only the agent's
// processes and leaves its sandbox usable for Grade.
func (in *instance) KillProcesses(ctx context.Context) error { return in.Kill(ctx) }

// WriteHostSpend replaces the proxy's sandbox.HostSpendFile with b (sandbox.Instance):
// written beside it, then renamed, so the proxy never reads it half-written.
func (in *instance) WriteHostSpend(ctx context.Context, b []byte) error {
	if in.proxy == nil {
		return fmt.Errorf("modal: the proxy isn't running")
	}
	res, err := run(ctx, sidecarExec(in.proxy), proc{
		argv:  []string{"sh", "-c", `umask 022 && cat > "$1.tmp" && mv -f -- "$1.tmp" "$1"`, "sh", sandbox.HostSpendFile},
		stdin: bytes.NewReader(b),
	})
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("modal: writing the proxy's host spend: exit %d: %s", res.ExitCode, stderrOf(res))
	}
	return nil
}
