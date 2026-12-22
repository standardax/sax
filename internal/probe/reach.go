package probe

import (
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/standardax/sax/internal/checkcatalog"
)

// NetFailure reads a request's error, from its text (probe.json keeps no more):
//   - "no_network" when nothing shows the network works: a name that doesn't resolve (the
//     resolver itself refusing included), a dial that timed out, an unreachable or down network;
//   - "vendor" when the vendor's host answered below HTTP, which proves the network works: a TLS
//     alert or another TLS failure, a certificate it can't prove, a refused or reset connection;
//   - "" for anything else, which settles neither (a TLS handshake or response timeout, EOF, an
//     address the envelope refused, the probe's deadline).
//
// Each line of a joined error (the dial tries each address) is read on its own; a vendor line
// wins over a no-network one, since one address answering proves the network.
func NetFailure(msg string) string {
	// Go's url.Error starts `Get "<url>": `: the URL is the site's (a Location), so it's never
	// read. %q quoting leaves no bare quote inside it.
	if strings.HasPrefix(msg, `Get "`) || strings.HasPrefix(msg, `Head "`) || strings.HasPrefix(msg, `Post "`) {
		if i := strings.Index(msg[strings.IndexByte(msg, '"')+1:], `": `); i >= 0 {
			msg = msg[strings.IndexByte(msg, '"')+1+i+3:]
		}
	}
	out := ""
	for _, line := range strings.Split(msg, "\n") {
		switch lineFailure(line) {
		case "vendor":
			return "vendor"
		case "no_network":
			out = "no_network"
		}
	}
	return out
}

func lineFailure(l string) string {
	has := func(subs ...string) bool {
		for _, s := range subs {
			if strings.Contains(l, s) {
				return true
			}
		}
		return false
	}
	switch {
	case l == "" || l == DeadlinePassed:
		return ""
	// DNS first: a resolver that refuses or resets is the local network's failure, never the
	// vendor's host's.
	case has("lookup ", "no such host", "server misbehaving", " has no address"):
		return "no_network"
	case has("proxyconnect"):
		return "" // a proxy's failure, not the vendor's (the probe dials directly)
	case has("x509: ", "tls: ") && !has("TLS handshake timeout", "use of closed"):
		return "vendor"
	case has("connection refused", "connection reset"):
		return "vendor"
	case has("network is unreachable", "no route to host", "host is down", "network is down"):
		return "no_network"
	case has("dial tcp") && has("i/o timeout"):
		return "no_network"
	}
	return ""
}

// vendorFailureText is a vendor failure's reason, for a report.
func vendorFailureText(msg string) string {
	switch {
	case strings.Contains(msg, "x509: "):
		return "a certificate the probe can't verify"
	case strings.Contains(msg, "tls: "):
		return "its TLS fails"
	case strings.Contains(msg, "connection refused"):
		return "it refuses the connection"
	}
	return "it resets the connection"
}

