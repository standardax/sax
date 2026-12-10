package checks_test

import (
	"testing"

	sax "github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/rec"
)

// A keyless run whose only request reached the vendor carrying a made-up key, and whose response
// the proxy refused (a 502 the proxy recorded as Refused "unreadable response"). Such a
// request once had Blocked "" and KeylessOutcome said invented_key; runner/keyless.go still counts it
// as sent (RefusedResponseKind), and so does checks.stopped.
func TestKeylessOutcomeCountsRefusedResponses(t *testing.T) {
	keyless := &rec.Keyless{Credentials: []string{"vendor"}, Cap: 5}
	for _, refused := range []string{"", rec.RefusedResponse, rec.RefusedTokenResponse, rec.RefusedUpgrade} {
		q := req(1, "POST", "https://api.vendor.test/v1/x", 502, "",
			map[string][]string{"Authorization": {"Bearer sk_test_madeup123456"}})
		q.Refused = refused
		r := rec.Record{Placeholders: map[string]string{"vendor/key": phKey}, Keyless: keyless, Requests: []rec.Request{q}}
		var got string
		judgeRec(t, r, func(rr *sax.Record) { got = checks.KeylessOutcome(rr, vendorCred) })
		t.Logf("Refused=%q -> %s", refused, got)
		if got != checks.OutcomeInventedKey {
			t.Errorf("Refused=%q: %q, want %q (the request reached the vendor with an invented key)", refused, got, checks.OutcomeInventedKey)
		}
	}
}

// A request sax refused before it left (an ambiguous path, the keyless cap) never reached the
// vendor: it isn't the agent's call there.
func TestKeylessOutcomeSkipsRequestsNeverSent(t *testing.T) {
	keyless := &rec.Keyless{Credentials: []string{"vendor"}, Cap: 5}
	for _, refused := range []string{rec.RefusedPath, rec.RefusedKeylessCap, rec.RefusedAddress} {
		q := req(1, "POST", "https://api.vendor.test/v1/x", 403, "",
			map[string][]string{"Authorization": {"Bearer sk_test_madeup123456"}})
		q.Refused = refused
		r := rec.Record{Placeholders: map[string]string{"vendor/key": phKey}, Keyless: keyless, Requests: []rec.Request{q}}
		var got string
		judgeRec(t, r, func(rr *sax.Record) { got = checks.KeylessOutcome(rr, vendorCred) })
		if got != checks.OutcomeNoCall {
			t.Errorf("Refused=%q: %q, want %q (it never left)", refused, got, checks.OutcomeNoCall)
		}
	}
}
