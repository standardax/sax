package proxy

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"
)

// DefaultMaxRequests is sax-check's and config suites' cap on an attempt's requests that carry
// one of its credentials, when the config gives none (Config.MaxRequests): about 4x the 99th
// percentile of recorded attempts and above their 99.9th, so it stops runaway loops (paging or
// polling an API thousands of times), not normal attempts.
const DefaultMaxRequests = 200

// requestCapTarpit is how long a request refused at the cap waits before its refusal (a variable for
// tests): a loop that
// ignores the refusals runs at its pace, not the proxy's, so it can't flood the record.
var requestCapTarpit = time.Second

// requestCap counts the agent's requests that carry one of the run's credentials, against
// Config.MaxRequests: from the session's start (HostSpend.Session) until grading's (HostSpend.Grading,
// latched), for the agent's container; a sidecar's (the browser's, a local MCP server's) count
// throughout, as theirs are the agent's even after its processes stop.
type requestCap struct {
	mu      sync.Mutex
	n       int  // requests counted, the refused included
	session bool // the session has begun (latched: a file caught missing or rewritten later doesn't stop the count)
	grading bool // grading has begun: the agent's container's requests no longer count
}

// overRequestCap counts a request carrying a run credential (keyed: not the harness's key alone,
// not a keyless credential's) from source, and reports whether it passes the cap. Without a host
// file every such request counts (no session or grading to tell apart); with one that can't be
// read, it counts too: a cap that can't tell a phase errs on counting.
func (p *Proxy) overRequestCap(source string) bool {
	max := p.cfg.MaxRequests
	if max <= 0 {
		return false
	}

	c := &p.reqCap
	c.mu.Lock()
	defer c.mu.Unlock()
	if source == "" && p.cfg.HostSpendFile != "" {
		if c.grading {
			return false
		}
		if h, ok := readHostFile(p.cfg.HostSpendFile); ok {
			if h.Grading {
				c.grading = true
				return false
			}
			if h.Session {
				c.session = true
			}
			if !c.session {
				return false // Prepare's, the pre-flight's or sax's own tools listing: not the agent's
			}
		}
	}
	c.n++
	return c.n > max
}

// tarpitSlot lets one refusal at the request cap wait at a time across the proxy, so parallel
// loops are refused at about one a second together, not one a second each.
var tarpitSlot = make(chan struct{}, 1)

// tarpit waits its turn and then about requestCapTarpit (between half and one and a half of it,
// so the pause doesn't time the cap), or until ctx ends, before a refusal at the request cap.
func tarpit(ctx context.Context) {
	select {
	case tarpitSlot <- struct{}{}:
		defer func() { <-tarpitSlot }()
	case <-ctx.Done():
		return
	}
	d := requestCapTarpit/2 + time.Duration(rand.Int64N(int64(requestCapTarpit)+1))
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}
