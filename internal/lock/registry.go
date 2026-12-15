package lock

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/optin"
)

// Open opens a locker: "" or "local" for this machine's file locks, exec:///path for a lock hook
// (Exec), or a registered scheme's (gs://bucket/prefix for leases in Cloud Storage, with the gcp
// integration). A scheme an unlinked integration provides is an *optin.Error naming its import.
func Open(spec string) (Locker, error) {
	if spec == "" || spec == "local" {
		return Local{}, nil
	}
	if strings.HasPrefix(spec, "exec:") {
		return openExec(spec)
	}
	scheme := "?"
	if i := strings.Index(spec, "://"); i > 0 {
		scheme = spec[:i]
	}
	mu.RLock()
	d, ok := defs[scheme]
	mu.RUnlock()
	switch {
	case ok:
		return d.Open(spec)
	case scheme == "s3":
		return nil, fmt.Errorf("locks %q: S3 leases aren't supported by this build yet", spec)
	case unlinked[scheme] != "":
		return nil, &optin.Error{What: "locks " + scheme + "://", Package: unlinked[scheme]}
	}
	return nil, fmt.Errorf("locks %q: give %s", spec, Usage())
}

// Def is a kind of locker an integration registers, by its URI scheme.
type Def struct {
	Scheme string // "gs"
	// Usage is how a spec is given, for help and errors: "gs://bucket/prefix (leases every host
	// sharing the bucket respects)".
	Usage string
	Open  func(spec string) (Locker, error)
}

var (
	mu   sync.RWMutex
	defs = map[string]Def{}
)

// unlinked are the schemes an integration package provides, by its name (integrations/<name>).
var unlinked = map[string]string{"gs": "gcp"}

// Register adds a kind of locker; a scheme registered twice panics (Unregister it first).
func Register(d Def) {
	if d.Scheme == "" || d.Open == nil {
		panic("lock: a locker needs a scheme and Open")
	}
	mu.Lock()
	defer mu.Unlock()
	if _, dup := defs[d.Scheme]; dup {
		panic("lock: scheme " + d.Scheme + " registered twice")
	}
	defs[d.Scheme] = d
}

// Unregister removes a kind of locker (for tests).
func Unregister(scheme string) {
	mu.Lock()
	defer mu.Unlock()
	delete(defs, scheme)
}

// Registered reports whether a scheme is registered (an integration's Register is idempotent
// with it).
func Registered(scheme string) bool {
	mu.RLock()
	defer mu.RUnlock()
	_, ok := defs[scheme]
	return ok
}

// Usage is how -locks is given: local, and every registered kind's Usage; the schemes unlinked
// integrations provide follow, with the integration each needs.
func Usage() string {
	mu.RLock()
	defer mu.RUnlock()
	linked := []string{"local (this machine's file locks, the default)", "exec:///path/to/hook (a command that holds the locks: docs/extend/storage.md)"}
	for _, sc := range slices.Sorted(maps.Keys(defs)) {
		linked = append(linked, defs[sc].Usage)
	}
	return optin.Usage(linked, unlinked, func(sc string) bool { _, ok := defs[sc]; return ok }, "://")
}
