package sax

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// staleReplays are the evidence that sax fix's cassette served the agent a frozen answer to a URL
// it polled, in a record made before the cassette left repeated reads live: the agent's own GET or
// HEAD of a URL off the product's hosts and docs (a request catcher it made, a third party's job
// status), read again and answered from the cassette at least twice. The first answer was frozen
// for the rest of the run, so whatever changed later (a webhook's delivery) never reached the
// agent: the test's fault, which voids a failed run (never a pass). A page read once more isn't
// counted: re-reading a page is harmless and common, polling is repeated.
func staleReplays(rr *rec.Record, hosts []string) []verdict.Event {
	reads := map[string]int{}               // a URL's reads so far
	repeats := map[string][]verdict.Event{} // a URL's repeated reads served from the cassette
	var order []string
	for _, sq := range requestStream(rr) { // the agent's and the exercised app's, in the order sent
		q := sq.q
		if q.Harness || q.Source == string(FromPrepare) || q.Source == string(FromGrade) || q.Source == string(personSource) {
			continue
		}
		if q.Method != http.MethodGet && q.Method != http.MethodHead || headerValue(q.Header, "Range") != "" {
			continue
		}
		u, err := url.Parse(q.URL)
		if err != nil || u.Hostname() == "" || onHosts(u.Hostname(), hosts) {
			continue
		}
		// The cassette's own key: one form of one page (a HEAD, a markdown read are others), which
		// the cassette now serves at most once a run, so only an older record repeats one.
		key := proxy.CassetteKey(q.Method, u, headerValue(q.Header, "Accept"))
		reads[key]++
		if reads[key] > 1 && q.Replay == proxy.ReplayHit {
			if repeats[key] == nil {
				order = append(order, key)
			}
			repeats[key] = append(repeats[key], sq.ref)
		}
	}
	var out []verdict.Event
	for _, k := range order {
		if len(repeats[k]) < 2 {
			continue
		}
		out = append(out, repeats[k]...)
	}
	return out
}

// docsHost is the docs root's host ("" for none), lowercased.
func docsHost(s *Suite) string {
	if s == nil {
		return ""
	}
	u, err := url.Parse(s.product.Docs)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// headerValue is a recorded header's first value, by any case of its name.
func headerValue(h map[string][]string, name string) string {
	for k, v := range h {
		if strings.EqualFold(k, name) && len(v) > 0 {
			return v[0]
		}
	}
	return ""
}
