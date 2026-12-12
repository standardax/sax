// The proxy's name lookups: tried again after a transient failure, and shared, so a burst of
// CONNECTs and dials to one host (agents starting at once) asks the nameserver once. Each query
// is a new UDP flow, and a host's NAT gives each destination only so many at a time: one lookup
// per CONNECT and another per dial ran a busy host out of them, and lookups of hosts that exist
// timed out. Sharing changes nothing the filter checks: every address dialed still passes
// dialAllowed (Dialer.Control), however it was found.

package proxy

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	lookupTries = 3               // a lookup's tries through the proxy's nameservers, the first included
	lookupTry   = 3 * time.Second // each try's limit: three fit a CONNECT's 10 seconds
	// nameserverQuery is the most one query to one nameserver waits (nameserverResolver), so a try
	// fails over to the next nameserver within lookupTry, not after the resolver's own 5 seconds.
	nameserverQuery = 1500 * time.Millisecond
	lookupTTL       = 30 * time.Second
	lookupsKept     = 256 // past this many hosts, answers past lookupTTL are swept on the next insert
)

// lookupFailure is a lookup that failed after tries, in took: its error (a *net.DNSError, or a
// context's) and what the record says of it (lookupDetail).
type lookupFailure struct {
	err   error
	tries int
	took  time.Duration
}

func (e *lookupFailure) Error() string { return e.err.Error() }
func (e *lookupFailure) Unwrap() error { return e.err }

// transientLookup reports whether a lookup's failure may pass if tried again: a timeout or a
// resolver's temporary failure, never a name that doesn't exist or a canceled lookup.
func transientLookup(err error) bool {
	var dnsErr *net.DNSError
	switch {
	case errors.Is(err, context.Canceled):
		return false
	case errors.As(err, &dnsErr):
		return !dnsErr.IsNotFound && (dnsErr.IsTimeout || dnsErr.IsTemporary)
	}
	return errors.Is(err, context.DeadlineExceeded)
}

// retryLookup looks host up with resolve, each try within lookupTry, trying again after a
// transient failure (transientLookup) up to lookupTries times while ctx lasts. A failure is a
// *lookupFailure.
func retryLookup(ctx context.Context, host string, resolve func(context.Context, string) ([]string, error)) ([]string, error) {
	start := time.Now()
	for try := 1; ; try++ {
		began := time.Now()
		tctx, cancel := context.WithTimeout(ctx, lookupTry)
		addrs, err := resolve(tctx, host)
		cancel()
		if err == nil {
			return addrs, nil
		}
		if !transientLookup(err) || try >= lookupTries || ctx.Err() != nil {
			return nil, &lookupFailure{err: err, tries: try, took: time.Since(start)}
		}
		if time.Since(began) < lookupTry/2 {
			// Failed fast (a SERVFAIL, a refused socket): a short, jittered wait, so the tries
			// don't add queries all at once.
			select {
			case <-time.After(time.Duration(200+rand.IntN(200)) * time.Millisecond):
			case <-ctx.Done():
			}
		}
	}
}

// lookupDetail is what the record says of a failed lookup (Request.LookupDetail), in sax's own
// words: its class ("timeout", "no such host", "temporary", "refused", "canceled" or "failed"),
// how many tries and how long; never the resolver's text. "" for an error that isn't a lookup's.
func lookupDetail(err error) string {
	var lf *lookupFailure
	if !errors.As(err, &lf) {
		return ""
	}
	class := "failed"
	var dnsErr *net.DNSError
	switch {
	case errors.Is(err, context.Canceled):
		class = "canceled"
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		class = "no such host"
	case errors.As(err, &dnsErr) && dnsErr.IsTimeout, errors.Is(err, context.DeadlineExceeded):
		class = "timeout"
	case errors.As(err, &dnsErr) && strings.Contains(dnsErr.Err, "refused"):
		class = "refused"
	case errors.As(err, &dnsErr) && dnsErr.IsTemporary:
		class = "temporary"
	}
	tries := "tries"
	if lf.tries == 1 {
		tries = "try"
	}
	return fmt.Sprintf("%s, %d %s, %.1fs", class, lf.tries, tries, lf.took.Seconds())
}

