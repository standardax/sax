package runner

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// Session.Handover: credentials given mid-session reach the agent from its next turn on. Each
// turn's harness command runs with them in its environment (the agent's tools inherit it), never
// written into the container; they're placeholders as with Give (a Signing credential's real
// value), and the record notes the turn they came with.

// handover gives the agent names' variables from the next turn on.
func (r *run) handover(names []string) error {
	if r.sb == nil && r.sess == nil {
		return fmt.Errorf("Handover before Start: give credentials at Start")
	}
	var added []string
	for _, name := range names {
		if _, ok := r.store.creds[name]; !ok {
			return fmt.Errorf("Handover: credential %q isn't declared in the world", name)
		}
		if err := r.toolsOnlyCredential(name, "Handover"); err != nil {
			return err
		}
		if r.h != nil && r.h.ToolsOnly {
			continue // the server that holds it has had it from the start: nothing changes, nothing to record
		}
		if r.given[name] || r.handedOver[name] {
			continue
		}
		if r.handedOver == nil {
			r.handedOver = map[string]bool{}
		}
		r.handedOver[name] = true
		added = append(added, name)
	}
	if len(added) == 0 {
		return nil
	}
	from := len(r.rec.Turns) + 1
	r.rec.Handovers = append(r.rec.Handovers, rec.Handover{Credentials: added, FromTurn: from})
	r.notes = append(r.notes, fmt.Sprintf("handover: %s given to the agent from turn %d", strings.Join(added, ", "), from))
	return nil
}

// handoverEnv is the agent variables of the credentials handed over so far.
func (r *run) handoverEnv() (map[string]string, error) {
	if len(r.handedOver) == 0 {
		return nil, nil
	}
	out := map[string]string{}
	for _, name := range sortedKeys(r.handedOver) {
		vars, err := r.credEnv(name, false)
		if err != nil {
			return nil, err
		}
		for k, v := range vars {
			out[k] = v
		}
	}
	return out, nil
}

// turnSandbox is the sandbox as a harness's session sees it: every command it runs gets the
// handed-over credentials' variables (its own Env wins), and one named bare (claude, codex
// --version, opencode export) runs from root's folders (harnessCommand), never one the agent put
// first on its PATH in an earlier turn. Each is the agent's session (ExecOptions.AgentSession):
// a process trace counts its processes as the agent's, never as sax's own.
type turnSandbox struct {
	sandbox.Instance
	r *run
}

func (t turnSandbox) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	opt.AgentSession = true
	env, err := t.r.handoverEnv()
	if err != nil {
		return sandbox.ExecResult{}, err
	}
	if len(env) > 0 {
		for k, v := range opt.Env {
			env[k] = v
		}
		opt.Env = env
	}
	if len(argv) > 0 && !strings.Contains(argv[0], "/") {
		p, err := t.r.harnessCommand(ctx, t.Instance, argv[0])
		if err != nil {
			return sandbox.ExecResult{}, err
		}
		if p != "" {
			argv = append([]string{p}, argv[1:]...)
		}
	}
	if w := t.r.currentWatch(); w != nil {
		// The turn's live output, for the person's detection (person.go).
		if opt.Stdout != nil {
			opt.Stdout = io.MultiWriter(opt.Stdout, w)
		} else {
			var buf sandbox.CapBuffer // as the backend's own would be (sandbox.ExecOutputCap)
			opt.Stdout = io.MultiWriter(&buf, w)
			res, err := t.Instance.Exec(ctx, argv, opt)
			res.Stdout, res.Truncated = buf.Bytes(), res.Truncated || buf.Truncated()
			return res, err
		}
	}
	return t.Instance.Exec(ctx, argv, opt)
}

// findCommand prints $1's path in root's folders, the first that holds a regular executable
// (exit 1: none). One whose real file, or any folder above it, the agent can write is refused
// (exit 3): a symlink there would let the agent replace the harness. It runs as the agent's user
// by absolute paths with SystemEnv, so nothing the agent planted answers it.
const findCommand = `for d in /usr/local/sbin /usr/local/bin /usr/sbin /usr/bin /sbin /bin; do
  p="$d/$1"
  [ -f "$p" ] && [ -x "$p" ] || continue
  real=$(/usr/bin/readlink -f -- "$p") || exit 3
  case "$real" in /*) ;; *) exit 3 ;; esac
  [ -w "$d" ] || [ -w "$real" ] && exit 3
  a=${real%/*}
  while [ -n "$a" ]; do [ -w "$a" ] && exit 3; a=${a%/*}; done
  printf '%s\n' "$p"; exit 0
done
exit 1`

// commandDirs are findCommand's folders: root's in every image (npm's global installs and the
// harnesses' own are in /usr/local/bin).
var commandDirs = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}

// harnessCommand is the absolute path a harness command named name runs from: found once in
// root's folders (findCommand) and kept for the run. "" when it isn't there (an image that put
// its CLI elsewhere): it then runs by name, through the agent's PATH (guarantees.md, Not
// covered). One there that the agent could replace is an error, as is a lookup that couldn't run
// (never kept: the next call looks again).
func (r *run) harnessCommand(ctx context.Context, in sandbox.Instance, name string) (string, error) {
	r.cliMu.Lock()
	p, ok := r.cliPaths[name]
	r.cliMu.Unlock()
	if ok {
		return p, nil
	}
	if name == "" || name == "." || name == ".." {
		return "", nil
	}
	res, err := in.Exec(ctx, []string{"/bin/sh", "-c", findCommand, "sh", name}, sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()})
	if err != nil {
		return "", fmt.Errorf("finding the harness command %s: %w", name, err)
	}
	if res.ExitCode == 3 {
		return "", fmt.Errorf("the harness command %s is in a folder the agent can write: refusing to run it", name)
	}
	p = ""
	if got := strings.TrimSpace(string(res.Stdout)); res.ExitCode == 0 {
		for _, d := range commandDirs {
			if got == d+"/"+name {
				p = got
			}
		}
	}
	r.cliMu.Lock()
	if r.cliPaths == nil {
		r.cliPaths = map[string]string{}
	}
	r.cliPaths[name] = p
	r.cliMu.Unlock()
	return p, nil
}
