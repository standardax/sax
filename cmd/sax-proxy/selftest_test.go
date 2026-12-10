package main

import (
	"net"
	"testing"
)

// -selftest: 2 for no target or a bad one, 1 when one is reached, 0 when all are blocked.
func TestRunSelfTest(t *testing.T) {
	t.Setenv("SAX_PROXY_CONFIG_N", "1") // cleared, never read
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	for _, c := range []struct {
		args []string
		want int
	}{
		{nil, 2},
		{[]string{"db.internal:5432"}, 2},
		{[]string{ln.Addr().String()}, 1},
		{[]string{"192.0.2.1:80"}, 0}, // TEST-NET-1: never answers
	} {
		if got := runSelfTest(c.args); got != c.want {
			t.Errorf("%q: %d, want %d", c.args, got, c.want)
		}
	}
}
