//go:build linux || darwin

package proxy

import (
	"syscall"
	"testing"
)

// The DNS socket asks for each datagram's destination as it's bound, before ca.pem says the proxy
// is ready, so a query sent the moment it is gets the arrival address, never SERVFAIL.
func TestPktinfoBeforeReady(t *testing.T) {
	p, err := New(Config{OutDir: t.TempDir(), Transparent: &Transparent{}})
	if err != nil {
		t.Fatal(err)
	}
	p.listenAt = func(int) string { return "127.0.0.1:0" }
	if err := p.listen(); err != nil {
		t.Fatal(err)
	}
	defer p.side.close()
	rc, err := p.side.udp.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var v int
	var gerr error
	rc.Control(func(fd uintptr) { v, gerr = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_IP, pktinfoOpt) })
	if gerr != nil || v == 0 {
		t.Fatalf("the option isn't set once the socket is bound: %d %v", v, gerr)
	}
}
