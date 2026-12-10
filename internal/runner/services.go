package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/sandbox"
)

// World.Services: containers beside the agent (sax's fake OAuth server, a vendor's local
// emulator), each a sidecar in the run's group (inboxes.go's startSidecarGroup), so they share its
// private network, its start before Reset and its removal in Run's deferred teardown. The agent
// and the proxy reach a service at Name:Port; nothing is published on the host. A service's Env
// goes to its container only: the agent sees it only where World.Env says so. Every service's logs
// are kept in the run folder at the end, redacted like the snapshots.
//
// The agent's connections to a service are plain TCP on the private network: they pass through
// nothing sax sees, so they aren't recorded. HTTP to a service from a client that honors the proxy
// variables goes through the proxy like any other request, and is recorded as one; a client that
// ignores them reaches the service straight (DNS gives the service's own address), unrecorded.

const (
	// ServiceMemory caps each service's container: Docker's VM is shared with the agent, the
	// proxy and the run's other sidecars.
	ServiceMemory = 512 << 20
	// ServiceHealthTimeout bounds a service's start: pulling its image isn't counted.
	ServiceHealthTimeout = 2 * time.Minute
	// ServicesSnap is where a run folder keeps the services' logs.
	ServicesSnap = "snap/services"
)

// serviceHealthTimeout is ServiceHealthTimeout; tests shorten it.
var serviceHealthTimeout = ServiceHealthTimeout

// ServiceSpec is one of World.Services, as plain data.
type ServiceSpec struct {
	Name  string
	Image string
	Port  int
	Env   map[string]string
}

// Addr is the service's address on the run's private network: Name:Port.
func (s ServiceSpec) Addr() string { return s.Name + ":" + strconv.Itoa(s.Port) }

// ServiceAddrs are the services' addresses by name, for templates ({{service "name"}}).
func ServiceAddrs(ss []ServiceSpec) map[string]string {
	out := make(map[string]string, len(ss))
	for _, s := range ss {
		out[s.Name] = s.Addr()
	}
	return out
}

// ServiceSidecar is a service's sidecar, named name. Its health check is a listening socket on
// Port (read from /proc/net, with the shell alone). It gets back only what an entrypoint needs to
// drop to its own user (sandbox.SidecarCaps).
func ServiceSidecar(s ServiceSpec, name string) sandbox.Sidecar {
	env := make(map[string]string, len(s.Env)+1)
	for k, v := range s.Env {
		env[k] = v
	}
	if s.fakeOAuth() && env["FAKE_OAUTH_PORT"] == "" {
		env["FAKE_OAUTH_PORT"] = strconv.Itoa(s.Port) // sax's fake OAuth server listens where the world says (person.go)
	}
	health := []string{"sh", "-c", fmt.Sprintf(`for f in /proc/net/tcp /proc/net/tcp6; do [ -r "$f" ] || continue; `+
		`while read -r _ l _ st _; do case "$l:$st" in *:%04X:0A) exit 0;; esac; done < "$f"; done; exit 1`, s.Port)}
	return sandbox.Sidecar{Name: name, Image: s.Image, Env: env, Health: health, HealthTimeout: serviceHealthTimeout,
		Memory: ServiceMemory, CapAdd: sandbox.SidecarCaps}
}

// serviceSidecars are the world's services as sidecars.
func (r *run) serviceSidecars() []sandbox.Sidecar {
	var out []sandbox.Sidecar
	for _, s := range r.spec.Services {
		out = append(out, ServiceSidecar(s, s.Name))
	}
	return out
}

// keepServiceLogs saves every service's logs, and every local MCP server's sidecar's (its
// sessions' stderr), to snap/services/<name>.log, once, before the snapshots are redacted and the
// sidecars removed.
func (r *run) keepServiceLogs() {
	r.serviceLogsOnce.Do(func() {
		var names []string
		for _, s := range r.spec.Services {
			names = append(names, s.Name)
		}
		for _, s := range r.spec.MCP {
			if s.Local() {
				names = append(names, mcp.SidecarName(s.Name))
			}
		}
		lg, ok := r.sidecars.(sandbox.SidecarLogger)
		ok = ok && r.caps.SidecarLogs
		if r.sidecars == nil || len(names) == 0 {
			return
		}
		if !ok {
			r.notes = append(r.notes, "services: the sandbox backend can't read their logs")
			return
		}
		ctx, cancel := context.WithTimeout(r.detached(), 2*time.Minute)
		defer cancel()
		for _, name := range names {
			b, err := lg.Logs(ctx, name)
			if err == nil {
				err = writeServiceFile(r.runDir, name+".log", b)
			}
			if err != nil {
				r.notes = append(r.notes, fmt.Sprintf("service %s: its logs weren't kept: %v", name, err))
			}
		}
	})
}

func writeServiceFile(runDir, name string, b []byte) error {
	dir := filepath.Join(runDir, ServicesSnap)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), b, 0o600)
}
