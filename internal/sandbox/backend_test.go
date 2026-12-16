package sandbox

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/proctrace"
)

func TestRegistry(t *testing.T) {
	b, err := Lookup("")
	if err != nil || b.Name() != "docker" || b.Capabilities() != (Capabilities{StrictEgress: true, Sidecars: true, SealedSidecars: true, OfflineExec: true, ProxyMounts: true, ProcessLimit: true,
		IsolatedSidecars: true, RootExec: true, SidecarLogs: true, AgentAddr: true}) {
		t.Fatalf("default: %v %v", b, err)
	}
	if _, err := Lookup("daytona"); err == nil || !strings.Contains(err.Error(), "unknown sandbox backend \"daytona\": docker") {
		t.Fatalf("unknown: %v", err)
	}
	if m := (Capabilities{OfflineExec: true}).Missing(Capabilities{StrictEgress: true, Sidecars: true}); strings.Join(m, ", ") != "strict egress, sidecars" {
		t.Fatalf("missing %v", m)
	}
	if m := (Capabilities{Sidecars: true}).Missing(Capabilities{Sidecars: true, SealedSidecars: true}); strings.Join(m, ", ") != "sealed sidecars" {
		t.Fatalf("missing %v", m)
	}
}

// ReadProxyFile reads only the proxy's own files, from the run folder.
func TestDockerProxyFiles(t *testing.T) {
	run := t.TempDir()
	p := filepath.Join(run, "proxy", "out", "requests.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sb := &Sandbox{runDir: run}
	ctx := context.Background()
	if b, err := sb.ReadProxyFile(ctx, "requests.jsonl"); err != nil || string(b) != "{}\n" {
		t.Fatalf("requests: %q %v", b, err)
	}
	if _, err := sb.ReadProxyFile(ctx, "issued.json"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("not written yet: %v", err)
	}
	if _, err := sb.ReadProxyFile(ctx, "../proxy.json"); err == nil {
		t.Fatal("only the proxy's output files may be read")
	}
}

// Docker claims exactly the optional interfaces its sandbox and sidecars implement.
func TestDockerClaimsWhatItImplements(t *testing.T) {
	caps := Docker{}.Capabilities()
	if err := CheckInstance(caps, &Sandbox{}); err != nil {
		t.Error(err)
	}
	if err := CheckSidecarGroup(caps, &dockerSidecars{}); err != nil {
		t.Error(err)
	}
	if got := Implemented(&Sandbox{}, &dockerSidecars{}); got != caps.Optional() {
		t.Errorf("implements %+v, claims %+v", got, caps.Optional())
	}
}

// bareInstance implements no optional interface.
type bareInstance struct{ Instance }

func TestCheckInstanceRefusesAClaimNotKept(t *testing.T) {
	err := CheckInstance(Capabilities{RootExec: true, AgentAddr: true, ProcessTrace: true}, bareInstance{})
	if err == nil || !strings.Contains(err.Error(), "RootExecer") || !strings.Contains(err.Error(), "AgentAddresser") ||
		!strings.Contains(err.Error(), "ProcessTracer") {
		t.Errorf("err %v", err)
	}
	if err := CheckInstance(Capabilities{}, bareInstance{}); err != nil {
		t.Error(err)
	}
	if Implemented(bareInstance{}, nil) != (Capabilities{}) {
		t.Error("a bare instance implements something")
	}
}

// tracingInstance is a ProcessTracer and nothing else optional.
type tracingInstance struct{ Instance }

func (tracingInstance) ProcessTrace(context.Context) (*proctrace.Trace, error) {
	return &proctrace.Trace{}, nil
}

// staticBackend is a backend whose capabilities don't depend on the host: only Backend's methods.
type staticBackend struct{ Backend }

// hostBackend claims ProcessTrace only on its host (HostCapabler), with a note when it doesn't.
type hostBackend struct {
	Docker
	on bool
}

func (h hostBackend) HostCapabilities(context.Context) (Capabilities, []string, error) {
	c := h.Capabilities()
	if !h.on {
		return c, []string{"process trace off: no configuration"}, nil
	}
	c.ProcessTrace = true
	return c, nil, nil
}

// ProcessTrace is an optional interface like the others: claimed, checked and named; a backend
// whose claim depends on the host makes it through HostCapabler alone, and CapabilitiesOn reads
// it there, or the static Capabilities otherwise.
func TestProcessTraceCapability(t *testing.T) {
	if (Docker{}).Capabilities().ProcessTrace {
		t.Error("Docker claims ProcessTrace statically: its claim depends on the daemon")
	}
	if got := Implemented(tracingInstance{}, nil); got != (Capabilities{ProcessTrace: true}) {
		t.Errorf("a tracer implements %+v", got)
	}
	if err := CheckInstance(Capabilities{ProcessTrace: true}, tracingInstance{}); err != nil {
		t.Error(err)
	}
	if o := (Capabilities{StrictEgress: true, ProcessTrace: true}).Optional(); o != (Capabilities{ProcessTrace: true}) {
		t.Errorf("Optional: %+v", o)
	}
	if m := (Capabilities{}).Missing(Capabilities{ProcessTrace: true}); len(m) != 1 || m[0] != "process trace" {
		t.Errorf("Missing: %v", m)
	}
	ctx := context.Background()
	if c, notes, err := CapabilitiesOn(ctx, staticBackend{Docker{}}); err != nil || c != (Docker{}).Capabilities() || notes != nil {
		t.Errorf("a static backend: %+v %v %v", c, notes, err)
	}
	if c, notes, err := CapabilitiesOn(ctx, hostBackend{on: true}); err != nil || !c.ProcessTrace || !c.StrictEgress || len(notes) != 0 {
		t.Errorf("a host that traces: %+v %v %v", c, notes, err)
	}
	if c, notes, err := CapabilitiesOn(ctx, hostBackend{}); err != nil || c.ProcessTrace || len(notes) != 1 {
		t.Errorf("a host that doesn't: %+v %v %v", c, notes, err)
	}
}
