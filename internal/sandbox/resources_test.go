package sandbox

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The agent's container gets the default limits unless raised or lifted, its CPUs never more
// than the daemon has (and, when the daemon's count is unknown, at most one, which every daemon
// has: never dropped, and never more than docker run accepts).
func TestResourceArgs(t *testing.T) {
	for _, tc := range []struct {
		r    Resources
		ncpu float64
		want string
	}{
		{Resources{}, 8, "--memory 8589934592 --memory-swap 8589934592 --pids-limit 4096 --cpus 4.00"},
		{Resources{}, 2, "--memory 8589934592 --memory-swap 8589934592 --pids-limit 4096 --cpus 2.00"},
		{Resources{}, 0, "--memory 8589934592 --memory-swap 8589934592 --pids-limit 4096 --cpus 1.00"},
		{Resources{CPUs: 0.5}, 0, "--memory 8589934592 --memory-swap 8589934592 --pids-limit 4096 --cpus 0.50"},
		{Resources{Memory: 16 << 30, PIDs: 8192, CPUs: 8}, 16, "--memory 17179869184 --memory-swap 17179869184 --pids-limit 8192 --cpus 8.00"},
		{Resources{Memory: -1, PIDs: -1, CPUs: -1}, 16, ""},
	} {
		if got := strings.Join(resourceArgs(tc.r, tc.ncpu), " "); got != tc.want {
			t.Errorf("%+v on %v CPUs: %q, want %q", tc.r, tc.ncpu, got, tc.want)
		}
	}
}

func TestParseResources(t *testing.T) {
	for in, want := range map[string]Resources{
		"":                                {},
		"memory=16g,pids=8192,cpus=8":     {Memory: 16 << 30, PIDs: 8192, CPUs: 8},
		"memory=512m":                     {Memory: 512 << 20},
		"memory=none, pids=none,cpus=1.5": {Memory: -1, PIDs: -1, CPUs: 1.5},
		"disk=64g":                        {Disk: 64 << 30},
		"disk=none,memory=1g":             {Disk: -1, Memory: 1 << 30},
	} {
		got, err := ParseResources(in)
		if err != nil || got != want {
			t.Errorf("%q: %+v %v, want %+v", in, got, err, want)
		}
		if again, err := ParseResources(got.String()); err != nil || again != got {
			t.Errorf("%q round trip: %+v %v", got.String(), again, err)
		}
	}
	for _, bad := range []string{"memory", "memory=1k", "memory=-5g", "memory=g", "pids=10", "cpus=0", "cpus=NaN", "disk=500m", "disk=x", "disk=", "memory=99999999999999999999g"} {
		if _, err := ParseResources(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// The proxy and every sidecar run under limits too: an agent can't take the host's memory,
// processes or CPUs through them.
func TestProxyAndSidecarLimits(t *testing.T) {
	if got := strings.Join(resourceArgs(ProxyResources, 8), " "); got != "--memory 2147483648 --memory-swap 2147483648 --pids-limit 1024 --cpus 2.00" {
		t.Errorf("proxy %q", got)
	}
	if got := strings.Join(sidecarLimits(1), " "); got != "--pids-limit 2048 --cpus 1.00" {
		t.Errorf("sidecar %q", got)
	}
	if got := strings.Join(sidecarLimits(0), " "); got != "--pids-limit 2048 --cpus 1.00" {
		t.Errorf("sidecar, CPUs unknown %q", got)
	}
}

// A bad memory value is shown as given; ReadInRoot reads at MaxInt64 without overflowing.
func TestResourceAndReadEdges(t *testing.T) {
	if _, err := ParseResources("memory=1k"); err == nil || !strings.Contains(err.Error(), `"1k"`) {
		t.Errorf("%v", err)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "f"), []byte("abc"), 0o600)
	if b, err := ReadInRoot(dir, "f", math.MaxInt64); err != nil || string(b) != "abc" {
		t.Errorf("%q %v", b, err)
	}
}

// An offline command never runs as root, by name or uid.
func TestRootUser(t *testing.T) {
	for u, want := range map[string]bool{"root": true, "0": true, "00": true, "0:0": true, "root:agent": true, "agent": false, "1000": false, "10": false, "": false} {
		if RootUser(u) != want {
			t.Errorf("%q: %v", u, !want)
		}
	}
}
