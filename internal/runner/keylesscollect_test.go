package runner

import (
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/rec"
)

// A keyless run counts what reached the credentials' scope: the cap's refusals count as sent
// there and refused; a request refused before the cap was counted (an ambiguous path) or blocked by
// a guard doesn't count; one whose response sax refused (a 502) was sent, and counts.
func TestKeylessCollectReadsRefused(t *testing.T) {
	scope := pattern.Spec{Host: "api.vendor.test", Path: "/*"}
	q := func(refused, blocked string) rec.Request {
		return rec.Request{Method: "GET", URL: "https://api.vendor.test/v1/x", Refused: refused, Blocked: blocked}
	}
	r := &run{spec: Spec{Credentials: []CredentialSpec{{Name: "vendor", Scope: []pattern.Spec{scope}}}},
		rec: &rec.Record{Keyless: &rec.Keyless{Credentials: []string{"vendor"}, Cap: 2}, Requests: []rec.Request{
			q("", ""), q("", ""), q(rec.RefusedKeylessCap, ""), q(rec.RefusedPath, ""), q(rec.RefusedQuery, ""),
			q("", "no deletes"), q(rec.RefusedResponse, ""),
		}}}
	r.keylessCollect()
	if k := r.rec.Keyless; k.Requests != 4 || k.Blocked != 1 {
		t.Errorf("requests %d, refused at the cap %d; want 4 and 1", k.Requests, k.Blocked)
	}
}
