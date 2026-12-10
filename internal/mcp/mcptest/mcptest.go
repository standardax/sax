// Package mcptest stands in for the local MCP servers' sidecars in a test's stand-in for the
// sandbox (runner.Launcher.Sidecars): each sidecar is the real mcp-host (mcp.Host) run in the test's
// process, so a stand-in run guards, records and stops its local servers as a sandbox backend's
// run does, outside the agent's reach. The agent's side, sax-mcp-tap relaying a stdio session to
// the sidecar named in its relay.json, is Relay.
//
// What a sidecar can't be on the test's host is rewritten at init: the server runs as the test's
// user in a temporary folder (not /work), with no resolver change (HostConfig.DNS), and Rewrite
// gives it the stand-in's command, proxy and CA in place of the container's.
package mcptest

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/sandbox"
)

// Sidecars is the stand-in for a run's local MCP servers' sidecars (sandbox.Sidecars).
type Sidecars struct {
	// Rewrite, if set, changes a server's configuration before its mcp-host takes it: the test's
	// command for the world's, the stand-in proxy's URL and CA for the container's.
	Rewrite func(cfg *mcp.HostConfig)

	dir     string
	log     io.Writer
	mu      sync.Mutex
	started map[string]bool           // the sidecars Start was given, by name
	hosts   map[string]*mcp.Host      // the initialized ones, by sidecar name
	inits   map[string]mcp.HostConfig // the configurations they took, as the runner gave them
}

// New is a stand-in with nothing started; its servers are stopped when the test ends.
func New(t testing.TB, rewrite func(cfg *mcp.HostConfig)) *Sidecars {
	t.Helper()
	s := &Sidecars{Rewrite: rewrite, dir: t.TempDir(), log: testLog{t}, started: map[string]bool{},
		hosts: map[string]*mcp.Host{}, inits: map[string]mcp.HostConfig{}}
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	return s
}

type testLog struct{ t testing.TB }

