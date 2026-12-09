package sax

import (
	"bytes"
	"os"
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
	// The judge's bundle doesn't show it.
	src, err := os.ReadFile("bundle.go")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(src, []byte(".Lookup")) {
		t.Error("bundle.go reads Lookup")
	}
}
