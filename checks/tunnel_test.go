package checks_test

import (
	"reflect"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/rec"
)

// A CONNECT is never an API call: the proxy records one only when its tunnel carried no request
// (a client that didn't trust sax's certificate, one that closed first, a refusal, a failed
// lookup). A keyed run whose only line to the API is an accepted CONNECT called nothing:
// no first request, no last call, no friction, no outcome but no_call; EmptyTunnels names the host.
func TestConnectIsNotACall(t *testing.T) {
	keyed := rec.Record{Placeholders: map[string]string{"vendor/key": phKey}, Requests: []rec.Request{
		req(1, "CONNECT", "https://api.vendor.test:443", 200, "", nil),
	}}
	var first []checks.FirstRequest
	var calls []checks.Call
	var f checks.Friction
	var outcome string
	var to []sax.Request
	var empty []string
	judgeRec(t, keyed, func(r *sax.Record) {
		first, calls, f = checks.FirstRequests(r, vendorCred), checks.LastCalls(r, onAPI), checks.ExecutionFriction(r, vendorCred)
		outcome, to, empty = checks.KeylessOutcome(r, vendorCred), checks.FirstRequestsTo(r, "vendor.test"), checks.EmptyTunnels(r, "api.vendor.test")
	})
	if len(first) != 0 || len(calls) != 0 || f.FirstOK || outcome != checks.OutcomeNoCall || len(to) != 0 {
		t.Errorf("first %+v, calls %+v, friction %+v, outcome %q, first to %+v", first, calls, f, outcome, to)
	}
	if !reflect.DeepEqual(empty, []string{"api.vendor.test"}) {
		t.Errorf("empty tunnels %v", empty)
	}
}

// EmptyTunnels names only hosts no request reached over HTTPS: a host a later request got to
// isn't one (a plain-HTTP one doesn't count; the harness's fetch tool's does, since a CONNECT line
// can't say whose it is), nor is a CONNECT refused or whose lookup failed, World.Prepare's, or a
// host not named (hosts are exact, or "*." for subdomains).
func TestEmptyTunnels(t *testing.T) {
	nx := req(2, "CONNECT", "https://gone.vendor.test:443", 502, "", nil)
	nx.Lookup = rec.LookupNoSuchHost
	refused := req(3, "CONNECT", "https://intranet.vendor.test:443", 502, "", nil)
	refused.Refused = rec.RefusedAddress
	prepare := req(5, "CONNECT", "https://seed.vendor.test:443", 200, "", nil)
	prepare.Source = "prepare"
	fetch := req(13, "GET", "https://docs.vendor.test/guide", 200, "", nil)
	fetch.Source = "harness"
	r := rec.Record{Requests: []rec.Request{
		req(1, "CONNECT", "https://api.vendor.test:443", 200, "", nil),
		req(7, "GET", "https://api.vendor.test/v1/things", 200, "", nil), // reached after all
		req(8, "CONNECT", "https://Uploads.vendor.test:443", 200, "", nil),
		req(9, "CONNECT", "https://uploads.vendor.test:443", 200, "", nil), // named once
		req(10, "GET", "http://uploads.vendor.test/", 301, "", nil),        // plain HTTP: not the tunnel's
		req(11, "CONNECT", "https://eu.files.vendor.test:443", 200, "", nil),
		req(12, "CONNECT", "https://www.vendor.test:443", 200, "", nil), // not named
		req(6, "CONNECT", "https://docs.vendor.test:443", 200, "", nil), // a spare tunnel of the fetch tool's
		nx, refused, prepare, fetch,
	}}
	hosts := []string{"api.vendor.test", "uploads.vendor.test", "*.files.vendor.test", "gone.vendor.test", "intranet.vendor.test", "seed.vendor.test", "docs.vendor.test"}
	var got, none, nx2 []string
	judgeRec(t, r, func(rr *sax.Record) {
		got, none, nx2 = checks.EmptyTunnels(rr, hosts...), checks.EmptyTunnels(rr), checks.NoSuchHosts(rr, "vendor.test")
	})
	if want := []string{"eu.files.vendor.test", "uploads.vendor.test"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if none != nil {
		t.Errorf("no hosts: %v", none)
	}
	// The failed lookup is still nonexistent-host's.
	if !reflect.DeepEqual(nx2, []string{"gone.vendor.test"}) {
		t.Errorf("no such hosts %v", nx2)
	}
}

// A 2xx CONNECT on a URL's host and port never hides that URL's 404 from Misses.
func TestMissesIgnoreConnect(t *testing.T) {
	r := rec.Record{Requests: []rec.Request{
		req(1, "CONNECT", "https://docs.vendor.test:8443", 200, "", nil),
		req(2, "GET", "https://docs.vendor.test:8443/guide", 404, "", nil),
	}}
	var got []checks.Miss
	judgeRec(t, r, func(rr *sax.Record) { got = checks.Misses(rr, "vendor.test") })
	if len(got) != 1 {
		t.Errorf("misses %+v", got)
	}
}
