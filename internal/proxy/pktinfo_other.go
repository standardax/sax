//go:build !linux && !darwin

package proxy

import (
	"net"
	"net/netip"
)

func enablePktinfo(*net.UDPConn) {}

// pktDst has no destination to give here: the DNS server answers with its socket's address.
func pktDst([]byte) netip.Addr { return netip.Addr{} }
