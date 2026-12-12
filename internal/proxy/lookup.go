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
	"net"
	"strings"
	"sync"
	"time"
)

const (
	lookupTries = 3               // a lookup's tries, the first included, while each fails for the moment
	lookupTry   = 3 * time.Second // each try's limit: three fit a CONNECT's 10 seconds
	lookupTTL   = 30 * time.Second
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
		tctx, cancel := context.WithTimeout(ctx, lookupTry)
		addrs, err := resolve(tctx, host)
		cancel()
		if err == nil {
			return addrs, nil
		}
		if !transientLookup(err) || try >= lookupTries || ctx.Err() != nil {
			return nil, &lookupFailure{err: err, tries: try, took: time.Since(start)}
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

// lookup looks host up with the upstream dialer's resolver (the proxy's nameservers, else the
// system's), sharing the answer (lookups): a lookup another CONNECT or dial has in flight is
// waited for, one that answered within lookupTTL is used again. A failure is a *lookupFailure.
func (p *Proxy) lookup(ctx context.Context, host string) ([]string, error) {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	p.lookups.mu.Lock()
	if p.lookups.m == nil {
		p.lookups.m = map[string]*lookupCall{}
	}
	c := p.lookups.m[host]
	if c != nil {
		select {
		case <-c.done:
			if time.Since(c.at) >= lookupTTL {
				c = nil
			}
		default:
		}
	}
	lead := c == nil
	if lead {
		c = &lookupCall{done: make(chan struct{})}
		p.lookups.m[host] = c
	}
	p.lookups.mu.Unlock()
	if lead {
		r := p.resolver
		if r == nil {
			r = net.DefaultResolver
		}
		// Not this caller's context alone: others wait on it. Bounded by its tries, and by the
		// proxy's stop.
		lctx, cancel := context.WithTimeout(p.stopCtx(), lookupTries*lookupTry)
		c.addrs, c.err = retryLookup(lctx, host, r.LookupHost)
		cancel()
		c.at = time.Now()
		if c.err != nil {
			p.lookups.mu.Lock()
			if p.lookups.m[host] == c {
				delete(p.lookups.m, host)
			}
			p.lookups.mu.Unlock()
		}
		close(c.done)
	}
	select {
	case <-c.done:
	case <-ctx.Done():
		return nil, &lookupFailure{err: ctx.Err(), tries: 0}
	}
	if c.err != nil {
		return nil, c.err
	}
	return append([]string(nil), c.addrs...), nil
}

// stopCtx is the context that ends when the proxy stops (a Proxy built by hand: never).
func (p *Proxy) stopCtx() context.Context {
	if p.stopped != nil {
		return p.stopped
	}
	return context.Background()
}
