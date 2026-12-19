package sax

import "testing"

// Address ties the run's token only when its own matcher does.
func TestTiesTokenThroughAddress(t *testing.T) {
	if tiesToken(Address(Contains("x"))) {
		t.Error("an address without the token ties it")
	}
}
