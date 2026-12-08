package modal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"

	modal "github.com/modal-labs/modal-client/go"
	"github.com/standardax/sax/internal/sandbox"
)

// group is a run's sidecars: Modal sidecars in the run's own sandbox, whose main container (the
// agent's image, idle and blocked from the network) Start then uses. Its Stop ends the sandbox.
type group struct {
	s     settings
	sb    *modal.Sandbox
	image string // the agent's image, main's

	stopMu   sync.Mutex // held through Stop: a second Stop waits for the first
	mu       sync.Mutex // sidecars, stopped
	sidecars map[string]*modal.SidecarContainer
	stopped  bool
}

// StartSidecars starts the run's sandbox, its main container the agent's image (s.Image) idle,
// and each sidecar in it, then waits for each to be healthy. A sidecar's egress is an empty CIDR
// allowlist (no connection out but DNS), its environment goes in Modal's create request, Args replace the
// image's command (its entrypoint stays), and it runs as the image's entrypoint does, as root:
// Modal doesn't take the image's USER, so CapAdd and Memory don't apply. Its DNS resolves outside
// names (the backend's sidecars aren't sealed).
func (Backend) StartSidecars(ctx context.Context, s sandbox.SidecarSpec) (_ sandbox.Sidecars, err error) {
	if err := sandbox.CheckSidecars(s.Sidecars); err != nil {
		return nil, err
	}
	// Refused before anything starts or Modal is called: a sidecar with its own user or files (a
	// local MCP server's mcp-host) needs isolation Modal doesn't give (create checks again).
	for _, c := range s.Sidecars {
		if err := isolated(c); err != nil {
			return nil, err
		}
	}
	if s.Image == "" {
		return nil, errors.New("modal: the sidecars need the agent's image (SidecarSpec.Image): they run in its sandbox")
	}
	set, err := readSettings()
	if err != nil {
		return nil, err
	}
	g := &group{s: set, image: s.Image, sidecars: map[string]*modal.SidecarContainer{}}
	defer func() {
		if err != nil {
			if serr := g.Stop(ctx); serr != nil {
				err = fmt.Errorf("%w (and cleanup failed: %v)", err, serr)
			}
		}
	}()
	if g.sb, err = createMain(ctx, set, s.Image, false, sandboxTimeout(set.timeout, s.Deadline), s.Resources); err != nil {
		return nil, err
	}
	for _, c := range s.Sidecars {
		if err := g.create(ctx, c); err != nil {
			return nil, err
		}
	}
	for _, c := range s.Sidecars {
		if err := g.waitHealthy(ctx, c); err != nil {
			return nil, err
		}
	}
	return g, nil
}

// isolated refuses a sidecar that needs its own user or files: not yet isolated sidecars
// (Capabilities.IsolatedSidecars), so never started without them.
func isolated(c sandbox.Sidecar) error {
	if c.User != "" || len(c.Files) > 0 {
		return fmt.Errorf("modal: sidecar %s: a sidecar's own user and files aren't supported", c.Name)
	}
	return nil
}

func (g *group) create(ctx context.Context, c sandbox.Sidecar) error {
	if err := isolated(c); err != nil {
		return err
	}
	mc, app, err := connect(ctx, g.s)
	if err != nil {
		return err
	}
	img, err := buildImage(ctx, mc, app, c.Image, g.s.registry)
	if err != nil {
		return err
	}
	sc, err := g.sb.ExperimentalSidecars.Create(ctx, c.Name, img, &modal.SidecarCreateParams{
		Command:               c.Args,
		Env:                   c.Env,
		OutboundCIDRAllowlist: &modal.Allowlist{},
	})
	if err != nil {
		return fmt.Errorf("modal: starting sidecar %s: %w", c.Name, err)
	}
	g.mu.Lock()
	g.sidecars[c.Name] = sc
	g.mu.Unlock()
	return nil
}

func (g *group) sidecar(name string) (*modal.SidecarContainer, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	sc, ok := g.sidecars[name]
	if !ok {
		return nil, fmt.Errorf("modal: no sidecar %q", name)
	}
	return sc, nil
}

func (g *group) waitHealthy(ctx context.Context, c sandbox.Sidecar) error {
	sc, err := g.sidecar(c.Name)
	if err != nil {
		return err
	}
	exec := func(ctx context.Context, argv []string) (sandbox.ExecResult, error) {
		return g.Exec(ctx, c.Name, argv, sandbox.ExecOptions{})
	}
	alive := func(ctx context.Context) error {
		code, err := sc.Poll(ctx, nil)
		if err != nil {
			return err
		}
		if code != nil {
			return fmt.Errorf("exited (code %d)", *code)
		}
		return nil
	}
	return sandbox.WaitHealthy(ctx, c, exec, alive)
}

// Exec runs argv in the named sidecar, as root (Modal's exec has no user). A non-zero exit is
// ExitCode, not an error.
func (g *group) Exec(ctx context.Context, name string, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	sc, err := g.sidecar(name)
	if err != nil {
		return sandbox.ExecResult{}, err
	}
	p := proc{argv: argv, env: opt.Env, dir: opt.Dir, stdout: opt.Stdout, timeout: g.s.timeout}
	switch {
	case opt.StdinStream != nil:
		p.stdin, p.stream = opt.StdinStream, true
	case opt.Stdin != nil:
		p.stdin = bytes.NewReader(opt.Stdin)
	}
	return run(ctx, sidecarExec(sc), p)
}

// Stop ends the sandbox: its main container, the proxy's sidecar if the instance left it, and
// every sidecar. Safe to call more than once and on a partly started group; after a failure, the
// next Stop tries again.
func (g *group) Stop(ctx context.Context) error {
	g.stopMu.Lock()
	defer g.stopMu.Unlock()
	g.mu.Lock()
	stopped := g.stopped
	g.mu.Unlock()
	if stopped {
		return nil
	}
	if err := terminateSandbox(ctx, g.sb); err != nil {
		return err // the next Stop tries again
	}
	g.mu.Lock()
	g.stopped = true
	g.mu.Unlock()
	return nil
}
