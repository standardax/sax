package sandbox

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	err := CheckInstance(Capabilities{RootExec: true, AgentAddr: true}, bareInstance{})
	if err == nil || !strings.Contains(err.Error(), "RootExecer") || !strings.Contains(err.Error(), "AgentAddresser") {
		t.Errorf("err %v", err)
	}
	if err := CheckInstance(Capabilities{}, bareInstance{}); err != nil {
		t.Error(err)
	}
	if Implemented(bareInstance{}, nil) != (Capabilities{}) {
		t.Error("a bare instance implements something")
	}
}