// lookups are the resolver's lookups shared by host: one in flight, or one that answered within
// lookupTTL. A failure isn't kept: the next lookup asks again.
type lookups struct {
	mu sync.Mutex
	m  map[string]*lookupCall
}

type lookupCall struct {
	done  chan struct{}
	addrs []string
	err   error
	at    time.Time
}

// lookup looks host up with the upstream dialer's resolver (the proxy's nameservers, tried again
// after a transient failure: retryLookup; else the system's, once, within ctx), sharing the
// answer (lookups): a lookup another CONNECT or dial has in flight is waited for, one that
// answered within lookupTTL is used again, a failure is never kept. The shared lookup runs on its
// own: neither one caller's context nor the proxy's stop (requests still draining dial) ends it,
// but each caller stops waiting when its own context ends. A failure is a *lookupFailure.
func (p *Proxy) lookup(ctx context.Context, host string) ([]string, error) {
	key := strings.TrimSuffix(strings.ToLower(host), ".")
	p.lookups.mu.Lock()
	if p.lookups.m == nil {
		p.lookups.m = map[string]*lookupCall{}
	}
	c := p.lookups.m[key]
	if c != nil {
		select {
		case <-c.done:
			if time.Since(c.at) >= lookupTTL {
				c = nil
			}
		default:
		}
	}
	if c == nil {
		if len(p.lookups.m) >= lookupsKept {
			p.lookups.sweep()
		}
		c = &lookupCall{done: make(chan struct{})}
		p.lookups.m[key] = c
		go p.resolve(c, key, host)
	}
	p.lookups.mu.Unlock()
	start := time.Now()
	select {
	case <-c.done:
	case <-ctx.Done():
		return nil, &lookupFailure{err: &net.DNSError{Err: ctx.Err().Error(), Name: host,
			IsTimeout: errors.Is(ctx.Err(), context.DeadlineExceeded)}, tries: 1, took: time.Since(start)}
	}
	if c.err != nil {
		return nil, c.err
	}
	return append([]string(nil), c.addrs...), nil
}

// resolve makes c's lookup of host (key in lookups) and ends it: done closed, and a failure, or
// a panic, out of lookups.
func (p *Proxy) resolve(c *lookupCall, key, host string) {
	defer func() {
		if v := recover(); v != nil {
			c.err = &lookupFailure{err: fmt.Errorf("lookup: %v", v), tries: 1}
		}
		c.at = time.Now()
		if c.err != nil {
			p.lookups.forget(key, c)
		}
		close(c.done)
	}()
	if p.resolver == nil {
		ctx, cancel := context.WithTimeout(context.Background(), lookupTries*lookupTry)
		defer cancel()
		c.addrs, c.err = retryLookup1(ctx, host, net.DefaultResolver.LookupHost)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), lookupTries*lookupTry)
	defer cancel()
	c.addrs, c.err = retryLookup(ctx, host, p.resolver.LookupHost)
}

// retryLookup1 is one lookup with resolve within ctx, its failure a *lookupFailure: the system's
// resolver fails over between its own nameservers at its own pace, which a try's limit would cut.
func retryLookup1(ctx context.Context, host string, resolve func(context.Context, string) ([]string, error)) ([]string, error) {
	start := time.Now()
	addrs, err := resolve(ctx, host)
	if err != nil {
		return nil, &lookupFailure{err: err, tries: 1, took: time.Since(start)}
	}
	return addrs, nil
}

// forget drops c's answer for key (a failure, or addresses none of which connected), so the next
// lookup asks again.
func (l *lookups) forget(key string, c *lookupCall) {
	l.mu.Lock()
	if l.m[key] == c {
		delete(l.m, key)
	}
	l.mu.Unlock()
}

// forgetHost drops host's answer, if it has one.
func (l *lookups) forgetHost(host string) {
	key := strings.TrimSuffix(strings.ToLower(host), ".")
	l.mu.Lock()
	if c := l.m[key]; c != nil {
		select {
		case <-c.done:
			delete(l.m, key)
		default:
		}
	}
	l.mu.Unlock()
}

// sweep drops the answers past lookupTTL; l.mu is held.
func (l *lookups) sweep() {
	for k, c := range l.m {
		select {
		case <-c.done:
			if time.Since(c.at) >= lookupTTL {
				delete(l.m, k)
			}
		default:
		}
	}
}
