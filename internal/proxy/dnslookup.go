// The sandbox's DNS looking a name up, so a name that doesn't exist is NXDOMAIN on its first query.

package proxy

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// DNSFile is the file in out_dir listing the lookups the sandbox's DNS made (DNSLine, one a line).
const DNSFile = "dns.jsonl"

// DNSLine is one lookup the sandbox's DNS made for a query.
type DNSLine struct {
	T      time.Time `json:"t"`                // when the query arrived
	Name   string    `json:"name"`             // the name, its real values redacted
	Source string    `json:"source,omitempty"` // the sidecar's source when a sidecar asked; "" for the agent's container
	// Result is what the lookup found: DNSFound, rec.LookupNoSuchHost, DNSFiltered (only addresses
	// the proxy never dials: answered as missing) or rec.LookupFailed (answered as before, the
	// proxy's address).
	Result string `json:"result"`
	Detail string `json:"detail,omitempty"` // a failed lookup's class, tries and time, in sax's words
}

// DNSLine results besides rec.LookupNoSuchHost and rec.LookupFailed.
const (
	DNSFound    = "found"
	DNSFiltered = "filtered"
)

// dnsLookupWait bounds a query's lookup: within a stub resolver's usual 5 s timeout.
const dnsLookupWait = 3 * time.Second

// maxDNSLines bounds the lookups recorded in a run; past it, the DNS looks nothing more up.
const maxDNSLines = 10000

// dnsLog writes DNSFile: each name's lookup once within lookupTTL (A and AAAA queries for it,
// a client's retries), at most maxDNSLines.
type dnsLog struct {
	mu     sync.Mutex
	f      *os.File
	failed bool
	n      int
	last   map[string]time.Time
}

// dnsLookup reports whether name, asked by the address from, doesn't exist (or resolves only to
// addresses the proxy never dials), looking it up as a CONNECT to it would (connectCheck, which
// shares the proxy's lookups and notes a missing name for missingNames). It looks nothing up, and
// says false, for a name that isn't a dotted DNS name (one label: a search-list name such as the
// proxy's own; an address), in a sax fix run (its cassette, overlays and shims answer names that
// may not exist), when the record has lost a line, or when the lookup can't be recorded.
func (p *Proxy) dnsLookup(name string, from netip.Addr) bool {
	if p.rec == nil || p.rec.broken() || p.cfg.Replay != nil || !strings.Contains(name, ".") || strings.HasSuffix(name, ".") {
		return false
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return false
	}
	arrived := time.Now().UTC()
	record, ok := p.dns.reserve(name, arrived)
	if !ok {
		return false // past the cap, or the log failed: as before
	}
	// Every query for the name waits for the one lookup (p.lookup shares it: A and AAAA asked at
	// once get the same answer); only the first within lookupTTL is recorded.
	ctx, cancel := context.WithTimeout(context.Background(), dnsLookupWait)
	defer cancel()
	status, lookup, detail := p.connectCheck(ctx, name+":443", false)
	l := DNSLine{T: arrived, Name: p.sec.redact(name), Source: p.ipSources[from], Result: DNSFound}
	nx := false
	switch status {
	case connectNoHost:
		l.Result, nx = rec.LookupNoSuchHost, true
	case connectFilteredName, connectFiltered:
		l.Result, nx = DNSFiltered, true
	case connectUnreachable:
		l.Result, l.Detail = cmpOr(lookup, rec.LookupFailed), detail
	}
	if record && !p.dns.write(p.rec.dir, l) {
		return false // unrecorded: answered as before
	}
	return nx
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// reserve says whether a lookup of name may run (ok: the log hasn't failed or reached
// maxDNSLines) and whether it's to be recorded (the name's first within lookupTTL).
func (d *dnsLog) reserve(name string, now time.Time) (record, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failed || d.n >= maxDNSLines {
		return false, false
	}
	if t, seen := d.last[name]; seen && now.Sub(t) < lookupTTL {
		return false, true
	}
	if d.last == nil {
		d.last = map[string]time.Time{}
	}
	d.last[name] = now
	d.n++
	return true, true
}

// write appends l to dir's DNSFile (0600, opened on the first line); false when it couldn't,
// which stops every later lookup.
func (d *dnsLog) write(dir string, l DNSLine) bool {
	b, err := json.Marshal(l)
	if err != nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failed {
		return false
	}
	if d.f == nil {
		if d.f, err = os.OpenFile(filepath.Join(dir, DNSFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err != nil {
			d.failed = true
			return false
		}
	}
	if _, err := d.f.Write(append(b, '\n')); err != nil {
		d.failed = true
		return false
	}
	return true
}

// close closes DNSFile.
func (d *dnsLog) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failed = true
	if d.f != nil {
		d.f.Close()
		d.f = nil
	}
}
