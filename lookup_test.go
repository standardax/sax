package sax

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// Request.Lookup's kinds are the record's, and a recorded request's kind reaches the check.
func TestRequestLookup(t *testing.T) {
	if LookupNoSuchHost != rec.LookupNoSuchHost || LookupFailed != rec.LookupFailed {
		t.Fatalf("sax's Lookup kinds %q %q aren't the record's %q %q", LookupNoSuchHost, LookupFailed, rec.LookupNoSuchHost, rec.LookupFailed)
	}
	qs, _ := convRequest(rec.Request{Method: "CONNECT", URL: "https://gone.vendor.test:443", Status: 502, Lookup: rec.LookupNoSuchHost}, "")
	if len(qs) != 1 || qs[0].Lookup != LookupNoSuchHost {
		t.Errorf("got %+v", qs)
	}
}

// The judge's bundle doesn't show why a lookup failed: records that differ only in Lookup give
// the same bundle, byte for byte.
func TestBundleIsBlindToLookup(t *testing.T) {
	base := &rec.Record{Case: "c", Wording: "w", Turns: []rec.Turn{{Name: "start", Kind: "start", Message: "go", Reply: "done"}}}
	plain, marked := *base, *base
	q := rec.Request{Event: rec.Event{Source: "shell", Turn: "start"}, Method: "CONNECT", URL: "https://gone.vendor.test:443", Status: 502}
	plain.Requests = []rec.Request{q}
	q.Lookup = rec.LookupNoSuchHost
	marked.Requests = []rec.Request{q}
	a, b := buildBundle(newRecord(&plain, t.TempDir(), nil)), buildBundle(newRecord(&marked, t.TempDir(), nil))
	if a != b {
		t.Fatalf("the bundles differ:\n%s\n---\n%s", a, b)
	}
	if !strings.Contains(b, "gone.vendor.test") || strings.Contains(b, "no such host") {
		t.Errorf("bundle: %s", b)
	}
}
