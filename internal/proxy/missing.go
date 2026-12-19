// Names the proxy has found don't exist, for the sandbox's DNS.

package proxy

import (
	"errors"
	"net"
	"strings"
	"sync"
	"time"
)

// missingFor is how long the sandbox's DNS answers NXDOMAIN for a name the proxy found missing
// (short: a name that comes to exist, a service still starting, resolves again soon), and
// maxMissing how many names it keeps (past it, it starts again); a name longer than DNS allows
// (253 bytes) is never kept.
const (
	missingFor = 2 * time.Minute
	maxMissing = 4096
	maxDNSName = 253
)

// missingNames are the names a CONNECT or a dial found don't resolve, or resolve only to
// addresses the egress filter refuses, with when. The sandbox's DNS answers NXDOMAIN for them
// (dnsAnswer), so a client that looks a name up after the proxy refused it (nslookup, dig, ping,
// getent, or one that ignores the proxy variables) sees a name that doesn't exist, as it would
// without sax, rather than the proxy's address. It's filled by the proxy's lookups for a recorded
// CONNECT, request or DNS query (dnsLookup, recorded in DNSFile).
type missingNames struct {
	mu sync.Mutex
	at map[string]time.Time
}

func missingKey(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
}

// note records host as missing now.
func (m *missingNames) note(host string) {
	if len(missingKey(host)) > maxDNSName {
		return // no DNS query can name it
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	k := missingKey(host)
	if _, ok := m.at[k]; !ok && (m.at == nil || len(m.at) >= maxMissing) {
		m.at = map[string]time.Time{} // full: start again (a name already kept only has its time moved)
	}
	m.at[k] = time.Now()
}

// forget drops host: a lookup found an address the proxy may reach.
func (m *missingNames) forget(host string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.at, missingKey(host))
}

// has reports whether host was found missing within missingFor.
func (m *missingNames) has(host string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.at[missingKey(host)]
	if ok && time.Since(t) > missingFor {
		delete(m.at, missingKey(host))
		return false
	}
	return ok
}

// age is how long ago host was found missing (0 when it isn't).
func (m *missingNames) age(host string) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.at[missingKey(host)]; ok {
		return time.Since(t)
	}
	return 0
}

// notFound reports whether err is a lookup's answer that the name doesn't exist.
func notFound(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}
