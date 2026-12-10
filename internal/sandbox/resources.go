package sandbox

import (
	"context"
	"fmt"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Resources cap what the agent's container (and an offline command's) may use: its memory (swap
// included), its processes and its CPUs; and the agent's container's storage. A zero field is the
// default (DefaultResources); a negative one is no limit. A heavy build may need more than the
// defaults: raise them with run's -agent-resources.
type Resources struct {
	Memory int64   // bytes
	PIDs   int     // processes and threads
	CPUs   float64 // CPUs' worth of time; at most the daemon's, whatever is asked
	// Disk is the agent's container's writable storage, in bytes, where the backend can cap it:
	// Docker's --storage-opt size=, which only some storage drivers take (storageArgs). The
	// runner notes a run whose limit wasn't in force.
	Disk int64
}

// DefaultResources are the agent's limits when none are given: 8 GiB of memory, 4,096 processes,
// 4 CPUs (or the daemon's, when it has fewer) and 32 GiB of storage.
var DefaultResources = Resources{Memory: 8 << 30, PIDs: 4096, CPUs: 4, Disk: 32 << 30}

// ProxyResources are the proxy container's limits: fixed and generous (the agent opens as many
// connections as it likes, each held in the proxy's memory), so an agent can't take the host's
// memory, processes or CPUs through it.
var ProxyResources = Resources{Memory: 2 << 30, PIDs: 1024, CPUs: 2}

// SidecarPIDs and SidecarCPUs cap every sidecar (a service, an inbox, a browser) beside its own
// memory (Sidecar.Memory).
const (
	SidecarPIDs = 2048
	SidecarCPUs = 2
)

// WithDefaults fills r's zero fields from DefaultResources (a negative one, "none", stays).
func (r Resources) WithDefaults() Resources {
	if r.Memory == 0 {
		r.Memory = DefaultResources.Memory
	}
	if r.PIDs == 0 {
		r.PIDs = DefaultResources.PIDs
	}
	if r.Disk == 0 {
		r.Disk = DefaultResources.Disk
	}
	if r.CPUs == 0 {
		r.CPUs = DefaultResources.CPUs
	}
	return r
}

// MemoryLimit is r's memory limit (the default's for zero) as a person reads it: "8192 MiB", or
// "none".
func (r Resources) MemoryLimit() string {
	m := r.WithDefaults().Memory
	if m < 0 {
		return "none"
	}
	return fmt.Sprintf("%d MiB", m>>20)
}

// DiskLimit is r's storage limit (the default's for zero) as a person reads it: "32768 MiB", or
// "none".
func (r Resources) DiskLimit() string {
	d := r.WithDefaults().Disk
	if d < 0 {
		return "none"
	}
	return fmt.Sprintf("%d MiB", d>>20)
}

// String is r as ParseResources reads it.
func (r Resources) String() string {
	var parts []string
	if r.Memory != 0 {
		parts = append(parts, "memory="+limitString(float64(r.Memory), func(float64) string { return strconv.FormatInt(r.Memory, 10) }))
	}
	if r.PIDs != 0 {
		parts = append(parts, "pids="+limitString(float64(r.PIDs), func(float64) string { return strconv.Itoa(r.PIDs) }))
	}
	if r.CPUs != 0 {
		parts = append(parts, "cpus="+limitString(r.CPUs, func(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }))
	}
	if r.Disk != 0 {
		parts = append(parts, "disk="+limitString(float64(r.Disk), func(float64) string { return strconv.FormatInt(r.Disk, 10) }))
	}
	return strings.Join(parts, ",")
}

func limitString(v float64, f func(float64) string) string {
	if v < 0 {
		return "none"
	}
	return f(v)
}

// ParseResources reads "memory=16g,pids=8192,cpus=8,disk=64g": any of the four, memory and disk
// in bytes or with a k, m or g suffix, and "none" for no limit. "" is the defaults.
func ParseResources(s string) (Resources, error) {
	var r Resources
	if strings.TrimSpace(s) == "" {
		return r, nil
	}
	for _, kv := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok {
			return Resources{}, fmt.Errorf("resources: %q isn't name=value", kv)
		}
		none := v == "none"
		switch k {
		case "memory":
			if none {
				r.Memory = -1
				continue
			}
			n, ok := parseSize(v, 6<<20)
			if !ok {
				return Resources{}, fmt.Errorf("resources: memory %q: want at least 6m, e.g. 16g, or none", v)
			}
			r.Memory = n
		case "disk":
			if none {
				r.Disk = -1
				continue
			}
			n, ok := parseSize(v, 1<<30)
			if !ok {
				return Resources{}, fmt.Errorf("resources: disk %q: want at least 1g, e.g. 64g, or none", v)
			}
			r.Disk = n
		case "pids":
			if none {
				r.PIDs = -1
				continue
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 64 {
				return Resources{}, fmt.Errorf("resources: pids %q: want 64 or more, or none", v)
			}
			r.PIDs = n
		case "cpus":
			if none {
				r.CPUs = -1
				continue
			}
			n, err := strconv.ParseFloat(v, 64)
			if err != nil || !(n >= 0.01) || math.IsInf(n, 0) {
				return Resources{}, fmt.Errorf("resources: cpus %q: want 0.01 or more, or none", v)
			}
			r.CPUs = n
		default:
			return Resources{}, fmt.Errorf("resources: %q isn't memory, pids, cpus or disk", k)
		}
	}
	return r, nil
}

// parseSize reads a size in bytes or with a k, m or g suffix, at least least bytes.
func parseSize(v string, least int64) (int64, bool) {
	mult := int64(1)
	switch strings.ToLower(v[len(v)-min(len(v), 1):]) {
	case "k":
		mult, v = 1<<10, v[:len(v)-1]
	case "m":
		mult, v = 1<<20, v[:len(v)-1]
	case "g":
		mult, v = 1<<30, v[:len(v)-1]
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 || n > math.MaxInt64/mult || n*mult < least {
		return 0, false
	}
	return n * mult, true
}

// daemonCPUs is the Docker daemon's CPU count (0 when it can't be read), read once it's read:
// docker info runs outside the lock, under ctx and a short timeout, so a hung daemon holds up no
// other Start.
func daemonCPUs(ctx context.Context) float64 {
	cpusMu.Lock()
	n := cpus
	cpusMu.Unlock()
	if n > 0 {
		return n
	}
	ictx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ictx, "docker", "info", "--format", "{{.NCPU}}").Output()
	if err != nil {
		return 0
	}
	n, _ = strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	cpusMu.Lock()
	cpus = n
	cpusMu.Unlock()
	return n
}

var (
	cpusMu sync.Mutex
	cpus   float64
)

// unknownCPUs is the most CPUs a container gets when the daemon's count can't be read: every
// daemon has one.
const unknownCPUs = 1

// clampCPUs is c, at most the daemon's ncpu (0: unknown, at most unknownCPUs).
func clampCPUs(c, ncpu float64) float64 {
	if ncpu <= 0 {
		ncpu = unknownCPUs
	}
	return math.Min(c, ncpu)
}

// resourceArgs are docker run's flags for r (its zero fields the defaults), with at most ncpu
// CPUs (0: unknown, at most unknownCPUs: the cap is never dropped, and docker run refuses more
// CPUs than the daemon has). Disk isn't here: StorageArgs, for the agent's container alone.
func resourceArgs(r Resources, ncpu float64) []string {
	r = r.WithDefaults()
	var args []string
	if r.Memory > 0 {
		m := strconv.FormatInt(r.Memory, 10)
		args = append(args, "--memory", m, "--memory-swap", m) // no swap past it
	}
	if r.PIDs > 0 {
		args = append(args, "--pids-limit", strconv.Itoa(r.PIDs))
	}
	if r.CPUs > 0 {
		args = append(args, "--cpus", strconv.FormatFloat(clampCPUs(r.CPUs, ncpu), 'f', 2, 64))
	}
	return args
}

// storageArgs are docker run's flags for the agent's container's storage limit (r.Disk, the
// default's for zero): --storage-opt size=, when the daemon's storage driver takes it. Only some
// do (overlay2 on XFS mounted with pquota, devicemapper, btrfs, zfs); docker run refuses it on
// the others, so a container is created with it once, to learn which. A driver that takes it
// without applying it (Docker Desktop's containerd image store) is caught by the runner, which
// reads the container's storage size after Start and notes a limit not in force.
func storageArgs(ctx context.Context, image string, labels []string, r Resources) []string {
	d := r.WithDefaults().Disk
	if d <= 0 || !storageOptTaken(ctx, image, labels) {
		return nil
	}
	return []string{"--storage-opt", "size=" + strconv.FormatInt(d, 10)}
}

// storageOptTaken reports whether the daemon creates a container with --storage-opt size=,
// asked once (a hung or failing daemon is asked again next time).
func storageOptTaken(ctx context.Context, image string, labels []string) bool {
	storageMu.Lock()
	defer storageMu.Unlock()
	if storageKnown {
		return storageTaken
	}
	ictx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rtArgs, err := RuntimeArgs(ictx)
	if err != nil {
		return false
	}
	args := append(append([]string{"create", "--storage-opt", "size=1g"}, rtArgs...), labels...)
	out, err := docker(ictx, nil, append(args, image, "true")...)
	if err == nil {
		storageKnown, storageTaken = true, true
		_, _ = docker(ictx, nil, "rm", "-f", strings.TrimSpace(string(out)))
		return true
	}
	if ictx.Err() == nil && strings.Contains(err.Error(), "storage-opt") {
		storageKnown = true // the driver refuses it, as Docker says
	}
	return false
}

var (
	storageMu    sync.Mutex
	storageKnown bool
	storageTaken bool
)
