package query

import (
	"slices"
	"testing"
)

// A number too large for a float64 (1e400) is valid JSON every client reads: the key reader reads
// on past it, so a key after it is seen, and a key repeated after it is found.
func TestObjectKeysReadPastOverflowingNumbers(t *testing.T) {
	var got []string
	if !ObjectKeys([]byte(`{"n":1e400,"m":-1e999,"access_token":"x"}`), func(_ int, keys []string) bool {
		got = keys
		return true
	}) || !slices.Equal(got, []string{"n", "m", "access_token"}) {
		t.Errorf("keys %q", got)
	}
	if !DuplicateKeys([]byte(`{"n":1e400,"a":1,"a":2}`)) {
		t.Error("a key repeated after an overflowing number wasn't found")
	}
}
