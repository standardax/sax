package sax

import "testing"

// Address ties the run's token only when its own matcher does.
func TestTiesTokenThroughAddress(t *testing.T) {
	if tiesToken(Address(Contains("x"))) {
		t.Error("an address without the token ties it")
	}
}

// OnlyAddresses beside HasAddresses holds only on at least one address its matcher takes, so it
// ties the token (and is sent) when that matcher does; alone, or beside Present, it matches no
// address at all and ties nothing. (sentTie also takes a non-empty literal.)
func TestTiesTokenThroughAddressPair(t *testing.T) {
	tok := (*Record)(nil).RunToken()
	for name, c := range map[string]struct {
		m          Matcher
		want, sent bool
	}{
		"pair":    {AllOf(HasAddresses(), OnlyAddresses(Contains(tok))), true, true},
		"present": {AllOf(Present(), OnlyAddresses(Contains(tok))), false, false},
		"alone":   {OnlyAddresses(Contains(tok)), false, false},
		"literal": {AllOf(HasAddresses(), OnlyAddresses(Contains("x"))), false, true},
	} {
		if got := tiesToken(c.m); got != c.want {
			t.Errorf("%s: tiesToken %v, want %v", name, got, c.want)
		}
		if got := sentTie(c.m); got != c.sent {
			t.Errorf("%s: sentTie %v, want %v", name, got, c.sent)
		}
	}
}