// terminalHost is the host an exchange ended on: its last redirect's target, else its URL's.
func terminalHost(e Exchange) string {
	raw := e.URL
	if len(e.Hops) > 0 {
		raw = e.Hops[len(e.Hops)-1].Location
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// isVendors is whether host is one of the vendor's: its main, docs and other domains, or the
// host of a URL it configured (API, API probe, pricing, spec, MCP server).
func (r *run) isVendors(host string) bool {
	if host == "" {
		return false
	}
	if r.vendorHost(host) {
		return true
	}
	for _, c := range []string{r.t.API, r.t.APIProbe, r.t.Pricing, r.t.OpenAPI, r.t.MCP} {
		if r.ownHost(host, c) {
			return true
		}
	}
	return false
}

// tlsCheck: every vendor host the probe sent to answered over HTTPS. A host that never answered
// and failed with a vendor failure (NetFailure) fails it: the network worked, the vendor's host
// didn't. A third party's host (an llms.txt link, a sign-in host) is never judged, and the deadline
// leaves it Not tested only when it cut a vendor host that never answered.
func (r *run) tlsCheck(exchanges []Exchange) {
	res := Result{ID: checkcatalog.TLS, Stage: "Find", Hard: true}
	// A dev server on this machine (-local) is the only place the probe reads plain HTTP: what it read over HTTP
	// says nothing of HTTPS, so it isn't judged (internal#443).
	var plain []string
	local := r.c != nil && r.c.o.LoopbackOnly
	if local {
		var kept []Exchange
		for _, e := range exchanges {
			if overHTTP(e) {
				if h := terminalHost(e); r.isVendors(h) && !slices.Contains(plain, h) {
					plain = append(plain, h)
				}
				continue
			}
			kept = append(kept, e)
		}
		exchanges = kept
		sort.Strings(plain)
	}
	answered := map[string]bool{}
	failed := map[string][]Exchange{}
	edge := map[string][]Exchange{} // vendor hosts' answers from an edge that didn't reach them
	cutHosts := map[string]bool{}
	for _, e := range exchanges {
		host := terminalHost(e)
		if e.Refused == DeadlinePassed && r.isVendors(host) {
			cutHosts[host] = true
		}
		if e.Refused != "" {
			continue
		}
		for _, h := range e.Hops {
			if u, err := url.Parse(h.URL); err == nil && !(local && strings.EqualFold(u.Scheme, "http")) {
				answered[strings.ToLower(u.Hostname())] = true // an HTTP hop on a local site says nothing of HTTPS
			}
		}
		if !r.isVendors(host) {
			continue
		}
		switch {
		case edgeStatus(e.Status):
			edge[host] = append(edge[host], e)
		case e.Status != 0:
			answered[host] = true
		case e.Error == DeadlinePassed:
			cutHosts[host] = true
		case slices.Contains(plain, host):
			// A dev server read over HTTP that fails over HTTPS only speaks HTTP: not the vendor's failure.
		case NetFailure(e.Error) == "vendor":
			failed[host] = append(failed[host], e)
		}
	}
	var down, flaky []string
	for h, fs := range failed {
		switch {
		case cutHosts[h] && !answered[h]:
			// The deadline cut or refused its other requests: they might have answered.
		case answered[h] || len(edge[h]) > 0:
			flaky = append(flaky, h) // an edge answering over HTTPS shows its TLS works too
		case len(fs) == 1 && vendorFailureText(fs[0].Error) == "it resets the connection":
			flaky = append(flaky, h) // one reset alone may be a passing fault
		default:
			down = append(down, h)
		}
	}
	sort.Strings(down)
	sort.Strings(flaky)
	vendorAnswered, cutUnanswered := false, false
	for h := range answered {
		vendorAnswered = vendorAnswered || r.isVendors(h)
	}
	for h := range cutHosts {
		cutUnanswered = cutUnanswered || !answered[h] // one that answered is settled: it passes, or is flaky with a failure
	}
	var edgeOnly []string
	for h := range edge {
		if !answered[h] {
			edgeOnly = append(edgeOnly, h)
		}
	}
	sort.Strings(edgeOnly)
	describeHost := func(h string) string {
		e := failed[h][0]
		return fmt.Sprintf("%s: %s (%s)", h, vendorFailureText(e.Error), errLine(e.Error))
	}
	evidence := func(hosts []string) []int {
		var ev []int
		for _, h := range hosts {
			for _, e := range append(failed[h], edge[h]...) {
				ev = appendN(ev, e.N)
			}
		}
		return ev
	}
	edgeText := func(hosts []string) string {
		var out []string
		for _, h := range hosts {
			out = append(out, fmt.Sprintf("%s answered only %d, from an edge that couldn't reach its server", h, edge[h][0].Status))
		}
		return strings.Join(out, "; ")
	}
	switch {
	case len(down) > 0:
		res.Status, res.Summary = Fail, "the site's HTTPS fails before any answer: "+describeHost(down[0])
		for _, h := range down[1:] {
			res.Details = append(res.Details, describeHost(h))
		}
		res.Evidence = evidence(down)
	case cutUnanswered:
		res.Status, res.Summary = NotChecked, DeadlinePassed
	case len(flaky) > 0:
		res.Status, res.Summary = NotSettled, "a vendor host answered some requests and failed others below HTTP, or reset one connection only: "+describeHost(flaky[0])
		for _, h := range flaky[1:] {
			res.Details = append(res.Details, describeHost(h))
		}
		res.Evidence = evidence(flaky)
	case vendorAnswered:
		res.Status, res.Summary = Pass, "every vendor host the probe reached answered over HTTPS"
		if len(edgeOnly) > 0 {
			res.Summary += "; not counted: " + edgeText(edgeOnly)
			res.Evidence = evidence(edgeOnly)
		}
		var httpOnly []string
		for _, h := range plain {
			if !answered[h] {
				httpOnly = append(httpOnly, h)
			}
		}
		if len(httpOnly) > 0 {
			res.Summary += "; not counted, read over HTTP only: " + strings.Join(httpOnly, ", ")
		}
	case len(edgeOnly) > 0:
		res.Status, res.Summary = NotSettled, "no vendor host's own server answered: "+edgeText(edgeOnly)+", so its HTTPS can't be told"
		res.Evidence = evidence(edgeOnly)
	case len(plain) > 0:
		res.Status, res.Summary = NotChecked, "a local site over HTTP: nothing was read over HTTPS"
	default:
		res.Status, res.Summary = NotChecked, "no request to the vendor's hosts got an answer or failed on the vendor's side"
	}
	r.rep.Results = append(r.rep.Results, res) // after the deadline rewrite: it decides its own
}

// overHTTP reports whether e ended over plain HTTP: its last redirect's target, else its URL (terminalHost's).
func overHTTP(e Exchange) bool {
	raw := e.URL
	if len(e.Hops) > 0 {
		raw = e.Hops[len(e.Hops)-1].Location
	}
	u, err := url.Parse(raw)
	return err == nil && strings.EqualFold(u.Scheme, "http")
}

// edgeStatus is whether status is an edge's answer for a server it couldn't reach or whose TLS
// failed (520 to 527 and 530: unknown error, down, timed out, unreachable, TLS handshake failed,
// invalid certificate, …), which says nothing of the server's own HTTPS. 528 and 529 aren't: a
// server answers 529 itself when overloaded.
func edgeStatus(status int) bool { return status >= 520 && status <= 527 || status == 530 }

// errLine is an error's text on one line, at most 200 bytes.
func errLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return excerpt([]byte(s), 200)
}

// afterDeadline rewrites a result added once the probe's deadline passed: it may rest on requests
// the deadline cut, so it's Not tested. (sax-check leaves out a check vendor.json doesn't
// configure, whatever its result says.)
func afterDeadline(res Result) Result {
	res.Status, res.Summary = NotChecked, DeadlinePassed
	res.Details, res.Observed = nil, ""
	return res
}