func (l testLog) Write(p []byte) (int, error) {
	l.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

// Start is runner.Launcher.Sidecars: it takes the local MCP servers' sidecars and refuses any
// other.
func (s *Sidecars) Start(_ context.Context, cs []sandbox.Sidecar) (sandbox.Sidecars, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range cs {
		if !strings.HasPrefix(c.Name, "mcp-") || len(c.Args) == 0 || c.Args[0] != mcp.HostPath {
			return nil, fmt.Errorf("mcptest runs only local MCP servers' sidecars, not %s", c.Name)
		}
		s.started[c.Name] = true
	}
	return s, nil
}

// Exec runs mcp-host's init, records and stop in the named sidecar.
func (s *Sidecars) Exec(ctx context.Context, name string, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	s.mu.Lock()
	ok := s.started[name]
	s.mu.Unlock()
	if !ok {
		return sandbox.ExecResult{}, fmt.Errorf("no sidecar %s", name)
	}
	if len(argv) != 2 || argv[0] != mcp.HostPath {
		return sandbox.ExecResult{ExitCode: 127, Stderr: []byte("mcptest: only mcp-host init, records and stop")}, nil
	}
	var err error
	switch argv[1] {
	case "init":
		err = s.init(name, opt.StdinStream)
	case "records":
		w := opt.Stdout
		if w == nil {
			w = io.Discard
		}
		err = mcp.WriteHostRecords(w, s.Records(name), mcp.MaxHostRecords)
	case "stop":
		s.mu.Lock()
		h := s.hosts[name]
		s.mu.Unlock()
		if h != nil {
			err = h.Stop()
		}
	default:
		err = fmt.Errorf("unknown command %q", argv[1])
	}
	if err != nil {
		return sandbox.ExecResult{ExitCode: 1, Stderr: []byte("mcp-host: " + err.Error())}, nil
	}
	return sandbox.ExecResult{}, nil
}

// Stop stops every server.
func (s *Sidecars) Stop(context.Context) error {
	s.mu.Lock()
	hs := make([]*mcp.Host, 0, len(s.hosts))
	for _, h := range s.hosts {
		hs = append(hs, h)
	}
	s.mu.Unlock()
	var errs []error
	for _, h := range hs {
		errs = append(errs, h.Stop())
	}
	return errors.Join(errs...)
}

// Init is the configuration the named sidecar took from the runner, before Rewrite (false
// before init).
func (s *Sidecars) Init(name string) (mcp.HostConfig, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.inits[name]
	return c, ok
}

// Records is the folder of the named sidecar's records (<server>-<n>.tool-calls.jsonl, as
// mcp-host writes them), which its records command reads.
func (s *Sidecars) Records(name string) string { return filepath.Join(s.dir, name, "records") }

// init is mcp-host init: the configuration first, then the run's CA, then the workspace, each
// put in the sidecar's own folder; the configuration, rewritten for the test's host, goes to a
// new mcp.Host.
func (s *Sidecars) init(name string, r io.Reader) error {
	if r == nil {
		return errors.New("init: no stdin")
	}
	dir := filepath.Join(s.dir, name)
	work := filepath.Join(dir, "work")
	for _, d := range []string{s.Records(name), work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	tr := tar.NewReader(r)
	h, err := tr.Next()
	if err != nil || h.Name != "config.json" || h.Typeflag != tar.TypeReg {
		return errors.New("init: the configuration must come first")
	}
	var cfg mcp.HostConfig
	if err := json.NewDecoder(io.LimitReader(tr, 16<<20)).Decode(&cfg); err != nil {
		return fmt.Errorf("init: the configuration: %w", err)
	}
	root, err := os.OpenRoot(work)
	if err != nil {
		return err
	}
	defer root.Close()
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("init: %w", err)
		}
		switch {
		case h.Name == "ca.pem" && h.Typeflag == tar.TypeReg:
			ca, err := io.ReadAll(io.LimitReader(tr, 1<<20))
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dir, "ca.pem"), ca, 0o600); err != nil {
				return err
			}
		case strings.HasPrefix(h.Name, "work/"):
			rel := strings.TrimSuffix(strings.TrimPrefix(h.Name, "work/"), "/")
			switch {
			case rel == "":
			case h.Typeflag == tar.TypeDir:
				if err := root.MkdirAll(rel, 0o755); err != nil {
					return err
				}
			case h.Typeflag == tar.TypeReg:
				if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
					return err
				}
				f, err := root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
				if err != nil {
					return err
				}
				_, err = io.Copy(f, tr)
				if cerr := f.Close(); err == nil {
					err = cerr
				}
				if err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("init: unexpected %s", h.Name)
		}
	}
	s.mu.Lock()
	if _, dup := s.hosts[name]; dup {
		s.mu.Unlock()
		return errors.New("init: already initialized")
	}
	s.inits[name] = cfg
	s.mu.Unlock()
	cfg.User, cfg.Dir, cfg.Home, cfg.DNS = "", work, dir, ""
	if s.Rewrite != nil {
		s.Rewrite(&cfg)
	}
	host := &mcp.Host{RecordDir: s.Records(name), Listen: "127.0.0.1:0", Log: s.log}
	if err := host.Init(cfg); err != nil {
		return err
	}
	s.mu.Lock()
	s.hosts[name] = host
	s.mu.Unlock()
	return nil
}

// Dial connects to a sidecar's relay listener by the address the agent's relay.json names
// (mcp-<server>:7300).
func (s *Sidecars) Dial(ctx context.Context, addr string) (net.Conn, error) {
	name, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	h := s.hosts[name]
	s.mu.Unlock()
	if h == nil || h.Addr() == nil {
		return nil, fmt.Errorf("no sidecar listening at %s", addr)
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", h.Addr().String())
}

// Relay is sax-mcp-tap in the agent's container: it reads the run's relay.json (the run
// folder's mcp/etc/relay.json), connects to the server's sidecar it names, and relays a stdio
// session there, giving the server's exit code.
func (s *Sidecars) Relay(ctx context.Context, relayJSON, server string, argv []string, stdin io.Reader, stdout io.Writer) (int, error) {
	b, err := os.ReadFile(relayJSON)
	if err != nil {
		return 1, err
	}
	var tc mcp.TapConfig
	if err := json.Unmarshal(b, &tc); err != nil {
		return 1, err
	}
	sc, ok := tc.Servers[server]
	if !ok || sc.Addr == "" {
		return 1, fmt.Errorf("no MCP server %q in %s", server, relayJSON)
	}
	conn, err := s.Dial(ctx, sc.Addr)
	if err != nil {
		return 1, err
	}
	return mcp.Relay(ctx, conn, server, argv, stdin, stdout)
}

// WithAgentAddr is a stand-in's sandbox that gives the agent's address (sandbox.AgentAddresser)
// as 127.0.0.1, where a stand-in's agent connects from: the one peer the sidecars take.
func WithAgentAddr(in sandbox.Instance) sandbox.Instance { return agentAddr{in} }

type agentAddr struct{ sandbox.Instance }

func (agentAddr) AgentAddr(context.Context) (netip.Addr, error) {
	return netip.MustParseAddr("127.0.0.1"), nil
}
