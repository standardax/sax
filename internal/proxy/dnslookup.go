// The sandbox's DNS looking a name up, so a name that doesn't exist is NXDOMAIN on its first query.

package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// dnsFailedFor is how long a name whose lookup failed for now (a timeout, a resolver's error) is
// answered without another, as before (the proxy's address): its zone's server may not answer.
const dnsFailedFor = 10 * time.Second

// dnsRecheck is how old a name's missing mark must be before its query looks it up again: a name
// made a moment ago (a resource the agent created) resolves once its DNS has.
const dnsRecheck = 5 * time.Second

// maxDNSLines bounds the lookups recorded in a run; past it, the DNS looks nothing more up.
const maxDNSLines = 10000

// DNSAsked is a DNSLine's Result written before its lookup leaves: the lookup's own line, with its
// result, follows (the reader keeps the later of the two).
const DNSAsked = "asked"

// dnsLog writes DNSFile: each name's lookup once within lookupTTL (A and AAAA queries for it,
// a client's retries), at most maxDNSLines, and the names whose lookup failed for now.
type dnsLog struct {
	mu      sync.Mutex
	f       *os.File
	failed  bool // a write failed: nothing more is looked up
	closed  bool // the proxy stopped
	closing bool // close has begun: no new UDP query counted (begin)
	n       int
	last    map[string]time.Time
	flaky   map[string]time.Time
	wg      sync.WaitGroup // the UDP queries being answered
}

// dnsLookup reports whether name, asked by the address from, doesn't exist (or resolves only to
// addresses the proxy never dials), looking it up as a CONNECT to it would (connectCheck, which
// shares the proxy's lookups and notes a missing name for missingNames). asked is the name as
// the query spelled it (its case kept), which is what the record redacts. It looks nothing up,
// and says false, for a name that isn't a dotted DNS name (one label: a search-list name such as
// the proxy's own; an address; brackets or other characters a host name can't hold), in a sax fix
// run (its cassette, overlays and shims answer names that may not exist), once the proxy is
// stopping or the record has lost a line, for a name whose lookup failed within dnsFailedFor, or
// past maxDNSLines. A lookup that leaves is recorded first: a line it can't write breaks the record
// (as a lost request's does) and the name isn't looked up.
func (p *Proxy) dnsLookup(name, asked string, from netip.Addr) bool {
	if p.rec == nil || p.rec.broken() || p.cfg.Replay != nil || p.stopped == nil || p.stopped.Err() != nil || !dnsHostName(name) {
		return false
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return false
	}
	arrived := time.Now().UTC()
	l := DNSLine{T: arrived, Name: strings.ToLower(p.sec.redact(asked)), Source: p.ipSources[from], Result: DNSAsked}
	record, ok := p.dns.reserve(name, arrived)
	if !ok {
		return false
	}
	if record && !p.dnsWrite(l) {
		return false
	}
	// Every query for the name waits for the one lookup (p.lookup shares it: A and AAAA asked at
	// once get the same answer); only the first within lookupTTL is recorded.
	ctx, cancel := context.WithTimeout(p.stopped, dnsLookupWait)
	defer cancel()
	status, lookup, detail := p.connectCheck(ctx, name+":443", false)
	l.Result = DNSFound
	nx := false
	switch status {
	case connectNoHost:
		l.Result, nx = rec.LookupNoSuchHost, true
	case connectFilteredName, connectFiltered:
		l.Result, nx = DNSFiltered, true
	case connectUnreachable:
		l.Result, l.Detail = cmpOr(lookup, rec.LookupFailed), detail
		p.dns.flake(name, time.Now())
	}
	if record && !p.dnsWrite(l) {
		return false
	}
	return nx
}

// errDNSClosed is a write after the proxy stopped: the lookup's answer isn't used, and its "asked"
// line already stands for it.
var errDNSClosed = errors.New("closed")

// dnsWrite writes l to DNSFile; when it can't, the record is broken (nothing more leaves).
func (p *Proxy) dnsWrite(l DNSLine) bool {
	err := p.dns.write(p.rec.dir, l)
	if err != nil && !errors.Is(err, errDNSClosed) {
		p.rec.fail(fmt.Errorf("%s: %w", DNSFile, err))
	}
	return err == nil
}

// dnsHostName reports whether name (lower-cased, without a trailing dot) can be a host's: dotted
// labels of letters, digits, hyphens and underscores.
func dnsHostName(name string) bool {
	if !strings.Contains(name, ".") || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") || strings.Contains(name, "..") {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// reserve says whether a lookup of name may run (ok: the log hasn't failed or reached
// maxDNSLines, and the name's lookup didn't fail within dnsFailedFor) and whether it's to be
// recorded (the name's first within lookupTTL).
func (d *dnsLog) reserve(name string, now time.Time) (record, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failed || d.closed || d.n >= maxDNSLines {
		return false, false
	}
	if t, seen := d.flaky[name]; seen && now.Sub(t) < dnsFailedFor {
		return false, false
	}
	if t, seen := d.last[name]; seen && now.Sub(t) < lookupTTL {
		return false, true
	}
	if d.last == nil {
		d.last = map[string]time.Time{}
	}
	if len(d.last) >= maxDNSLines {
		d.last = map[string]time.Time{} // old names only dedupe recording: start again
	}
	d.last[name] = now
	d.n++
	return true, true
}

// flake notes that name's lookup failed for now.
func (d *dnsLog) flake(name string, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.flaky == nil || len(d.flaky) >= maxDNSLines {
		d.flaky = map[string]time.Time{}
	}
	d.flaky[name] = now
}

// write appends l to dir's DNSFile (0600, opened on the first line). After an error, or once
// closed, every write fails.
func (d *dnsLog) write(dir string, l DNSLine) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return errDNSClosed
	}
	if d.failed {
		return errors.New("closed after an earlier failure")
	}
	if d.f == nil {
		if d.f, err = os.OpenFile(filepath.Join(dir, DNSFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err != nil {
			d.failed = true
			return err
		}
	}
	if _, err := d.f.Write(append(b, '\n')); err != nil {
		d.failed = true
		return err
	}
	return nil
}

// begin counts a UDP query about to be answered; false once the log is closing.
func (d *dnsLog) begin() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closing {
		return false
	}
	d.wg.Add(1)
	return true
}

// close stops new queries, waits for those being answered, then closes DNSFile.
func (d *dnsLog) close() {
	d.mu.Lock()
	d.closing = true
	d.mu.Unlock()
	d.wg.Wait()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	if d.f != nil {
		d.f.Close()
		d.f = nil
	}
}
